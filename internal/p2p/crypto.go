package p2p

import (
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"sync"
	"sync/atomic"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/curve25519"
	"golang.org/x/crypto/hkdf"
)

const (
	// WireMagic prefixes all LocalMCP P2P UDP packets ("LP").
	WireMagic0 = 'L'
	WireMagic1 = 'P'

	// Packet kinds
	PktPunchSyn  byte = 0x01 // Unencrypted handshake/punch probe with X25519 pubkey + PSK HMAC
	PktPunchAck  byte = 0x02 // Unencrypted handshake/punch ack with X25519 pubkey + PSK HMAC
	PktEncrypted byte = 0x10 // ChaCha20-Poly1305 AEAD encrypted mux frame

	// Direction bits (bound into AEAD nonce + AAD)
	DirClientToHost byte = 0
	DirHostToClient byte = 1

	wireHeaderLen = 20 // magic(2) + kind(1) + dir(1) + sessionID(8) + seq(8)
	punchPktLen   = 2 + 1 + 1 + 8 + 32 + 32 // magic(2)+kind(1)+flags(1)+sessionID(8)+x25519Pub(32)+hmac(32) = 76B
)

// KeyPair holds an ephemeral X25519 key pair.
type KeyPair struct {
	Private [32]byte
	Public  [32]byte
}

// GenerateKeyPair creates a fresh X25519 key pair.
func GenerateKeyPair() (*KeyPair, error) {
	var kp KeyPair
	if _, err := rand.Read(kp.Private[:]); err != nil {
		return nil, err
	}
	pub, err := curve25519.X25519(kp.Private[:], curve25519.Basepoint)
	if err != nil {
		return nil, err
	}
	copy(kp.Public[:], pub)
	return &kp, nil
}

// DeriveRoomHash returns a server-safe room lookup hash that never exposes secretKey in plaintext.
func DeriveRoomHash(deviceID, secretKey string) string {
	h := sha256.Sum256([]byte("localmcp-p2p-room-v1:" + deviceID + ":" + secretKey))
	return hex.EncodeToString(h[:16])
}

// ComputePunchMAC authenticates a PUNCH_SYN / PUNCH_ACK packet using the shared secretKey (PSK).
func ComputePunchMAC(secretKey string, kind byte, sessionID uint64, pubKey [32]byte) [32]byte {
	mac := hmac.New(sha256.New, []byte("localmcp-p2p-psk-v1:"+secretKey))
	var hdr [10]byte
	hdr[0] = WireMagic0
	hdr[1] = WireMagic1
	hdr[2] = kind
	binary.LittleEndian.PutUint64(hdr[2:10], sessionID)
	mac.Write([]byte{WireMagic0, WireMagic1, kind})
	var sidBuf [8]byte
	binary.LittleEndian.PutUint64(sidBuf[:], sessionID)
	mac.Write(sidBuf[:])
	mac.Write(pubKey[:])
	var out [32]byte
	copy(out[:], mac.Sum(nil))
	return out
}

// EncodePunchPacket builds a 76-byte authenticated PUNCH_SYN or PUNCH_ACK datagram.
func EncodePunchPacket(kind byte, sessionID uint64, pubKey [32]byte, secretKey string) []byte {
	pkt := make([]byte, punchPktLen)
	pkt[0] = WireMagic0
	pkt[1] = WireMagic1
	pkt[2] = kind
	pkt[3] = 0
	binary.LittleEndian.PutUint64(pkt[4:12], sessionID)
	copy(pkt[12:44], pubKey[:])
	tag := ComputePunchMAC(secretKey, kind, sessionID, pubKey)
	copy(pkt[44:76], tag[:])
	return pkt
}

// DecodePunchPacket validates magic, length, and PSK HMAC of a PUNCH_SYN or PUNCH_ACK datagram.
func DecodePunchPacket(pkt []byte, secretKey string) (kind byte, sessionID uint64, pubKey [32]byte, ok bool) {
	if len(pkt) < punchPktLen || pkt[0] != WireMagic0 || pkt[1] != WireMagic1 {
		return 0, 0, pubKey, false
	}
	kind = pkt[2]
	if kind != PktPunchSyn && kind != PktPunchAck {
		return 0, 0, pubKey, false
	}
	sessionID = binary.LittleEndian.Uint64(pkt[4:12])
	copy(pubKey[:], pkt[12:44])
	expected := ComputePunchMAC(secretKey, kind, sessionID, pubKey)
	if !hmac.Equal(pkt[44:76], expected[:]) {
		return 0, 0, pubKey, false
	}
	return kind, sessionID, pubKey, true
}

// replayWindow implements a 512-packet sliding anti-replay bitmap (matching kuku-remote's ReplayWindow).
type replayWindow struct {
	initialized bool
	highestSeq  uint64
	words       [8]uint64
}

func (w *replayWindow) checkAndAccept(seq uint64) bool {
	if !w.initialized {
		w.initialized = true
		w.highestSeq = seq
		w.words = [8]uint64{1}
		return true
	}
	if seq > w.highestSeq {
		shift := seq - w.highestSeq
		if shift >= 512 {
			w.words = [8]uint64{1}
		} else {
			wordShift := int(shift / 64)
			bitShift := uint(shift % 64)
			var next [8]uint64
			for dst := wordShift; dst < 8; dst++ {
				src := dst - wordShift
				next[dst] = w.words[src] << bitShift
				if bitShift > 0 && src > 0 {
					next[dst] |= w.words[src-1] >> (64 - bitShift)
				}
			}
			next[0] |= 1
			w.words = next
		}
		w.highestSeq = seq
		return true
	}
	diff := w.highestSeq - seq
	if diff >= 512 {
		return false
	}
	wi := int(diff / 64)
	mask := uint64(1) << (diff % 64)
	if w.words[wi]&mask != 0 {
		return false
	}
	w.words[wi] |= mask
	return true
}

// PeerCipher provides E2EE ChaCha20-Poly1305 AEAD encryption with anti-replay protection.
type PeerCipher struct {
	sessionID uint64
	txDir     byte
	rxDir     byte
	txAEAD    cipher.AEAD
	rxAEAD    cipher.AEAD
	txSeq     atomic.Uint64
	rxMu      sync.Mutex
	replay    replayWindow
}

// NewPeerCipher derives directional ChaCha20-Poly1305 session keys from X25519 ECDH + PSK via HKDF-SHA256.
func NewPeerCipher(sessionID uint64, isHost bool, localPriv [32]byte, remotePub [32]byte, secretKey string) (*PeerCipher, error) {
	shared, err := curve25519.X25519(localPriv[:], remotePub[:])
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 8+len(secretKey))
	binary.LittleEndian.PutUint64(salt[0:8], sessionID)
	copy(salt[8:], secretKey)

	reader := hkdf.New(sha256.New, shared, salt, []byte("localmcp-p2p-aead-v1"))
	var c2hKey, h2cKey [32]byte
	if _, err := io.ReadFull(reader, c2hKey[:]); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(reader, h2cKey[:]); err != nil {
		return nil, err
	}

	c2hAEAD, err := chacha20poly1305.New(c2hKey[:])
	if err != nil {
		return nil, err
	}
	h2cAEAD, err := chacha20poly1305.New(h2cKey[:])
	if err != nil {
		return nil, err
	}

	pc := &PeerCipher{sessionID: sessionID}
	if isHost {
		pc.txDir = DirHostToClient
		pc.rxDir = DirClientToHost
		pc.txAEAD = h2cAEAD
		pc.rxAEAD = c2hAEAD
	} else {
		pc.txDir = DirClientToHost
		pc.rxDir = DirHostToClient
		pc.txAEAD = c2hAEAD
		pc.rxAEAD = h2cAEAD
	}
	return pc, nil
}

func makeNonce(dir byte, sessionID uint64, seq uint64) [12]byte {
	var n [12]byte
	n[0] = dir
	n[1] = byte(sessionID)
	n[2] = byte(sessionID >> 8)
	n[3] = byte(sessionID >> 16)
	binary.LittleEndian.PutUint64(n[4:12], seq)
	return n
}

// Seal encrypts plaintext into a framed PktEncrypted datagram.
func (c *PeerCipher) Seal(plaintext []byte) []byte {
	seq := c.txSeq.Add(1)
	out := make([]byte, wireHeaderLen, wireHeaderLen+len(plaintext)+chacha20poly1305.Overhead)
	out[0] = WireMagic0
	out[1] = WireMagic1
	out[2] = PktEncrypted
	out[3] = c.txDir
	binary.LittleEndian.PutUint64(out[4:12], c.sessionID)
	binary.LittleEndian.PutUint64(out[12:20], seq)
	nonce := makeNonce(c.txDir, c.sessionID, seq)
	return c.txAEAD.Seal(out, nonce[:], plaintext, out[:wireHeaderLen])
}

// Open validates header, AEAD tag, and anti-replay window, returning the decrypted payload.
func (c *PeerCipher) Open(pkt []byte) ([]byte, error) {
	if len(pkt) < wireHeaderLen+chacha20poly1305.Overhead {
		return nil, errors.New("packet too short")
	}
	if pkt[0] != WireMagic0 || pkt[1] != WireMagic1 || pkt[2] != PktEncrypted {
		return nil, errors.New("invalid encrypted packet header")
	}
	if pkt[3] != c.rxDir {
		return nil, errors.New("unexpected packet direction")
	}
	sid := binary.LittleEndian.Uint64(pkt[4:12])
	if sid != c.sessionID {
		return nil, errors.New("session ID mismatch")
	}
	seq := binary.LittleEndian.Uint64(pkt[12:20])
	nonce := makeNonce(c.rxDir, c.sessionID, seq)
	plain, err := c.rxAEAD.Open(nil, nonce[:], pkt[wireHeaderLen:], pkt[:wireHeaderLen])
	if err != nil {
		return nil, err
	}
	c.rxMu.Lock()
	accepted := c.replay.checkAndAccept(seq)
	c.rxMu.Unlock()
	if !accepted {
		return nil, errors.New("replayed or stale packet")
	}
	return plain, nil
}

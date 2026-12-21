package core

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"unicode/utf16"
)

type sqliteRO struct {
	dbFile    *os.File
	walFile   *os.File
	walPages  map[uint32]int64
	pageSize  int
	usable    int
	textEnc   uint32
	dbPages   uint32
	scratchPg []byte
}

func (s *sqliteRO) close() {
	if s.walFile != nil {
		_ = s.walFile.Close()
	}
	if s.dbFile != nil {
		_ = s.dbFile.Close()
	}
}

func (s *sqliteRO) readPage(pgno uint32, dst []byte) error {
	if pgno == 0 || len(dst) < s.pageSize {
		return errors.New("invalid sqlite page read")
	}
	if s.walFile != nil {
		if off, ok := s.walPages[pgno]; ok {
			_, err := s.walFile.ReadAt(dst[:s.pageSize], off)
			return err
		}
	}
	if s.dbPages > 0 && pgno > s.dbPages {
		return io.EOF
	}
	off := int64(pgno-1) * int64(s.pageSize)
	_, err := s.dbFile.ReadAt(dst[:s.pageSize], off)
	return err
}

func walChecksum(data []byte, s0, s1 uint32, bigEnd bool) (uint32, uint32) {
	if bigEnd {
		for i := 0; i+8 <= len(data); i += 8 {
			s0 += binary.BigEndian.Uint32(data[i:i+4]) + s1
			s1 += binary.BigEndian.Uint32(data[i+4:i+8]) + s0
		}
	} else {
		for i := 0; i+8 <= len(data); i += 8 {
			s0 += binary.LittleEndian.Uint32(data[i:i+4]) + s1
			s1 += binary.LittleEndian.Uint32(data[i+4:i+8]) + s0
		}
	}
	return s0, s1
}

func (s *sqliteRO) indexWAL(walPath string) {
	wf, err := os.Open(walPath)
	if err != nil {
		return
	}
	st, err := wf.Stat()
	if err != nil || st.Size() < 32+24+int64(s.pageSize) {
		_ = wf.Close()
		return
	}
	var hdr [32]byte
	if _, err := wf.ReadAt(hdr[:], 0); err != nil {
		_ = wf.Close()
		return
	}
	magic := binary.BigEndian.Uint32(hdr[0:4])
	if magic != 0x377f0682 && magic != 0x377f0683 {
		_ = wf.Close()
		return
	}
	walPageSize := int(binary.BigEndian.Uint32(hdr[8:12]))
	if walPageSize != s.pageSize {
		_ = wf.Close()
		return
	}
	bigEnd := magic == 0x377f0683
	s0, s1 := walChecksum(hdr[0:24], 0, 0, bigEnd)
	if s0 != binary.BigEndian.Uint32(hdr[24:28]) || s1 != binary.BigEndian.Uint32(hdr[28:32]) {
		_ = wf.Close()
		return
	}
	salt1 := binary.BigEndian.Uint32(hdr[16:20])
	salt2 := binary.BigEndian.Uint32(hdr[20:24])

	committed := make(map[uint32]int64)
	pending := make(map[uint32]int64)
	frameSize := int64(24 + s.pageSize)
	var fhdr [24]byte

	for off := int64(32); off+frameSize <= st.Size(); off += frameSize {
		if _, err := wf.ReadAt(fhdr[:], off); err != nil {
			break
		}
		if binary.BigEndian.Uint32(fhdr[8:12]) != salt1 || binary.BigEndian.Uint32(fhdr[12:16]) != salt2 {
			break
		}
		if _, err := wf.ReadAt(s.scratchPg, off+24); err != nil {
			break
		}
		s0, s1 = walChecksum(fhdr[0:8], s0, s1, bigEnd)
		s0, s1 = walChecksum(s.scratchPg, s0, s1, bigEnd)
		if s0 != binary.BigEndian.Uint32(fhdr[16:20]) || s1 != binary.BigEndian.Uint32(fhdr[20:24]) {
			break
		}
		pgno := binary.BigEndian.Uint32(fhdr[0:4])
		dbSize := binary.BigEndian.Uint32(fhdr[4:8])
		if pgno > 0 {
			pending[pgno] = off + 24
		}
		if dbSize > 0 {
			for k, v := range pending {
				if k <= dbSize {
					committed[k] = v
				}
			}
			for k := range committed {
				if k > dbSize {
					delete(committed, k)
				}
			}
			s.dbPages = dbSize
			clear(pending)
		}
	}
	if len(committed) == 0 {
		_ = wf.Close()
		return
	}
	s.walFile = wf
	s.walPages = committed
}

func openSQLiteRO(dbPath string) (*sqliteRO, error) {
	f, err := os.Open(dbPath)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || st.Size() < 100 {
		_ = f.Close()
		return nil, errors.New("sqlite file too small")
	}
	var hdr [100]byte
	if _, err := f.ReadAt(hdr[:], 0); err != nil {
		_ = f.Close()
		return nil, err
	}
	if string(hdr[0:16]) != "SQLite format 3\x00" {
		_ = f.Close()
		return nil, errors.New("not a sqlite3 file")
	}
	ps := int(binary.BigEndian.Uint16(hdr[16:18]))
	if ps == 1 {
		ps = 65536
	}
	if ps < 512 || ps > 65536 || (ps&(ps-1)) != 0 {
		_ = f.Close()
		return nil, errors.New("invalid sqlite page size")
	}
	usable := ps - int(hdr[20])
	if usable < 480 {
		_ = f.Close()
		return nil, errors.New("invalid sqlite usable page size")
	}
	enc := binary.BigEndian.Uint32(hdr[56:60])
	if enc == 0 {
		enc = 1
	}
	dbPages := binary.BigEndian.Uint32(hdr[28:32])
	if dbPages == 0 {
		dbPages = uint32(st.Size() / int64(ps))
	}
	s := &sqliteRO{
		dbFile:    f,
		pageSize:  ps,
		usable:    usable,
		textEnc:   enc,
		dbPages:   dbPages,
		scratchPg: make([]byte, ps),
	}
	s.indexWAL(dbPath + "-wal")
	return s, nil
}

func readSQLiteVarint(b []byte) (int64, int) {
	var v uint64
	for i := 0; i < 8 && i < len(b); i++ {
		c := b[i]
		v = (v << 7) | uint64(c&0x7f)
		if c&0x80 == 0 {
			return int64(v), i + 1
		}
	}
	if len(b) >= 9 {
		v = (v << 8) | uint64(b[8])
		return int64(v), 9
	}
	return 0, 0
}

func (s *sqliteRO) readCellPayload(page []byte, cellOffset int) ([]byte, int64, bool) {
	if cellOffset < 0 || cellOffset >= s.usable {
		return nil, 0, false
	}
	cell := page[cellOffset:s.usable]
	payloadLen64, n1 := readSQLiteVarint(cell)
	if n1 == 0 || payloadLen64 < 0 || payloadLen64 > 32*1024*1024 {
		return nil, 0, false
	}
	rowID, n2 := readSQLiteVarint(cell[n1:])
	if n2 == 0 {
		return nil, 0, false
	}
	pLen := int(payloadLen64)
	dataStart := cellOffset + n1 + n2
	if dataStart > s.usable {
		return nil, 0, false
	}

	maxLocal := s.usable - 35
	if pLen <= maxLocal {
		if dataStart+pLen > s.usable {
			return nil, 0, false
		}
		return page[dataStart : dataStart+pLen], rowID, true
	}

	minLocal := ((s.usable - 12) * 32 / 255) - 23
	k := minLocal + ((pLen - minLocal) % (s.usable - 4))
	localLen := k
	if localLen > maxLocal {
		localLen = minLocal
	}
	if dataStart+localLen+4 > s.usable {
		return nil, 0, false
	}
	full := make([]byte, pLen)
	copy(full, page[dataStart:dataStart+localLen])
	written := localLen
	ovPg := binary.BigEndian.Uint32(page[dataStart+localLen : dataStart+localLen+4])

	for hops := 0; ovPg != 0 && written < pLen && hops < 16384; hops++ {
		if err := s.readPage(ovPg, s.scratchPg); err != nil {
			return nil, 0, false
		}
		nextOv := binary.BigEndian.Uint32(s.scratchPg[0:4])
		chunk := s.usable - 4
		if rem := pLen - written; rem < chunk {
			chunk = rem
		}
		copy(full[written:], s.scratchPg[4:4+chunk])
		written += chunk
		ovPg = nextOv
	}
	if written < pLen {
		return nil, 0, false
	}
	return full, rowID, true
}

func sqliteSerialSize(st int64) int {
	switch st {
	case 0, 8, 9:
		return 0
	case 1:
		return 1
	case 2:
		return 2
	case 3:
		return 3
	case 4:
		return 4
	case 5:
		return 6
	case 6, 7:
		return 8
	default:
		if st >= 12 {
			return int((st - 12) / 2)
		}
		return -1
	}
}

func (s *sqliteRO) decodeValue(st int64, raw []byte) string {
	switch st {
	case 0:
		return ""
	case 1:
		return strconv.FormatInt(int64(int8(raw[0])), 10)
	case 2:
		return strconv.FormatInt(int64(int16(binary.BigEndian.Uint16(raw))), 10)
	case 3:
		v := (int32(raw[0]) << 24) | (int32(raw[1]) << 16) | (int32(raw[2]) << 8)
		return strconv.FormatInt(int64(v>>8), 10)
	case 4:
		return strconv.FormatInt(int64(int32(binary.BigEndian.Uint32(raw))), 10)
	case 5:
		v := (int64(raw[0]) << 56) | (int64(raw[1]) << 48) | (int64(raw[2]) << 40) |
			(int64(raw[3]) << 32) | (int64(raw[4]) << 24) | (int64(raw[5]) << 16)
		return strconv.FormatInt(v>>16, 10)
	case 6:
		return strconv.FormatInt(int64(binary.BigEndian.Uint64(raw)), 10)
	case 7:
		f := math.Float64frombits(binary.BigEndian.Uint64(raw))
		return strconv.FormatFloat(f, 'g', -1, 64)
	case 8:
		return "0"
	case 9:
		return "1"
	default:
		if st >= 13 && st%2 == 1 && (s.textEnc == 2 || s.textEnc == 3) && len(raw) >= 2 {
			u16 := make([]uint16, len(raw)/2)
			for i := range u16 {
				if s.textEnc == 2 {
					u16[i] = binary.LittleEndian.Uint16(raw[i*2:])
				} else {
					u16[i] = binary.BigEndian.Uint16(raw[i*2:])
				}
			}
			return string(utf16.Decode(u16))
		}
		return string(raw)
	}
}

func (s *sqliteRO) decodeSelectedColumns(payload []byte, rowID int64, colIndices []int, rowIDCol int, out []string) bool {
	for i := range out {
		out[i] = ""
	}
	hdrLen64, pos := readSQLiteVarint(payload)
	if pos == 0 || hdrLen64 < int64(pos) || hdrLen64 > int64(len(payload)) {
		return false
	}
	hdrEnd := int(hdrLen64)
	bodyOff := hdrEnd

	maxWanted := -1
	for _, want := range colIndices {
		if want > maxWanted {
			maxWanted = want
		}
	}
	if maxWanted < 0 {
		for outIdx, want := range colIndices {
			if want == -2 {
				out[outIdx] = strconv.FormatInt(rowID, 10)
			}
		}
		return true
	}

	for colIdx := 0; pos < hdrEnd && colIdx <= maxWanted; colIdx++ {
		st, n := readSQLiteVarint(payload[pos:hdrEnd])
		if n == 0 {
			return false
		}
		pos += n
		sz := sqliteSerialSize(st)
		if sz < 0 || bodyOff+sz > len(payload) {
			return false
		}
		for outIdx, want := range colIndices {
			if want == colIdx {
				if colIdx == rowIDCol && st == 0 {
					out[outIdx] = strconv.FormatInt(rowID, 10)
				} else {
					out[outIdx] = s.decodeValue(st, payload[bodyOff:bodyOff+sz])
				}
			}
		}
		bodyOff += sz
	}
	for outIdx, want := range colIndices {
		if want == -2 || (want == rowIDCol && out[outIdx] == "") {
			out[outIdx] = strconv.FormatInt(rowID, 10)
		}
	}
	return true
}

func (s *sqliteRO) walkTableBTree(rootPg uint32, colIndices []int, rowIDCol int, onRow func([]string) bool) error {
	visited := make(map[uint32]struct{}, 64)
	rowVals := make([]string, len(colIndices))
	pageBuf := make([]byte, s.pageSize)
	stopped := false

	var visit func(pgno uint32, depth int) error
	visit = func(pgno uint32, depth int) error {
		if stopped || pgno == 0 || depth > 32 {
			return nil
		}
		if _, dup := visited[pgno]; dup || len(visited) > 262144 {
			return nil
		}
		visited[pgno] = struct{}{}

		if err := s.readPage(pgno, pageBuf); err != nil {
			return err
		}
		hdrOff := 0
		if pgno == 1 {
			hdrOff = 100
		}
		if hdrOff+8 > s.usable {
			return nil
		}
		pageType := pageBuf[hdrOff]
		cellCount := int(binary.BigEndian.Uint16(pageBuf[hdrOff+3 : hdrOff+5]))

		switch pageType {
		case 0x0d: // Leaf table B-tree page
			ptrBase := hdrOff + 8
			if ptrBase+cellCount*2 > s.usable {
				return nil
			}
			for i := 0; i < cellCount; i++ {
				ptr := int(binary.BigEndian.Uint16(pageBuf[ptrBase+i*2 : ptrBase+i*2+2]))
				payload, rowID, ok := s.readCellPayload(pageBuf, ptr)
				if !ok {
					continue
				}
				if !s.decodeSelectedColumns(payload, rowID, colIndices, rowIDCol, rowVals) {
					continue
				}
				if !onRow(rowVals) {
					stopped = true
					return nil
				}
			}

		case 0x05: // Interior table B-tree page
			if hdrOff+12 > s.usable {
				return nil
			}
			rightChild := binary.BigEndian.Uint32(pageBuf[hdrOff+8 : hdrOff+12])
			ptrBase := hdrOff + 12
			if ptrBase+cellCount*2 > s.usable {
				return nil
			}
			children := make([]uint32, 0, cellCount+1)
			for i := 0; i < cellCount; i++ {
				ptr := int(binary.BigEndian.Uint16(pageBuf[ptrBase+i*2 : ptrBase+i*2+2]))
				if ptr < 0 || ptr+4 > s.usable {
					continue
				}
				children = append(children, binary.BigEndian.Uint32(pageBuf[ptr:ptr+4]))
			}
			if rightChild != 0 {
				children = append(children, rightChild)
			}
			for _, ch := range children {
				if err := visit(ch, depth+1); err != nil || stopped {
					return err
				}
			}
		}
		return nil
	}
	return visit(rootPg, 0)
}

func stripSQLComments(sqlText string) string {
	var b strings.Builder
	b.Grow(len(sqlText))
	for i := 0; i < len(sqlText); i++ {
		ch := sqlText[i]
		if ch == '\'' || ch == '"' || ch == '`' {
			quote := ch
			b.WriteByte(ch)
			for i++; i < len(sqlText); i++ {
				b.WriteByte(sqlText[i])
				if sqlText[i] == quote {
					if i+1 < len(sqlText) && sqlText[i+1] == quote {
						i++
						b.WriteByte(sqlText[i])
						continue
					}
					break
				}
			}
			continue
		}
		if ch == '-' && i+1 < len(sqlText) && sqlText[i+1] == '-' {
			for i += 2; i < len(sqlText) && sqlText[i] != '\n'; i++ {
			}
			b.WriteByte(' ')
			continue
		}
		if ch == '/' && i+1 < len(sqlText) && sqlText[i+1] == '*' {
			for i += 2; i+1 < len(sqlText) && !(sqlText[i] == '*' && sqlText[i+1] == '/'); i++ {
			}
			i++
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func parseCreateTableColumns(createSQL string) (cols []string, rowIDCol int) {
	rowIDCol = -1
	clean := stripSQLComments(createSQL)
	openIdx := -1
	closeIdx := -1
	depth := 0
	for i := 0; i < len(clean); i++ {
		ch := clean[i]
		if ch == '\'' || ch == '"' || ch == '`' || ch == '[' {
			endQuote := ch
			if ch == '[' {
				endQuote = ']'
			}
			for i++; i < len(clean); i++ {
				if clean[i] == endQuote {
					if endQuote != ']' && i+1 < len(clean) && clean[i+1] == endQuote {
						i++
						continue
					}
					break
				}
			}
			continue
		}
		if ch == '(' {
			if depth == 0 {
				openIdx = i
			}
			depth++
		} else if ch == ')' {
			depth--
			if depth == 0 && openIdx >= 0 {
				closeIdx = i
				break
			}
		}
	}
	if openIdx < 0 || closeIdx <= openIdx {
		return nil, -1
	}

	body := clean[openIdx+1 : closeIdx]
	var parts []string
	start := 0
	depth = 0
	for i := 0; i < len(body); i++ {
		ch := body[i]
		if ch == '\'' || ch == '"' || ch == '`' || ch == '[' {
			endQuote := ch
			if ch == '[' {
				endQuote = ']'
			}
			for i++; i < len(body); i++ {
				if body[i] == endQuote {
					if endQuote != ']' && i+1 < len(body) && body[i+1] == endQuote {
						i++
						continue
					}
					break
				}
			}
			continue
		}
		if ch == '(' {
			depth++
		} else if ch == ')' && depth > 0 {
			depth--
		} else if ch == ',' && depth == 0 {
			parts = append(parts, body[start:i])
			start = i + 1
		}
	}
	parts = append(parts, body[start:])

	isWithoutRowID := strings.Contains(strings.ToUpper(clean[closeIdx+1:]), "WITHOUT ROWID")
	var tablePKCol string
	hasTablePK := false
	for _, raw := range parts {
		def := strings.TrimSpace(raw)
		if def == "" || def[0] == '"' || def[0] == '`' || def[0] == '[' {
			continue
		}
		upper := strings.ToUpper(def)
		isConstraint := strings.HasPrefix(upper, "CONSTRAINT ")
		if strings.HasPrefix(upper, "PRIMARY ") || strings.HasPrefix(upper, "PRIMARY(") || (isConstraint && strings.Contains(upper, "PRIMARY ")) {
			hasTablePK = true
			pOpen := strings.IndexByte(def, '(')
			pClose := strings.LastIndexByte(def, ')')
			if pOpen >= 0 && pClose > pOpen {
				inner := strings.TrimSpace(def[pOpen+1 : pClose])
				if !strings.Contains(inner, ",") {
					pkTokens := strings.Fields(inner)
					hasDesc := false
					for _, t := range pkTokens[1:] {
						if strings.EqualFold(t, "DESC") {
							hasDesc = true
						}
					}
					if len(pkTokens) > 0 && !hasDesc {
						colTok := pkTokens[0]
						if len(colTok) >= 2 && (colTok[0] == '"' || colTok[0] == '`' || colTok[0] == '[') {
							endQ := colTok[0]
							if endQ == '[' {
								endQ = ']'
							}
							colTok = strings.TrimSuffix(colTok[1:], string(endQ))
							if endQ != ']' {
								colTok = strings.ReplaceAll(colTok, string([]byte{endQ, endQ}), string(endQ))
							}
						}
						tablePKCol = strings.ToLower(colTok)
					}
				} else {
					tablePKCol = ""
				}
			}
		}
	}

	for _, raw := range parts {
		def := strings.TrimSpace(raw)
		if def == "" {
			continue
		}
		if def[0] != '"' && def[0] != '`' && def[0] != '[' {
			upper := strings.ToUpper(def)
			if strings.HasPrefix(upper, "CONSTRAINT ") ||
				strings.HasPrefix(upper, "PRIMARY ") || strings.HasPrefix(upper, "PRIMARY(") ||
				strings.HasPrefix(upper, "FOREIGN ") ||
				strings.HasPrefix(upper, "UNIQUE ") || strings.HasPrefix(upper, "UNIQUE(") ||
				strings.HasPrefix(upper, "CHECK ") || strings.HasPrefix(upper, "CHECK(") {
				continue
			}
		}
		var name, rest string
		if def[0] == '"' || def[0] == '`' || def[0] == '[' {
			endQuote := def[0]
			if def[0] == '[' {
				endQuote = ']'
			}
			end := 1
			for end < len(def) {
				if def[end] == endQuote {
					if endQuote != ']' && end+1 < len(def) && def[end+1] == endQuote {
						end += 2
						continue
					}
					break
				}
				end++
			}
			name = def[1:end]
			if endQuote != ']' {
				name = strings.ReplaceAll(name, string([]byte{endQuote, endQuote}), string(endQuote))
			}
			if end+1 < len(def) {
				rest = strings.TrimSpace(def[end+1:])
			}
		} else {
			idx := strings.IndexAny(def, " \t\r\n(")
			if idx < 0 {
				name = def
			} else {
				name = def[:idx]
				rest = strings.TrimSpace(def[idx:])
			}
		}
		if name == "" {
			continue
		}
		colIdx := len(cols)
		lowerName := strings.ToLower(name)
		cols = append(cols, lowerName)
		if !isWithoutRowID && rest != "" {
			tokens := strings.Fields(strings.ToUpper(rest))
			if len(tokens) >= 1 && tokens[0] == "INTEGER" {
				if hasTablePK {
					if tablePKCol != "" && lowerName == tablePKCol {
						rowIDCol = colIdx
					}
				} else if len(tokens) >= 3 {
					for ti := 1; ti+1 < len(tokens); ti++ {
						if tokens[ti] == "PRIMARY" && (tokens[ti+1] == "KEY" || strings.HasPrefix(tokens[ti+1], "KEY(")) {
							if !(ti+2 < len(tokens) && tokens[ti+2] == "DESC") {
								rowIDCol = colIdx
							}
							break
						}
					}
				}
			}
		}
	}
	return cols, rowIDCol
}

// QuerySQLiteTable reads selected columns from a single SQLite3 table (including live WAL frames)
// using a zero-CGO, zero-dependency pure-Go B-tree reader with a single 4KB-64KB page buffer.
// Returning false from onRow stops the scan early.
func QuerySQLiteTable(dbPath, tableName string, columns []string, onRow func(vals []string) bool) error {
	s, err := openSQLiteRO(dbPath)
	if err != nil {
		return err
	}
	defer s.close()

	var rootPg uint32
	var createSQL string
	_ = s.walkTableBTree(1, []int{0, 1, 3, 4}, -1, func(vals []string) bool {
		if vals[0] == "table" && strings.EqualFold(vals[1], tableName) {
			if pg, err := strconv.ParseUint(vals[2], 10, 32); err == nil && pg > 0 {
				rootPg = uint32(pg)
				createSQL = vals[3]
				return false
			}
		}
		return true
	})
	if rootPg == 0 || createSQL == "" {
		return fmt.Errorf("sqlite table %q not found", tableName)
	}

	tableCols, rowIDCol := parseCreateTableColumns(createSQL)
	if len(tableCols) == 0 {
		return fmt.Errorf("failed to parse schema for table %q", tableName)
	}

	colIndices := make([]int, len(columns))
	for i, want := range columns {
		lw := strings.ToLower(strings.TrimSpace(want))
		found := -1
		for idx, tc := range tableCols {
			if tc == lw {
				found = idx
				break
			}
		}
		if found < 0 && (lw == "rowid" || lw == "_rowid_" || lw == "oid") {
			found = -2
		}
		if found == -1 {
			return fmt.Errorf("column %q not found in table %q", want, tableName)
		}
		colIndices[i] = found
	}

	return s.walkTableBTree(rootPg, colIndices, rowIDCol, onRow)
}

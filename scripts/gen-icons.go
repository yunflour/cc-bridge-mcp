//go:build ignore

// Generates LocalMCP app, web, tray, and Windows PE (.syso) icons matching upstream desktop/icon-gen.cjs.
// Usage: go run ./scripts/gen-icons.go
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
)

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func blendPixel(buf []byte, idx int, r, g, b, alpha float64) {
	a := clamp01(alpha)
	if a <= 0 {
		return
	}
	dstA := float64(buf[idx+3]) / 255.0
	outA := a + dstA*(1-a)
	if outA <= 0 {
		return
	}
	buf[idx] = uint8(math.Round((r*a + float64(buf[idx])*dstA*(1-a)) / outA))
	buf[idx+1] = uint8(math.Round((g*a + float64(buf[idx+1])*dstA*(1-a)) / outA))
	buf[idx+2] = uint8(math.Round((b*a + float64(buf[idx+2])*dstA*(1-a)) / outA))
	buf[idx+3] = uint8(math.Round(outA * 255.0))
}

func sdRoundedBox(px, py, cx, cy, halfW, halfH, radius float64) float64 {
	dx := math.Abs(px-cx) - (halfW - radius)
	dy := math.Abs(py-cy) - (halfH - radius)
	ox := math.Max(dx, 0)
	oy := math.Max(dy, 0)
	return math.Hypot(ox, oy) + math.Min(math.Max(dx, dy), 0) - radius
}

func sdSegment(px, py, ax, ay, bx, by float64) float64 {
	vx, vy := bx-ax, by-ay
	wx, wy := px-ax, py-ay
	lenSq := vx*vx + vy*vy
	t := 0.0
	if lenSq > 0 {
		t = clamp01((wx*vx + wy*vy) / lenSq)
	}
	return math.Hypot(px-(ax+t*vx), py-(ay+t*vy))
}

var statusColors = map[string][3]float64{
	"healthy": {16, 185, 129},
	"partial": {245, 158, 11},
	"error":   {239, 68, 68},
	"stopped": {148, 163, 184},
}

// createAppIconPNG mirrors upstream desktop/icon-gen.cjs createAppIconPng(size, status).
func createAppIconPNG(size int, status string) ([]byte, error) {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	rgba := img.Pix
	sz := float64(size)
	center := (sz - 1) / 2.0
	half := sz * 0.42
	radius := sz * 0.22
	stroke := math.Max(1.5, sz*0.078)

	for y := 0; y < size; y++ {
		t := float64(y) / math.Max(1, sz-1)
		bgR := math.Round(36 + (24-36)*t)
		bgG := math.Round(36 + (24-36)*t)
		bgB := math.Round(40 + (27-40)*t)
		fy := float64(y)
		for x := 0; x < size; x++ {
			fx := float64(x)
			idx := (y*size + x) * 4
			dBox := sdRoundedBox(fx, fy, center, center, half, half, radius)
			boxAlpha := clamp01(0.5 - dBox)
			if boxAlpha > 0 {
				blendPixel(rgba, idx, bgR, bgG, bgB, boxAlpha)
			}

			dTop := sdSegment(fx, fy, sz*0.30, sz*0.36, sz*0.46, sz*0.50)
			dBot := sdSegment(fx, fy, sz*0.46, sz*0.50, sz*0.30, sz*0.64)
			dBar := sdSegment(fx, fy, sz*0.53, sz*0.63, sz*0.70, sz*0.63)
			glyphDist := math.Min(math.Min(dTop, dBot), dBar) - stroke*0.5
			glyphAlpha := clamp01(0.65-glyphDist) * boxAlpha
			if glyphAlpha > 0 {
				blendPixel(rgba, idx, 255, 255, 255, glyphAlpha)
			}
		}
	}

	if col, ok := statusColors[status]; ok {
		dotCx := sz * 0.76
		dotCy := sz * 0.76
		dotR := math.Max(2.6, sz*0.20)
		ringR := dotR + math.Max(1.1, sz*0.055)
		for y := 0; y < size; y++ {
			fy := float64(y)
			for x := 0; x < size; x++ {
				fx := float64(x)
				idx := (y*size + x) * 4
				dist := math.Hypot(fx-dotCx, fy-dotCy)
				ringAlpha := clamp01(0.6 - (dist - ringR))
				if ringAlpha > 0 {
					blendPixel(rgba, idx, 15, 23, 42, ringAlpha)
				}
				dotAlpha := clamp01(0.6 - (dist - dotR))
				if dotAlpha > 0 {
					blendPixel(rgba, idx, col[0], col[1], col[2], dotAlpha)
				}
			}
		}
	}

	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type icoEntry struct {
	size int
	png  []byte
}

func buildICO(entries []icoEntry) []byte {
	var out bytes.Buffer
	_ = binary.Write(&out, binary.LittleEndian, uint16(0))
	_ = binary.Write(&out, binary.LittleEndian, uint16(1))
	_ = binary.Write(&out, binary.LittleEndian, uint16(len(entries)))

	offset := uint32(6 + len(entries)*16)
	for _, e := range entries {
		dim := uint8(e.size)
		if e.size >= 256 {
			dim = 0
		}
		out.WriteByte(dim)
		out.WriteByte(dim)
		out.WriteByte(0)
		out.WriteByte(0)
		_ = binary.Write(&out, binary.LittleEndian, uint16(1))
		_ = binary.Write(&out, binary.LittleEndian, uint16(32))
		_ = binary.Write(&out, binary.LittleEndian, uint32(len(e.png)))
		_ = binary.Write(&out, binary.LittleEndian, offset)
		offset += uint32(len(e.png))
	}
	for _, e := range entries {
		out.Write(e.png)
	}
	return out.Bytes()
}

// buildRsrcSyso creates a valid Windows COFF .syso containing RT_ICON (IDs 1..N) and RT_GROUP_ICON (ID 1).
func buildRsrcSyso(machine uint16, relocType uint16, entries []icoEntry) []byte {
	const (
		rtIcon      = 3
		rtGroupIcon = 14
		langEnUS    = 0x0409
		dirFlag     = 0x80000000
	)

	// Build GRPICONDIR payload for RT_GROUP_ICON ID 1.
	var grp bytes.Buffer
	_ = binary.Write(&grp, binary.LittleEndian, uint16(0))
	_ = binary.Write(&grp, binary.LittleEndian, uint16(1))
	_ = binary.Write(&grp, binary.LittleEndian, uint16(len(entries)))
	for i, e := range entries {
		dim := uint8(e.size)
		if e.size >= 256 {
			dim = 0
		}
		grp.WriteByte(dim)
		grp.WriteByte(dim)
		grp.WriteByte(0)
		grp.WriteByte(0)
		_ = binary.Write(&grp, binary.LittleEndian, uint16(1))
		_ = binary.Write(&grp, binary.LittleEndian, uint16(32))
		_ = binary.Write(&grp, binary.LittleEndian, uint32(len(e.png)))
		_ = binary.Write(&grp, binary.LittleEndian, uint16(i+1))
	}
	grpBytes := grp.Bytes()

	nIcons := len(entries)

	// Layout of .rsrc section:
	//   rootDir:          16 + 2*8 = 32 bytes
	//   iconTypeDir:      16 + nIcons*8
	//   groupTypeDir:     16 + 1*8 = 24 bytes
	//   iconLangDirs:     nIcons * (16 + 8) = nIcons * 24 bytes
	//   groupLangDir:     16 + 8 = 24 bytes
	//   dataEntries:      (nIcons + 1) * 16 bytes
	//   payloads:         4-byte aligned PNGs + grpBytes
	rootOff := uint32(0)
	iconTypeOff := rootOff + 32
	groupTypeOff := iconTypeOff + uint32(16+nIcons*8)
	iconLangBase := groupTypeOff + 24
	groupLangOff := iconLangBase + uint32(nIcons*24)
	dataEntryBase := groupLangOff + 24
	payloadBase := dataEntryBase + uint32((nIcons+1)*16)

	var rsrc bytes.Buffer
	writeDirHeader := func(numIDs uint16) {
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // Characteristics
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0)) // TimeDateStamp
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // MajorVersion
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // MinorVersion
		_ = binary.Write(&rsrc, binary.LittleEndian, uint16(0)) // NumberOfNamedEntries
		_ = binary.Write(&rsrc, binary.LittleEndian, numIDs)    // NumberOfIdEntries
	}
	writeDirEntry := func(id, offset uint32) {
		_ = binary.Write(&rsrc, binary.LittleEndian, id)
		_ = binary.Write(&rsrc, binary.LittleEndian, offset)
	}

	// Root directory
	writeDirHeader(2)
	writeDirEntry(rtIcon, iconTypeOff|dirFlag)
	writeDirEntry(rtGroupIcon, groupTypeOff|dirFlag)

	// RT_ICON level-2 directory
	writeDirHeader(uint16(nIcons))
	for i := 0; i < nIcons; i++ {
		writeDirEntry(uint32(i+1), (iconLangBase+uint32(i*24))|dirFlag)
	}

	// RT_GROUP_ICON level-2 directory
	writeDirHeader(1)
	writeDirEntry(1, groupLangOff|dirFlag)

	// Level-3 language directories for each RT_ICON
	for i := 0; i < nIcons; i++ {
		writeDirHeader(1)
		writeDirEntry(langEnUS, dataEntryBase+uint32(i*16))
	}

	// Level-3 language directory for RT_GROUP_ICON
	writeDirHeader(1)
	writeDirEntry(langEnUS, dataEntryBase+uint32(nIcons*16))

	// Compute aligned payload offsets
	align4 := func(v uint32) uint32 { return (v + 3) &^ 3 }
	payloadOffs := make([]uint32, nIcons+1)
	cur := payloadBase
	for i, e := range entries {
		payloadOffs[i] = cur
		cur = align4(cur + uint32(len(e.png)))
	}
	payloadOffs[nIcons] = cur

	// Data entries + collect relocation offsets
	relocOffsets := make([]uint32, 0, nIcons+1)
	for i, e := range entries {
		relocOffsets = append(relocOffsets, uint32(rsrc.Len()))
		_ = binary.Write(&rsrc, binary.LittleEndian, payloadOffs[i])
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(len(e.png)))
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0))
		_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0))
	}
	relocOffsets = append(relocOffsets, uint32(rsrc.Len()))
	_ = binary.Write(&rsrc, binary.LittleEndian, payloadOffs[nIcons])
	_ = binary.Write(&rsrc, binary.LittleEndian, uint32(len(grpBytes)))
	_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0))
	_ = binary.Write(&rsrc, binary.LittleEndian, uint32(0))

	// Write payloads with 4-byte padding
	for _, e := range entries {
		rsrc.Write(e.png)
		for rsrc.Len()%4 != 0 {
			rsrc.WriteByte(0)
		}
	}
	rsrc.Write(grpBytes)
	for rsrc.Len()%4 != 0 {
		rsrc.WriteByte(0)
	}

	rsrcBytes := rsrc.Bytes()
	rawPtr := uint32(20 + 40)
	relocPtr := rawPtr + uint32(len(rsrcBytes))
	symPtr := relocPtr + uint32(len(relocOffsets)*10)

	var coff bytes.Buffer
	// COFF File Header (20 bytes)
	_ = binary.Write(&coff, binary.LittleEndian, machine)
	_ = binary.Write(&coff, binary.LittleEndian, uint16(1)) // NumberOfSections
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0)) // TimeDateStamp
	_ = binary.Write(&coff, binary.LittleEndian, symPtr)    // PointerToSymbolTable
	_ = binary.Write(&coff, binary.LittleEndian, uint32(1)) // NumberOfSymbols
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0)) // SizeOfOptionalHeader
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0)) // Characteristics

	// Section Header (40 bytes)
	coff.Write([]byte{'.', 'r', 's', 'r', 'c', 0, 0, 0})
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))              // VirtualSize
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))              // VirtualAddress
	_ = binary.Write(&coff, binary.LittleEndian, uint32(len(rsrcBytes))) // SizeOfRawData
	_ = binary.Write(&coff, binary.LittleEndian, rawPtr)                 // PointerToRawData
	_ = binary.Write(&coff, binary.LittleEndian, relocPtr)               // PointerToRelocations
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0))              // PointerToLinenumbers
	_ = binary.Write(&coff, binary.LittleEndian, uint16(len(relocOffsets)))
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0))          // NumberOfLinenumbers
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0x40000040)) // INITIALIZED_DATA | MEM_READ

	// Section Raw Data
	coff.Write(rsrcBytes)

	// Relocations (10 bytes each)
	for _, off := range relocOffsets {
		_ = binary.Write(&coff, binary.LittleEndian, off)
		_ = binary.Write(&coff, binary.LittleEndian, uint32(0)) // SymbolTableIndex (.rsrc)
		_ = binary.Write(&coff, binary.LittleEndian, relocType)
	}

	// Symbol Table (18 bytes)
	coff.Write([]byte{'.', 'r', 's', 'r', 'c', 0, 0, 0})
	_ = binary.Write(&coff, binary.LittleEndian, uint32(0)) // Value
	_ = binary.Write(&coff, binary.LittleEndian, int16(1))  // SectionNumber (1-based)
	_ = binary.Write(&coff, binary.LittleEndian, uint16(0)) // Type
	coff.WriteByte(3)                                       // StorageClass = IMAGE_SYM_CLASS_STATIC
	coff.WriteByte(0)                                       // NumberOfAuxSymbols

	// String Table (4 bytes, empty)
	_ = binary.Write(&coff, binary.LittleEndian, uint32(4))

	return coff.Bytes()
}

const upstreamSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 128 128">
  <defs>
    <linearGradient id="bg" x1="0" y1="0" x2="0" y2="1">
      <stop offset="0%" stop-color="#242428"/>
      <stop offset="100%" stop-color="#18181b"/>
    </linearGradient>
  </defs>
  <rect x="10" y="10" width="108" height="108" rx="28" fill="url(#bg)"/>
  <path d="M38.4 46.1L58.9 64L38.4 81.9" fill="none" stroke="#ffffff" stroke-width="10" stroke-linecap="round" stroke-linejoin="round"/>
  <line x1="67.8" y1="80.6" x2="89.6" y2="80.6" stroke="#ffffff" stroke-width="10" stroke-linecap="round"/>
</svg>
`

func mustWrite(path string, data []byte) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		panic(err)
	}
	fmt.Printf("Wrote %s (%d bytes)\n", path, len(data))
}

func main() {
	icoSizes := []int{16, 32, 48, 256}
	entries := make([]icoEntry, 0, len(icoSizes))
	for _, sz := range icoSizes {
		data, err := createAppIconPNG(sz, "")
		if err != nil {
			panic(err)
		}
		entries = append(entries, icoEntry{size: sz, png: data})
	}

	png512, err := createAppIconPNG(512, "")
	if err != nil {
		panic(err)
	}
	tray32, err := createAppIconPNG(32, "healthy")
	if err != nil {
		panic(err)
	}

	mustWrite(filepath.Join("internal", "ui", "public", "favicon.png"), png512)
	mustWrite(filepath.Join("internal", "ui", "public", "favicon.ico"), buildICO(entries))
	mustWrite(filepath.Join("internal", "ui", "public", "icon.svg"), []byte(upstreamSVG))
	mustWrite(filepath.Join("internal", "tray", "tray_icon_windows.png"), tray32)
	mustWrite(filepath.Join("cmd", "localmcp", "rsrc_windows_amd64.syso"), buildRsrcSyso(0x8664, 0x0003, entries))
	mustWrite(filepath.Join("cmd", "localmcp", "rsrc_windows_arm64.syso"), buildRsrcSyso(0xAA64, 0x0002, entries))
}

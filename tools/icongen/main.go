// Writes a COFF .syso holding an icon resource (RT_ICON + RT_GROUP_ICON) for the Go linker.
package main

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"os"
)

func main() {
	sizes := []int{256, 64, 48, 32, 24, 16}
	var imgs [][]byte
	for _, s := range sizes {
		b, err := os.ReadFile("icon" + itoa(s) + ".png")
		if err != nil {
			panic(err)
		}
		if _, err := png.Decode(bytes.NewReader(b)); err != nil {
			panic(err)
		}
		imgs = append(imgs, b)
	}
	n := len(imgs)
	// group icon directory
	var grp bytes.Buffer
	w := func(buf *bytes.Buffer, v any) { binary.Write(buf, binary.LittleEndian, v) }
	w(&grp, uint16(0))
	w(&grp, uint16(1))
	w(&grp, uint16(n))
	for i, s := range sizes {
		d := uint8(s)
		if s >= 256 {
			d = 0
		}
		w(&grp, d)
		w(&grp, d)
		w(&grp, uint8(0))
		w(&grp, uint8(0))
		w(&grp, uint16(1))
		w(&grp, uint16(32))
		w(&grp, uint32(len(imgs[i])))
		w(&grp, uint16(i+1))
	}
	blobs := append(imgs, grp.Bytes())

	// layout: root dir (2 entries) | icon dir (n) | group dir (1) | n+1 lang dirs (1 entry each) | n+1 data entries | blobs
	dirSize := func(e int) int { return 16 + 8*e }
	root := 0
	iconDir := root + dirSize(2)
	grpDir := iconDir + dirSize(n)
	langDirs := grpDir + dirSize(1)
	dataEntries := langDirs + (n+1)*dirSize(1)
	blobStart := dataEntries + (n+1)*16
	var offs []int
	cur := blobStart
	for _, b := range blobs {
		cur = (cur + 7) &^ 7
		offs = append(offs, cur)
		cur += len(b)
	}
	sec := make([]byte, (cur+7)&^7)
	put32 := func(o int, v uint32) { binary.LittleEndian.PutUint32(sec[o:], v) }
	put16 := func(o int, v uint16) { binary.LittleEndian.PutUint16(sec[o:], v) }
	dir := func(o, ids int) { put16(o+14, uint16(ids)) }
	entry := func(o, i int, id uint32, target int, isDir bool) {
		t := uint32(target)
		if isDir {
			t |= 0x80000000
		}
		put32(o+16+8*i, id)
		put32(o+16+8*i+4, t)
	}
	dir(root, 2)
	entry(root, 0, 3, iconDir, true) // RT_ICON
	entry(root, 1, 14, grpDir, true) // RT_GROUP_ICON
	dir(iconDir, n)
	for i := 0; i < n; i++ {
		entry(iconDir, i, uint32(i+1), langDirs+i*dirSize(1), true)
	}
	dir(grpDir, 1)
	entry(grpDir, 0, 1, langDirs+n*dirSize(1), true)
	var relocs []uint32
	for i := 0; i <= n; i++ {
		ld := langDirs + i*dirSize(1)
		dir(ld, 1)
		entry(ld, 0, 0x0409, dataEntries+i*16, false)
		de := dataEntries + i*16
		put32(de, uint32(offs[i])) // RVA, fixed up by relocation
		put32(de+4, uint32(len(blobs[i])))
		relocs = append(relocs, uint32(de))
		copy(sec[offs[i]:], blobs[i])
	}

	var f bytes.Buffer
	const hdr, shdr = 20, 40
	rawPtr := hdr + shdr
	relPtr := rawPtr + len(sec)
	symPtr := relPtr + len(relocs)*10
	// file header
	w(&f, uint16(0x8664))
	w(&f, uint16(1))
	w(&f, uint32(0))
	w(&f, uint32(symPtr))
	w(&f, uint32(1))
	w(&f, uint16(0))
	w(&f, uint16(0))
	// section header
	f.WriteString(".rsrc\x00\x00\x00")
	w(&f, uint32(0))
	w(&f, uint32(0))
	w(&f, uint32(len(sec)))
	w(&f, uint32(rawPtr))
	w(&f, uint32(relPtr))
	w(&f, uint32(0))
	w(&f, uint16(len(relocs)))
	w(&f, uint16(0))
	w(&f, uint32(0x40000040))
	f.Write(sec)
	for _, r := range relocs {
		w(&f, r)
		w(&f, uint32(0))
		w(&f, uint16(3)) // IMAGE_REL_AMD64_ADDR32NB against symbol 0
	}
	// symbol table: .rsrc section symbol
	f.WriteString(".rsrc\x00\x00\x00")
	w(&f, uint32(0))
	w(&f, int16(1))
	w(&f, uint16(0))
	w(&f, uint8(3))
	w(&f, uint8(0))
	w(&f, uint32(4)) // empty string table
	if err := os.WriteFile(os.Args[1], f.Bytes(), 0o644); err != nil {
		panic(err)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	s := ""
	for i > 0 {
		s = string(rune('0'+i%10)) + s
		i /= 10
	}
	return s
}

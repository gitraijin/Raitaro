package node

// The GPT of this machine, read and written by the update. The layout is the
// one mkosi, systemd-repart and sfdisk write and the kernel and UEFI read:
//
//   header (92 bytes, on LBA 1 and a copy on the last LBA):
//     @0  "EFI PART", @8 revision, @12 header size
//     @16 header CRC32 over the whole header with these four bytes zeroed
//     @24 own LBA, @32 the other header's LBA
//     @40 first usable LBA, @48 last usable LBA, @56 disk GUID
//     @72 entry array LBA, @80 entry count, @84 entry size
//     @88 CRC32 over the whole entry array
//   entry (128 bytes):
//     @0 type GUID, @16 unique GUID, @32 first LBA, @40 last LBA,
//     @48 attributes, @56 name in UTF-16 (68 bytes), @124 unused
//
// Entries carry no name CRC of their own.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"strings"
)

const (
	gptSignature = "EFI PART"
	gptHeaderLen = 92
	gptEntryLen  = 128
	gptSector    = 512

	// The partition types of the system slots.
	partTypeRoot   = "4f68bce3-e8cd-4db1-96e7-fbcaf984b709"
	partTypeVerity = "2c7357ed-ebd2-46d9-aec1-23d437ec2bf5"
)

type gptEntry struct {
	Type, Unique [16]byte
	First, Last  uint64
	Attributes   uint64
	Name         string
	raw          []byte // the entry as it sits on disk, kept for a faithful write
}

type gptTable struct {
	path    string
	header  []byte // the primary header as read
	entries []gptEntry
	first   uint64 // LBA of the entry array
	num     uint32
	es      uint32 // size of one entry
}

func readGPT(path string) (*gptTable, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	t := &gptTable{path: path, header: make([]byte, gptHeaderLen)}
	if _, err := f.ReadAt(t.header, gptSector); err != nil {
		return nil, fmt.Errorf("read GPT header: %w", err)
	}
	if string(t.header[:8]) != gptSignature {
		return nil, errors.New("no GPT on " + path)
	}
	if gptHeaderCRC(t.header) != binary.LittleEndian.Uint32(t.header[16:20]) {
		return nil, errors.New("GPT header checksum on " + path)
	}
	t.first = binary.LittleEndian.Uint64(t.header[72:80])
	t.num = binary.LittleEndian.Uint32(t.header[80:84])
	t.es = binary.LittleEndian.Uint32(t.header[84:88])
	if t.num == 0 || t.es < gptEntryLen {
		return nil, fmt.Errorf("odd GPT geometry on %s", path)
	}
	array := make([]byte, int(t.num)*int(t.es))
	if _, err := f.ReadAt(array, int64(t.first)*gptSector); err != nil {
		return nil, fmt.Errorf("read GPT entries: %w", err)
	}
	if crc32.ChecksumIEEE(array) != binary.LittleEndian.Uint32(t.header[88:92]) {
		return nil, errors.New("GPT entry checksum on " + path)
	}
	for i := uint32(0); i < t.num; i++ {
		e := array[int(i)*int(t.es) : int(i)*int(t.es)+gptEntryLen]
		t.entries = append(t.entries, gptEntry{
			Type:       guid(e[0:16]),
			Unique:     guid(e[16:32]),
			First:      binary.LittleEndian.Uint64(e[32:40]),
			Last:       binary.LittleEndian.Uint64(e[40:48]),
			Attributes: binary.LittleEndian.Uint64(e[48:56]),
			Name:       utf16Name(e[56:]),
			raw:        append([]byte(nil), e...),
		})
	}
	return t, nil
}

// write puts the table back, primary and backup, with fresh checksums.
func (t *gptTable) write() error {
	table := make([]byte, 0, int(t.num)*int(t.es))
	for i := range t.entries {
		table = append(table, t.entries[i].raw...)
	}
	f, err := os.OpenFile(t.path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()

	h := append([]byte(nil), t.header...)
	binary.LittleEndian.PutUint32(h[88:92], crc32.ChecksumIEEE(table))
	binary.LittleEndian.PutUint32(h[16:20], gptHeaderCRC(h))
	if _, err := f.WriteAt(h, gptSector); err != nil {
		return err
	}
	if _, err := f.WriteAt(table, int64(t.first)*gptSector); err != nil {
		return err
	}

	last := diskSize(t.path)/gptSector - 1
	backup := append([]byte(nil), h...)
	binary.LittleEndian.PutUint64(backup[24:32], uint64(last))
	binary.LittleEndian.PutUint64(backup[32:40], 1)
	backupArr := last - (int64(len(table))+gptSector-1)/gptSector
	binary.LittleEndian.PutUint64(backup[72:80], uint64(backupArr))
	binary.LittleEndian.PutUint32(backup[16:20], gptHeaderCRC(backup))
	if _, err := f.WriteAt(backup, int64(last)*gptSector); err != nil {
		return err
	}
	_, err = f.WriteAt(table, int64(backupArr)*gptSector)
	return err
}

// SetUUID gives the entry i a new partition GUID, the way an update points a
// slot at the hash of its new contents.
func (t *gptTable) SetUUID(i int, u [16]byte) error {
	if i < 0 || i >= len(t.entries) {
		return fmt.Errorf("entry %d", i)
	}
	e := &t.entries[i]
	e.Unique = u
	copy(e.raw[16:32], u[:])
	return nil
}

func gptHeaderCRC(h []byte) uint32 {
	z := append([]byte(nil), h...)
	z[16], z[17], z[18], z[19] = 0, 0, 0, 0
	return crc32.ChecksumIEEE(z)
}

func diskSize(path string) int64 {
	name := path[strings.LastIndexByte(path, '/')+1:]
	if b, err := os.ReadFile("/sys/class/block/" + name + "/size"); err == nil {
		var sectors int64
		if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &sectors); err == nil && sectors > 0 {
			return sectors * gptSector
		}
	}
	if fi, err := os.Stat(path); err == nil {
		return fi.Size()
	}
	return 0
}

func guid(b []byte) [16]byte {
	var g [16]byte
	copy(g[:], b)
	return g
}

// GUID formats a partition GUID the way /dev/disk/by-partuuid spells it.
// A GUID stores its first three groups little endian, the last two as written.
func GUID(g [16]byte) string {
	var last uint64 // the last group is six bytes, not eight
	for _, c := range g[10:16] {
		last = last<<8 | uint64(c)
	}
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		binary.LittleEndian.Uint32(g[0:4]),
		binary.LittleEndian.Uint16(g[4:6]),
		binary.LittleEndian.Uint16(g[6:8]),
		binary.BigEndian.Uint16(g[8:10]),
		last)
}

// ParseGUID reads a partition GUID in its by-partuuid spelling.
func ParseGUID(s string) ([16]byte, error) {
	var g [16]byte
	h := strings.ReplaceAll(s, "-", "")
	if len(h) != 32 {
		return g, fmt.Errorf("not a GUID: %q", s)
	}
	b := make([]byte, 16)
	for i := range b {
		hi, err1 := hexVal(h[2*i])
		lo, err2 := hexVal(h[2*i+1])
		if err1 != nil || err2 != nil {
			return g, fmt.Errorf("not a GUID: %q", s)
		}
		b[i] = hi<<4 | lo
	}
	g[0], g[1], g[2], g[3] = b[3], b[2], b[1], b[0]
	g[4], g[5] = b[5], b[4]
	g[6], g[7] = b[7], b[6]
	copy(g[8:16], b[8:16]) // the last two groups as written
	return g, nil
}

func hexVal(c byte) (byte, error) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', nil
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, nil
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, nil
	}
	return 0, fmt.Errorf("bad hex %q", c)
}

func utf16Name(b []byte) string {
	out := make([]rune, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		r := rune(binary.LittleEndian.Uint16(b[i : i+2]))
		if r == 0 {
			break
		}
		out = append(out, r)
	}
	return strings.TrimRight(string(out), "\x00")
}

package node

import (
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
)

func crc32IEEE(b []byte) uint32 { return crc32.ChecksumIEEE(b) }

// syntheticGPT builds a small disk image with a valid GPT: a protective MBR,
// the header on LBA 1, two entries on LBA 2 and a backup on the last LBA.
func syntheticGPT(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "disk.img")
	const sectors = 100000
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := f.Truncate(sectors * gptSector); err != nil {
		t.Fatal(err)
	}
	write := func(off int64, b []byte) {
		if _, err := f.WriteAt(b, off); err != nil {
			t.Fatal(err)
		}
	}
	// protective MBR
	mbr := make([]byte, gptSector)
	mbr[510] = 0x55
	mbr[511] = 0xaa
	mbr[450] = 0xee // the GPT flag in the first partition entry
	write(0, mbr)

	rootType, _ := ParseGUID(partTypeRoot)
	verType, _ := ParseGUID(partTypeVerity)
	u1, _ := ParseGUID("11111111-2222-3333-4444-555555555555")
	u2, _ := ParseGUID("66666666-7777-8888-9999-aaaaaaaaaaaa")

	entry := func(typ, uniq [16]byte, first, last uint64, name string) []byte {
		e := make([]byte, gptEntryLen)
		copy(e[0:16], typ[:])
		copy(e[16:32], uniq[:])
		binary.LittleEndian.PutUint64(e[32:40], first)
		binary.LittleEndian.PutUint64(e[40:48], last)
		for i, r := range name {
			binary.LittleEndian.PutUint16(e[56+2*i:], uint16(r))
		}
		return e
	}
	table := append(entry(rootType, u1, 2048, 50000, "slot-a"),
		entry(verType, u2, 50001, 60000, "slot-a-verity")...)
	for i := 2; i < 128; i++ {
		table = append(table, make([]byte, gptEntryLen)...)
	}

	header := make([]byte, gptHeaderLen)
	copy(header[0:8], gptSignature)
	binary.LittleEndian.PutUint32(header[8:12], 0x00010000) // revision
	binary.LittleEndian.PutUint32(header[12:16], gptHeaderLen)
	binary.LittleEndian.PutUint64(header[24:32], 1)          // own LBA
	binary.LittleEndian.PutUint64(header[32:40], sectors-1)  // backup LBA
	binary.LittleEndian.PutUint64(header[40:48], 2048)       // first usable
	binary.LittleEndian.PutUint64(header[48:56], sectors-34) // last usable
	binary.LittleEndian.PutUint64(header[72:80], 2)          // entry array
	binary.LittleEndian.PutUint32(header[80:84], 128)
	binary.LittleEndian.PutUint32(header[84:88], gptEntryLen)
	binary.LittleEndian.PutUint32(header[88:92], crcTable(table))
	binary.LittleEndian.PutUint32(header[16:20], gptHeaderCRC(header))
	write(gptSector, header)
	write(2*gptSector, table)

	// backup on the last LBA
	backup := append([]byte(nil), header...)
	binary.LittleEndian.PutUint64(backup[24:32], sectors-1)
	binary.LittleEndian.PutUint64(backup[32:40], 1)
	binary.LittleEndian.PutUint64(backup[72:80], sectors-1-32)
	binary.LittleEndian.PutUint32(backup[16:20], gptHeaderCRC(backup))
	write(int64(sectors-1)*gptSector, backup)
	write(int64(sectors-1-32)*gptSector, table)
	return path
}

func crcTable(table []byte) uint32 {
	return crc32IEEE(table)
}

func TestReadGPT(t *testing.T) {
	path := syntheticGPT(t)
	gt, err := readGPT(path)
	if err != nil {
		t.Fatal(err)
	}
	live := 0
	for _, e := range gt.entries {
		if e.Type != [16]byte{} {
			live++
		}
	}
	if live != 2 {
		t.Fatalf("live entries = %d, want 2", live)
	}
	if gt.entries[0].Name != "slot-a" || gt.entries[1].Name != "slot-a-verity" {
		t.Errorf("names = %q, %q", gt.entries[0].Name, gt.entries[1].Name)
	}
	if GUID(gt.entries[0].Unique) != "11111111-2222-3333-4444-555555555555" {
		t.Errorf("uuid = %s", GUID(gt.entries[0].Unique))
	}
	if gt.entries[0].First != 2048 || gt.entries[1].Last != 60000 {
		t.Errorf("lba wrong: %d %d", gt.entries[0].First, gt.entries[1].Last)
	}
}

func TestWriteGPT(t *testing.T) {
	path := syntheticGPT(t)
	gt, err := readGPT(path)
	if err != nil {
		t.Fatal(err)
	}
	newUUID, _ := ParseGUID("b44308b1-faa5-5906-3364-e657675f636d")
	if err := gt.SetUUID(0, newUUID); err != nil {
		t.Fatal(err)
	}
	if err := gt.write(); err != nil {
		t.Fatal(err)
	}
	gt2, err := readGPT(path) // the read verifies both checksums
	if err != nil {
		t.Fatal(err)
	}
	if GUID(gt2.entries[0].Unique) != "b44308b1-faa5-5906-3364-e657675f636d" {
		t.Errorf("uuid after write = %s", GUID(gt2.entries[0].Unique))
	}
	if gt2.entries[1].Name != "slot-a-verity" || gt2.entries[1].First != 50001 {
		t.Errorf("neighbour entry damaged: %q %d", gt2.entries[1].Name, gt2.entries[1].First)
	}
	// the backup must carry the same table
	last := diskSize(path)/gptSector - 1
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	bh := make([]byte, gptHeaderLen)
	f.ReadAt(bh, int64(last)*gptSector)
	if gptHeaderCRC(bh) != binary.LittleEndian.Uint32(bh[16:20]) {
		t.Error("backup header checksum wrong")
	}
	arr := make([]byte, 128*gptEntryLen)
	f.ReadAt(arr, int64(last-32)*gptSector)
	if crc32IEEE(arr) != binary.LittleEndian.Uint32(bh[88:92]) {
		t.Error("backup entry checksum wrong")
	}
	if binary.LittleEndian.Uint64(bh[72:80]) != uint64(last-32) {
		t.Error("backup entry array LBA wrong")
	}
}

func TestGPTChecksumsCatchDamage(t *testing.T) {
	path := syntheticGPT(t)
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	// damage one byte of an entry: the entry checksum must catch it
	f.WriteAt([]byte{0xff}, int64(2*gptSector)+20)
	f.Close()
	if _, err := readGPT(path); err == nil {
		t.Error("entry damage went unnoticed")
	}
	// damage the header: its checksum must catch it
	f, _ = os.OpenFile(path, os.O_WRONLY, 0)
	f.WriteAt([]byte{0xff}, gptSector+56) // inside the disk GUID
	f.Close()
	if _, err := readGPT(path); err == nil {
		t.Error("header damage went unnoticed")
	}
}

func TestGUIDRoundTrip(t *testing.T) {
	for _, s := range []string{
		"89aa96ef-5a72-0fbb-bcd3-6525bd0fe27e",
		"b44308b1-faa5-5906-3364-e657675f636d",
		"00000000-0000-0000-0000-000000000000",
		"ffffffff-ffff-ffff-ffff-ffffffffffff",
	} {
		g, err := ParseGUID(s)
		if err != nil {
			t.Fatal(err)
		}
		if got := GUID(g); got != s {
			t.Errorf("round trip %s -> %s", s, got)
		}
	}
	// the exact bytes a GPT holds: the first three groups little endian,
	// the last two as written -- as the kernel and UEFI read them
	g, err := ParseGUID("82ca7990-f58a-4de9-8430-722f58e8444c")
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{0x90, 0x79, 0xca, 0x82, 0x8a, 0xf5, 0xe9, 0x4d, 0x84, 0x30, 0x72, 0x2f, 0x58, 0xe8, 0x44, 0x4c}
	if g != guid(want) {
		t.Errorf("GUID bytes = %x, want %x", g, want)
	}
}

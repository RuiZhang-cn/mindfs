package clipboard

import (
	"bytes"
	"encoding/binary"
	"testing"
	"unicode/utf16"
)

func buildFileDescriptorWBlob(entries []struct {
	flags   uint32
	attrs   uint32
	writeMs int64
	size    uint64
	name    string
}) []byte {
	buf := make([]byte, 4+len(entries)*fileDescriptorWSize)
	binary.LittleEndian.PutUint32(buf[0:4], uint32(len(entries)))
	for i, e := range entries {
		base := 4 + i*fileDescriptorWSize
		binary.LittleEndian.PutUint32(buf[base:base+4], e.flags)
		binary.LittleEndian.PutUint32(buf[base+36:base+40], e.attrs)
		if (e.flags & fdWriteTime) != 0 {
			ticks := uint64(e.writeMs)*10000 + windowsToUnixEpochTicks
			binary.LittleEndian.PutUint32(buf[base+56:base+60], uint32(ticks))
			binary.LittleEndian.PutUint32(buf[base+60:base+64], uint32(ticks>>32))
		}
		if (e.flags & fdFileSize) != 0 {
			binary.LittleEndian.PutUint32(buf[base+64:base+68], uint32(e.size>>32))
			binary.LittleEndian.PutUint32(buf[base+68:base+72], uint32(e.size))
		}
		units := utf16.Encode([]rune(e.name))
		if len(units) > 259 {
			units = units[:259]
		}
		for j, u := range units {
			binary.LittleEndian.PutUint16(buf[base+72+j*2:base+74+j*2], u)
		}
	}
	return buf
}

func buildFileDescriptorABlob(entries []struct {
	flags   uint32
	attrs   uint32
	writeMs int64
	size    uint64
	name    string
}) []byte {
	buf := make([]byte, 4+len(entries)*fileDescriptorASize)
	binary.LittleEndian.PutUint32(buf[0:4], uint32(len(entries)))
	for i, e := range entries {
		base := 4 + i*fileDescriptorASize
		binary.LittleEndian.PutUint32(buf[base:base+4], e.flags)
		binary.LittleEndian.PutUint32(buf[base+36:base+40], e.attrs)
		if (e.flags & fdWriteTime) != 0 {
			ticks := uint64(e.writeMs)*10000 + windowsToUnixEpochTicks
			binary.LittleEndian.PutUint32(buf[base+56:base+60], uint32(ticks))
			binary.LittleEndian.PutUint32(buf[base+60:base+64], uint32(ticks>>32))
		}
		if (e.flags & fdFileSize) != 0 {
			binary.LittleEndian.PutUint32(buf[base+64:base+68], uint32(e.size>>32))
			binary.LittleEndian.PutUint32(buf[base+68:base+72], uint32(e.size))
		}
		nameBytes := []byte(e.name)
		if len(nameBytes) > 259 {
			nameBytes = nameBytes[:259]
		}
		copy(buf[base+72:base+72+len(nameBytes)], nameBytes)
	}
	return buf
}

func TestParseFileGroupDescriptorWPreservesIndicesAndFiltersDirectories(t *testing.T) {
	raw := buildFileDescriptorWBlob([]struct {
		flags   uint32
		attrs   uint32
		writeMs int64
		size    uint64
		name    string
	}{
		{flags: fdAttributes, attrs: fileAttributeDirectory, name: "dir"},
		{flags: fdFileSize, size: 12, name: `dir\nested.txt`},
		{flags: fdWriteTime | fdFileSize, writeMs: 1700000000123, size: 512, name: "报价单.pdf"},
		{flags: 0, name: ".."},
		{flags: fdFileSize, size: 0, name: "empty.dat"},
	})

	entries, err := parseFileGroupDescriptorW(raw)
	if err != nil {
		t.Fatalf("parseFileGroupDescriptorW() error = %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("len(entries) = %d, want 2: %+v", len(entries), entries)
	}
	if entries[0].index != 2 || entries[0].name != "报价单.pdf" || entries[0].modTimeMs != 1700000000123 || !entries[0].hasSize || entries[0].size != 512 {
		t.Fatalf("entries[0] = %+v", entries[0])
	}
	if entries[1].index != 4 || entries[1].name != "empty.dat" || !entries[1].hasSize || entries[1].size != 0 {
		t.Fatalf("entries[1] = %+v", entries[1])
	}
}

func TestParseFileGroupDescriptorAAndEmpty(t *testing.T) {
	empty := make([]byte, 4)
	entries, err := parseFileGroupDescriptorW(empty)
	if err != nil || len(entries) != 0 {
		t.Fatalf("empty descriptor = (%v, %v), want nil/empty", entries, err)
	}

	raw := buildFileDescriptorABlob([]struct {
		flags   uint32
		attrs   uint32
		writeMs int64
		size    uint64
		name    string
	}{
		{flags: fdAttributes, attrs: fileAttributeDirectory, name: "folder"},
		{flags: fdFileSize | fdWriteTime, writeMs: 1732521600000, size: 9, name: "note.txt"},
	})
	entries, err = parseFileGroupDescriptorA(raw)
	if err != nil {
		t.Fatalf("parseFileGroupDescriptorA() error = %v", err)
	}
	if len(entries) != 1 || entries[0].index != 1 || entries[0].name != "note.txt" || entries[0].modTimeMs != 1732521600000 || entries[0].size != 9 {
		t.Fatalf("entries = %+v", entries)
	}

	if _, err := parseFileGroupDescriptorW([]byte{1, 0, 0, 0, 0, 0}); err == nil {
		t.Fatal("expected error for truncated descriptor")
	}
}

func TestWriteEncodedFiles(t *testing.T) {
	var buf bytes.Buffer
	files := []File{
		{Name: "测试图片.dat", ModTime: 1700000000123, Data: []byte{0x89, 0x50, 0x4e, 0x47}},
		{Name: "empty.txt", ModTime: 0, Data: nil},
	}
	if err := WriteEncodedFiles(&buf, files); err != nil {
		t.Fatalf("WriteEncodedFiles() error = %v", err)
	}

	raw := buf.Bytes()
	if string(raw[0:4]) != "MFCF" {
		t.Fatalf("magic = %q, want MFCF", raw[0:4])
	}
	if raw[4] != 1 {
		t.Fatalf("version = %d, want 1", raw[4])
	}
	if count := binary.BigEndian.Uint32(raw[5:9]); count != 2 {
		t.Fatalf("count = %d, want 2", count)
	}

	off := 9
	for i, want := range files {
		nameLen := int(binary.BigEndian.Uint32(raw[off : off+4]))
		off += 4
		gotName := string(raw[off : off+nameLen])
		off += nameLen
		gotMod := int64(binary.BigEndian.Uint64(raw[off : off+8]))
		off += 8
		dataLen := int(binary.BigEndian.Uint64(raw[off : off+8]))
		off += 8
		gotData := raw[off : off+dataLen]
		off += dataLen

		if gotName != want.Name || gotMod != want.ModTime || !bytes.Equal(gotData, want.Data) {
			t.Fatalf("file[%d] mismatch: got (%q, %d, %x), want (%q, %d, %x)", i, gotName, gotMod, gotData, want.Name, want.ModTime, want.Data)
		}
	}
	if off != len(raw) {
		t.Fatalf("trailing bytes: off=%d len=%d", off, len(raw))
	}
}

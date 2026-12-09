package clipboard

import (
	"encoding/binary"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf16"
)

const (
	MaxFileCount  = 20
	MaxTotalBytes = 256 << 20
	ContentType   = "application/x-mindfs-clipboard-files"

	fileDescriptorWSize = 592
	fileDescriptorASize = 332

	fdAttributes           = 0x00000004
	fdWriteTime            = 0x00000020
	fdFileSize             = 0x00000040
	fileAttributeDirectory = 0x00000010

	windowsToUnixEpochTicks = uint64(116444736000000000)
)

var (
	ErrTooManyFiles = errors.New("too many clipboard files")
	ErrFileTooLarge = errors.New("clipboard file exceeds 256MB limit")
)

type File struct {
	Name    string
	ModTime int64
	Data    []byte
}

type descriptorEntry struct {
	index     int32
	name      string
	modTimeMs int64
	hasSize   bool
	size      uint64
}

func parseFileGroupDescriptorW(raw []byte) ([]descriptorEntry, error) {
	return parseFileGroupDescriptor(raw, fileDescriptorWSize, decodeUTF16Name)
}

func parseFileGroupDescriptorA(raw []byte) ([]descriptorEntry, error) {
	return parseFileGroupDescriptor(raw, fileDescriptorASize, decodeANSIName)
}

func parseFileGroupDescriptor(raw []byte, entrySize int, decodeName func([]byte) string) ([]descriptorEntry, error) {
	if len(raw) < 4 {
		return nil, errors.New("invalid file group descriptor header")
	}
	count := binary.LittleEndian.Uint32(raw[:4])
	if count == 0 {
		return nil, nil
	}
	maxItems := uint64(len(raw)-4) / uint64(entrySize)
	if uint64(count) > maxItems {
		return nil, errors.New("truncated file group descriptor")
	}

	entries := make([]descriptorEntry, 0, count)
	for i := uint32(0); i < count; i++ {
		base := 4 + int(i)*entrySize
		item := raw[base : base+entrySize]
		flags := binary.LittleEndian.Uint32(item[0:4])
		attrs := binary.LittleEndian.Uint32(item[36:40])
		if (flags&fdAttributes) != 0 && (attrs&fileAttributeDirectory) != 0 {
			continue
		}
		name := decodeName(item[72:])
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "\\/") {
			continue
		}
		var modTimeMs int64
		if (flags & fdWriteTime) != 0 {
			low := binary.LittleEndian.Uint32(item[56:60])
			high := binary.LittleEndian.Uint32(item[60:64])
			modTimeMs = fileTimeToUnixMs(low, high)
		}
		hasSize := (flags & fdFileSize) != 0
		var size uint64
		if hasSize {
			high := binary.LittleEndian.Uint32(item[64:68])
			low := binary.LittleEndian.Uint32(item[68:72])
			size = (uint64(high) << 32) | uint64(low)
		}
		entries = append(entries, descriptorEntry{
			index:     int32(i),
			name:      name,
			modTimeMs: modTimeMs,
			hasSize:   hasSize,
			size:      size,
		})
	}
	return entries, nil
}

func decodeUTF16Name(raw []byte) string {
	n := len(raw) / 2
	if n > 260 {
		n = 260
	}
	units := make([]uint16, 0, n)
	for i := 0; i < n; i++ {
		u := binary.LittleEndian.Uint16(raw[i*2 : i*2+2])
		if u == 0 {
			break
		}
		units = append(units, u)
	}
	return string(utf16.Decode(units))
}

func decodeANSIName(raw []byte) string {
	n := len(raw)
	if n > 260 {
		n = 260
	}
	for i := 0; i < n; i++ {
		if raw[i] == 0 {
			return string(raw[:i])
		}
	}
	return string(raw[:n])
}

func fileTimeToUnixMs(low, high uint32) int64 {
	ticks := (uint64(high) << 32) | uint64(low)
	if ticks <= windowsToUnixEpochTicks {
		return 0
	}
	return int64((ticks - windowsToUnixEpochTicks) / 10000)
}

func WriteEncodedFiles(w io.Writer, files []File) error {
	var header [9]byte
	copy(header[0:4], "MFCF")
	header[4] = 1
	binary.BigEndian.PutUint32(header[5:9], uint32(len(files)))
	if _, err := w.Write(header[:]); err != nil {
		return err
	}

	var meta [20]byte
	for _, f := range files {
		name := f.Name
		if name != "" {
			name = filepath.Base(name)
		}
		nameBytes := []byte(name)
		binary.BigEndian.PutUint32(meta[0:4], uint32(len(nameBytes)))
		if _, err := w.Write(meta[0:4]); err != nil {
			return err
		}
		if len(nameBytes) > 0 {
			if _, err := w.Write(nameBytes); err != nil {
				return err
			}
		}
		binary.BigEndian.PutUint64(meta[0:8], uint64(f.ModTime))
		binary.BigEndian.PutUint64(meta[8:16], uint64(len(f.Data)))
		if _, err := w.Write(meta[0:16]); err != nil {
			return err
		}
		if len(f.Data) > 0 {
			if _, err := w.Write(f.Data); err != nil {
				return err
			}
		}
	}
	return nil
}

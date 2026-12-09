//go:build windows

package clipboard

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"unsafe"
)

const (
	gmemMoveable       = 0x0002
	eNotImpl     uint32 = 0x80004001
	eNoInterface uint32 = 0x80004002
	dvEFormatEtc uint32 = 0x80040064
)

var (
	procGlobalAlloc           = modKernel32.NewProc("GlobalAlloc")
	procGlobalFree            = modKernel32.NewProc("GlobalFree")
	procCreateStreamOnHGlobal = modOle32.NewProc("CreateStreamOnHGlobal")
)

type mockContentSpec struct {
	tymed uint32
	data  []byte
}

type mockDataObjectState struct {
	cfDescW    uint16
	cfDescA    uint16
	cfContents uint16
	descW      []byte
	descA      []byte
	contents   map[int32]mockContentSpec
}

type comMockDataObject struct {
	vtbl uintptr
}

var (
	mockDataMu    sync.Mutex
	mockDataByPtr = map[uintptr]*mockDataObjectState{}
)

var getMockDataObjectVtbl = sync.OnceValues(func() (*iDataObjectVtbl, error) {
	notImpl := syscall.NewCallback(func(uintptr, uintptr, uintptr) uintptr {
		return uintptr(eNotImpl)
	})
	queryInterface := syscall.NewCallback(func(_ uintptr, _ uintptr, ppv uintptr) uintptr {
		if ppv != 0 {
			*(*uintptr)(rawPtr(ppv)) = 0
		}
		return uintptr(eNoInterface)
	})
	addRef := syscall.NewCallback(func(uintptr) uintptr { return 1 })
	release := syscall.NewCallback(func(uintptr) uintptr { return 0 })
	getData := syscall.NewCallback(mockDataObjectGetData)
	queryGetData := syscall.NewCallback(mockDataObjectQueryGetData)

	vtbl := &iDataObjectVtbl{
		iUnknownVtbl: iUnknownVtbl{
			QueryInterface: queryInterface,
			AddRef:         addRef,
			Release:        release,
		},
		GetData:               getData,
		GetDataHere:           notImpl,
		QueryGetData:          queryGetData,
		GetCanonicalFormatEtc: notImpl,
		SetData:               notImpl,
		EnumFormatEtc:         notImpl,
		DAdvise:               notImpl,
		DUnadvise:             notImpl,
		EnumDAdvise:           notImpl,
	}
	return vtbl, nil
})

func lookupMockState(this uintptr) *mockDataObjectState {
	mockDataMu.Lock()
	defer mockDataMu.Unlock()
	return mockDataByPtr[this]
}

func mockDataObjectQueryGetData(this uintptr, pfe uintptr) uintptr {
	state := lookupMockState(this)
	if state == nil || pfe == 0 {
		return uintptr(dvEFormatEtc)
	}
	fe := (*formatEtc)(rawPtr(pfe))
	if fe.dwAspect != dvaspectContent {
		return uintptr(dvEFormatEtc)
	}
	switch fe.cfFormat {
	case state.cfDescW:
		if state.descW != nil && (fe.tymed&tymedHGlobal) != 0 {
			return uintptr(sOK)
		}
	case state.cfDescA:
		if state.descA != nil && (fe.tymed&tymedHGlobal) != 0 {
			return uintptr(sOK)
		}
	case state.cfContents:
		spec, ok := state.contents[fe.lindex]
		if ok && (fe.tymed&spec.tymed) != 0 {
			return uintptr(sOK)
		}
	}
	return uintptr(dvEFormatEtc)
}

func mockDataObjectGetData(this uintptr, pfe uintptr, pstg uintptr) uintptr {
	state := lookupMockState(this)
	if state == nil || pfe == 0 || pstg == 0 {
		return uintptr(dvEFormatEtc)
	}
	fe := (*formatEtc)(rawPtr(pfe))
	stg := (*stgMedium)(rawPtr(pstg))
	*stg = stgMedium{}
	if fe.dwAspect != dvaspectContent {
		return uintptr(dvEFormatEtc)
	}

	switch fe.cfFormat {
	case state.cfDescW:
		if state.descW == nil || (fe.tymed&tymedHGlobal) == 0 {
			return uintptr(dvEFormatEtc)
		}
		hMem, err := allocHGlobal(state.descW)
		if err != nil {
			return uintptr(eNotImpl)
		}
		stg.tymed = tymedHGlobal
		stg.unionMember = hMem
		return uintptr(sOK)
	case state.cfDescA:
		if state.descA == nil || (fe.tymed&tymedHGlobal) == 0 {
			return uintptr(dvEFormatEtc)
		}
		hMem, err := allocHGlobal(state.descA)
		if err != nil {
			return uintptr(eNotImpl)
		}
		stg.tymed = tymedHGlobal
		stg.unionMember = hMem
		return uintptr(sOK)
	case state.cfContents:
		spec, ok := state.contents[fe.lindex]
		if !ok || (fe.tymed&spec.tymed) == 0 {
			return uintptr(dvEFormatEtc)
		}
		if spec.tymed == tymedIStream {
			streamPtr, err := createStreamFromBytes(spec.data)
			if err != nil {
				return uintptr(eNotImpl)
			}
			stg.tymed = tymedIStream
			stg.unionMember = streamPtr
			return uintptr(sOK)
		}
		if spec.tymed == tymedHGlobal {
			hMem, err := allocHGlobal(spec.data)
			if err != nil {
				return uintptr(eNotImpl)
			}
			stg.tymed = tymedHGlobal
			stg.unionMember = hMem
			return uintptr(sOK)
		}
	}
	return uintptr(dvEFormatEtc)
}

func allocHGlobal(data []byte) (uintptr, error) {
	size := len(data)
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(size))
	if hMem == 0 {
		return 0, errors.New("GlobalAlloc failed")
	}
	if size > 0 {
		ptr, _, _ := procGlobalLock.Call(hMem)
		if ptr == 0 {
			_, _, _ = procGlobalFree.Call(hMem)
			return 0, errors.New("GlobalLock failed")
		}
		dst := unsafe.Slice((*byte)(rawPtr(ptr)), size)
		copy(dst, data)
		_, _, _ = procGlobalUnlock.Call(hMem)
	}
	return hMem, nil
}

func createStreamFromBytes(data []byte) (uintptr, error) {
	hMem, err := allocHGlobal(data)
	if err != nil {
		return 0, err
	}
	var streamPtr uintptr
	r0, _, _ := procCreateStreamOnHGlobal.Call(hMem, 1, uintptr(unsafe.Pointer(&streamPtr)))
	if int32(r0) < 0 {
		_, _, _ = procGlobalFree.Call(hMem)
		return 0, errors.New("CreateStreamOnHGlobal failed")
	}
	return streamPtr, nil
}

func newMockDataObject(t *testing.T, state *mockDataObjectState) *iDataObject {
	t.Helper()
	vtbl, err := getMockDataObjectVtbl()
	if err != nil {
		t.Fatal(err)
	}
	var pinner runtime.Pinner
	pinner.Pin(vtbl)
	obj := &comMockDataObject{vtbl: uintptr(unsafe.Pointer(vtbl))}
	pinner.Pin(obj)
	ptr := uintptr(unsafe.Pointer(obj))

	mockDataMu.Lock()
	mockDataByPtr[ptr] = state
	mockDataMu.Unlock()

	t.Cleanup(func() {
		mockDataMu.Lock()
		delete(mockDataByPtr, ptr)
		mockDataMu.Unlock()
		pinner.Unpin()
	})
	return (*iDataObject)(unsafe.Pointer(obj))
}

func TestReadDataObjectVirtualFilesIStreamAndHGlobal(t *testing.T) {
	r0, _, _ := procOleInitialize.Call(0)
	if int32(r0) < 0 {
		t.Fatalf("OleInitialize failed: 0x%08x", uint32(r0))
	}
	defer procOleUninitialize.Call()

	pngHead := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3}
	pdfBytes := []byte("%PDF-1.7\nhello world\n")

	descW := buildFileDescriptorWBlob([]struct {
		flags   uint32
		attrs   uint32
		writeMs int64
		size    uint64
		name    string
	}{
		{flags: fdAttributes, attrs: fileAttributeDirectory, name: "SkippedFolder"},
		{flags: fdFileSize | fdWriteTime, writeMs: 1700000000123, size: uint64(len(pngHead)), name: "wechat_rdp.dat"},
		{flags: fdFileSize, size: uint64(len(pdfBytes)), name: "报价单.pdf"},
		{flags: fdFileSize, size: 0, name: "zero.bin"},
	})

	dataObj := newMockDataObject(t, &mockDataObjectState{
		cfDescW:    0xC101,
		cfDescA:    0xC102,
		cfContents: 0xC103,
		descW:      descW,
		contents: map[int32]mockContentSpec{
			1: {tymed: tymedIStream, data: pngHead},
			2: {tymed: tymedHGlobal, data: pdfBytes},
			// Intentionally omit index 3 (zero-byte file) to verify 0-byte fallback.
		},
	})

	files, err := readDataObjectVirtualFiles(context.Background(), dataObj, 0xC101, 0xC102, 0xC103)
	if err != nil {
		t.Fatalf("readDataObjectVirtualFiles() error = %v", err)
	}
	if len(files) != 3 {
		t.Fatalf("len(files) = %d, want 3", len(files))
	}
	if files[0].Name != "wechat_rdp.dat" || files[0].ModTime != 1700000000123 || !bytes.Equal(files[0].Data, pngHead) {
		t.Fatalf("files[0] = %+v", files[0])
	}
	if files[1].Name != "报价单.pdf" || !bytes.Equal(files[1].Data, pdfBytes) {
		t.Fatalf("files[1] = %+v", files[1])
	}
	if files[2].Name != "zero.bin" || len(files[2].Data) != 0 {
		t.Fatalf("files[2] = %+v", files[2])
	}
}

func TestReadDataObjectVirtualFilesRejectsOversizedBeforeReadingContents(t *testing.T) {
	descW := buildFileDescriptorWBlob([]struct {
		flags   uint32
		attrs   uint32
		writeMs int64
		size    uint64
		name    string
	}{
		{flags: fdFileSize, size: MaxTotalBytes + 1, name: "huge.iso"},
	})

	dataObj := newMockDataObject(t, &mockDataObjectState{
		cfDescW:    0xC201,
		cfContents: 0xC202,
		descW:      descW,
		// No FileContents provided: oversized entry must fail before calling GetData on FileContents.
		contents: map[int32]mockContentSpec{},
	})

	_, err := readDataObjectVirtualFiles(context.Background(), dataObj, 0xC201, 0, 0xC202)
	if !errors.Is(err, ErrFileTooLarge) {
		t.Fatalf("err = %v, want ErrFileTooLarge", err)
	}
}

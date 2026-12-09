//go:build windows

package clipboard

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

const (
	dvaspectContent = 1
	tymedHGlobal    = 1
	tymedIStream    = 4

	sOK              uint32 = 0
	sFalse           uint32 = 1
	clipbrdECantOpen uint32 = 0x800401D0
)

var (
	modOle32    = syscall.NewLazyDLL("ole32.dll")
	modUser32   = syscall.NewLazyDLL("user32.dll")
	modKernel32 = syscall.NewLazyDLL("kernel32.dll")

	procOleInitialize          = modOle32.NewProc("OleInitialize")
	procOleUninitialize        = modOle32.NewProc("OleUninitialize")
	procOleGetClipboard        = modOle32.NewProc("OleGetClipboard")
	procReleaseStgMedium       = modOle32.NewProc("ReleaseStgMedium")
	procRegisterClipboardFmtW  = modUser32.NewProc("RegisterClipboardFormatW")
	procGlobalLock             = modKernel32.NewProc("GlobalLock")
	procGlobalUnlock           = modKernel32.NewProc("GlobalUnlock")
	procGlobalSize             = modKernel32.NewProc("GlobalSize")
)

type formatEtc struct {
	cfFormat uint16
	ptd      uintptr
	dwAspect uint32
	lindex   int32
	tymed    uint32
}

type stgMedium struct {
	tymed          uint32
	unionMember    uintptr
	pUnkForRelease uintptr
}

type iUnknownVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
}

type iDataObjectVtbl struct {
	iUnknownVtbl
	GetData               uintptr
	GetDataHere           uintptr
	QueryGetData          uintptr
	GetCanonicalFormatEtc uintptr
	SetData               uintptr
	EnumFormatEtc         uintptr
	DAdvise               uintptr
	DUnadvise             uintptr
	EnumDAdvise           uintptr
}

type iDataObject struct {
	vtbl *iDataObjectVtbl
}

type iStreamVtbl struct {
	iUnknownVtbl
	Read  uintptr
	Write uintptr
}

type iStream struct {
	vtbl *iStreamVtbl
}

func (d *iDataObject) release() {
	if d == nil || d.vtbl == nil {
		return
	}
	_, _, _ = syscall.SyscallN(d.vtbl.Release, uintptr(unsafe.Pointer(d)))
}

func (d *iDataObject) getData(fe *formatEtc, stg *stgMedium) uint32 {
	r0, _, _ := syscall.SyscallN(
		d.vtbl.GetData,
		uintptr(unsafe.Pointer(d)),
		uintptr(unsafe.Pointer(fe)),
		uintptr(unsafe.Pointer(stg)),
	)
	return uint32(r0)
}

func (d *iDataObject) queryGetData(fe *formatEtc) uint32 {
	r0, _, _ := syscall.SyscallN(
		d.vtbl.QueryGetData,
		uintptr(unsafe.Pointer(d)),
		uintptr(unsafe.Pointer(fe)),
	)
	return uint32(r0)
}

func (s *iStream) read(buf []byte) (uint32, uint32) {
	if len(buf) == 0 {
		return sOK, 0
	}
	var readBytes uint32
	r0, _, _ := syscall.SyscallN(
		s.vtbl.Read,
		uintptr(unsafe.Pointer(s)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(len(buf)),
		uintptr(unsafe.Pointer(&readBytes)),
	)
	return uint32(r0), readBytes
}

func releaseStgMedium(stg *stgMedium) {
	if stg == nil {
		return
	}
	_, _, _ = procReleaseStgMedium.Call(uintptr(unsafe.Pointer(stg)))
}

func registerClipboardFormat(name string) uint16 {
	ptr, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return 0
	}
	r0, _, _ := procRegisterClipboardFmtW.Call(uintptr(unsafe.Pointer(ptr)))
	return uint16(r0)
}

func ReadVirtualFiles(ctx context.Context) ([]File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type readResult struct {
		files []File
		err   error
	}
	ch := make(chan readResult, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		files, err := readClipboardOnSTAThread(ctx)
		ch <- readResult{files: files, err: err}
	}()
	select {
	case res := <-ch:
		return res.files, res.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func readClipboardOnSTAThread(ctx context.Context) ([]File, error) {
	r0, _, _ := procOleInitialize.Call(0)
	hrInit := uint32(r0)
	if int32(hrInit) < 0 {
		return nil, fmt.Errorf("OleInitialize failed: 0x%08x", hrInit)
	}
	defer procOleUninitialize.Call()

	var dataObj *iDataObject
	var hr uint32
	for attempt := 0; attempt < 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r0, _, _ := procOleGetClipboard.Call(uintptr(unsafe.Pointer(&dataObj)))
		hr = uint32(r0)
		if int32(hr) >= 0 || hr != clipbrdECantOpen {
			break
		}
		if attempt < 2 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(15 * time.Millisecond):
			}
		}
	}
	if int32(hr) < 0 {
		return nil, fmt.Errorf("OleGetClipboard failed: 0x%08x", hr)
	}
	if dataObj == nil {
		return nil, nil
	}
	defer dataObj.release()

	cfDescW := registerClipboardFormat("FileGroupDescriptorW")
	cfDescA := registerClipboardFormat("FileGroupDescriptor")
	cfContents := registerClipboardFormat("FileContents")
	if cfContents == 0 || (cfDescW == 0 && cfDescA == 0) {
		return nil, errors.New("RegisterClipboardFormatW failed")
	}
	return readDataObjectVirtualFiles(ctx, dataObj, cfDescW, cfDescA, cfContents)
}

func readDataObjectVirtualFiles(
	ctx context.Context,
	dataObj *iDataObject,
	cfDescW, cfDescA, cfContents uint16,
) ([]File, error) {
	rawDesc, isWide, ok, err := readDescriptorPayload(dataObj, cfDescW, cfDescA)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}

	var entries []descriptorEntry
	if isWide {
		entries, err = parseFileGroupDescriptorW(rawDesc)
	} else {
		entries, err = parseFileGroupDescriptorA(rawDesc)
	}
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, nil
	}
	if len(entries) > MaxFileCount {
		return nil, ErrTooManyFiles
	}

	var totalBytes uint64
	files := make([]File, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		remaining := uint64(MaxTotalBytes) - totalBytes
		if entry.hasSize && entry.size > remaining {
			return nil, ErrFileTooLarge
		}
		data, err := readEntryContents(ctx, dataObj, cfContents, entry, remaining)
		if err != nil {
			return nil, err
		}
		totalBytes += uint64(len(data))
		files = append(files, File{
			Name:    entry.name,
			ModTime: entry.modTimeMs,
			Data:    data,
		})
	}
	return files, nil
}

func readDescriptorPayload(dataObj *iDataObject, cfDescW, cfDescA uint16) ([]byte, bool, bool, error) {
	candidates := []struct {
		cf     uint16
		isWide bool
	}{
		{cf: cfDescW, isWide: true},
		{cf: cfDescA, isWide: false},
	}
	for _, item := range candidates {
		if item.cf == 0 {
			continue
		}
		fe := formatEtc{
			cfFormat: item.cf,
			dwAspect: dvaspectContent,
			lindex:   -1,
			tymed:    tymedHGlobal,
		}
		if dataObj.queryGetData(&fe) != sOK {
			continue
		}
		var stg stgMedium
		hr := dataObj.getData(&fe, &stg)
		if int32(hr) < 0 {
			return nil, false, false, fmt.Errorf("descriptor GetData failed: 0x%08x", hr)
		}
		raw, err := readDescriptorStgMedium(&stg)
		if err != nil {
			return nil, false, false, err
		}
		return raw, item.isWide, true, nil
	}
	return nil, false, false, nil
}

func readDescriptorStgMedium(stg *stgMedium) ([]byte, error) {
	defer releaseStgMedium(stg)
	if stg.tymed != tymedHGlobal || stg.unionMember == 0 {
		return nil, fmt.Errorf("unexpected descriptor tymed=%d", stg.tymed)
	}
	return readHGlobalBytes(stg.unionMember, 0, false, 0, false)
}

func readEntryContents(
	ctx context.Context,
	dataObj *iDataObject,
	cfContents uint16,
	entry descriptorEntry,
	remaining uint64,
) ([]byte, error) {
	var lastErr error
	for _, tymed := range []uint32{tymedIStream, tymedHGlobal} {
		fe := formatEtc{
			cfFormat: cfContents,
			dwAspect: dvaspectContent,
			lindex:   entry.index,
			tymed:    tymed,
		}
		var stg stgMedium
		hr := dataObj.getData(&fe, &stg)
		if int32(hr) < 0 {
			lastErr = fmt.Errorf("FileContents(%d, tymed=%d) failed: 0x%08x", entry.index, tymed, hr)
			continue
		}
		return readContentsStgMedium(ctx, &stg, entry, remaining)
	}
	if entry.hasSize && entry.size == 0 {
		return []byte{}, nil
	}
	return nil, lastErr
}

func rawPtr(addr uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&addr))
}

func readContentsStgMedium(
	ctx context.Context,
	stg *stgMedium,
	entry descriptorEntry,
	remaining uint64,
) ([]byte, error) {
	defer releaseStgMedium(stg)
	switch stg.tymed {
	case tymedIStream:
		if stg.unionMember == 0 {
			if entry.hasSize && entry.size == 0 {
				return []byte{}, nil
			}
			return nil, errors.New("empty IStream in STGMEDIUM")
		}
		stream := (*iStream)(rawPtr(stg.unionMember))
		return readStreamBytes(ctx, stream, remaining)
	case tymedHGlobal:
		if stg.unionMember == 0 {
			if entry.hasSize && entry.size == 0 {
				return []byte{}, nil
			}
			return nil, errors.New("empty HGLOBAL in STGMEDIUM")
		}
		return readHGlobalBytes(stg.unionMember, entry.size, entry.hasSize, remaining, true)
	default:
		return nil, fmt.Errorf("unsupported FileContents tymed=%d", stg.tymed)
	}
}

func readStreamBytes(ctx context.Context, stream *iStream, remaining uint64) ([]byte, error) {
	buf := make([]byte, 64*1024)
	out := make([]byte, 0)
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		hr, n := stream.read(buf)
		if int32(hr) < 0 {
			return nil, fmt.Errorf("IStream::Read failed: 0x%08x", hr)
		}
		if int(n) > len(buf) {
			return nil, errors.New("IStream::Read returned invalid byte count")
		}
		if n > 0 {
			if uint64(len(out))+uint64(n) > remaining {
				return nil, ErrFileTooLarge
			}
			out = append(out, buf[:n]...)
		}
		if hr == sFalse || n == 0 {
			break
		}
	}
	return out, nil
}

func readHGlobalBytes(
	hMem uintptr,
	knownSize uint64,
	hasKnownSize bool,
	maxBytes uint64,
	hasLimit bool,
) ([]byte, error) {
	sizePtr, _, _ := procGlobalSize.Call(hMem)
	size := uint64(sizePtr)
	if hasKnownSize && size > knownSize {
		size = knownSize
	}
	if hasLimit && size > maxBytes {
		return nil, ErrFileTooLarge
	}
	if size == 0 {
		return []byte{}, nil
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		return nil, errors.New("GlobalLock failed")
	}
	defer procGlobalUnlock.Call(hMem)

	src := unsafe.Slice((*byte)(rawPtr(ptr)), int(size))
	out := make([]byte, len(src))
	copy(out, src)
	return out, nil
}

package winhost

import (
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

const (
	wicRelease                 = 2 // IUnknown
	wicCreateDecoderFromStream = 4 // IWICImagingFactory
	wicCreateFormatConverter   = 10
	wicCreateStream            = 14
	wicInitializeFromMemory    = 16 // IWICStream
	wicGetFrame                = 13 // IWICBitmapDecoder
	wicGetSize                 = 3  // IWICBitmapSource
	wicCopyPixels              = 7
	wicInitializeConverter     = 8 // IWICFormatConverter

	coinitMultithreaded      = 0
	clsctxInprocServer       = 1
	rpcEChangedMode          = 0x80010106
	wicMetadataCacheOnDemand = 0
	wicDitherNone            = 0
	wicPaletteCustom         = 0
	wicWorkerCount           = 3
)

var (
	wicOLE32          = syscall.NewLazyDLL("ole32.dll")
	wicCoInitializeEx = wicOLE32.NewProc("CoInitializeEx")
	wicCoUninitialize = wicOLE32.NewProc("CoUninitialize")
	wicCoCreate       = wicOLE32.NewProc("CoCreateInstance")

	wicFactoryClass = syscall.GUID{Data1: 0xcacaf262, Data2: 0x9370, Data3: 0x4615, Data4: [8]byte{0xa1, 0x3b, 0x9f, 0x55, 0x39, 0xda, 0x4c, 0x0a}}
	wicFactoryID    = syscall.GUID{Data1: 0xec5ec8a9, Data2: 0xc395, Data3: 0x4314, Data4: [8]byte{0x9c, 0x77, 0x54, 0xd7, 0xa9, 0x35, 0xff, 0x70}}
	wicBGRA         = syscall.GUID{Data1: 0x6fddc324, Data2: 0x4e03, Data3: 0x4bfe, Data4: [8]byte{0xb1, 0x85, 0x3d, 0x77, 0x76, 0x8d, 0xc9, 0x0f}}
)

type wicObject struct {
	vtable *[17]uintptr
}

func (o *wicObject) release() {
	syscall.SyscallN(o.vtable[wicRelease], uintptr(unsafe.Pointer(o)))
}

type wicRequest struct {
	payload       []byte
	width, height int
	result        chan wicResult
}

type wicResult struct {
	pixels []byte
	err    error
}

var wicRequests = sync.OnceValue(func() chan wicRequest {
	requests := make(chan wicRequest, wicWorkerCount)
	ready := make(chan bool, wicWorkerCount)
	for range wicWorkerCount {
		go runWICDecoder(requests, ready)
	}
	available := false
	for range wicWorkerCount {
		if <-ready {
			available = true
		}
	}
	if available {
		return requests
	}
	return nil
})

func runWICDecoder(requests <-chan wicRequest, ready chan<- bool) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hr, _, _ := wicCoInitializeEx.Call(0, coinitMultithreaded)
	switch {
	case int32(hr) >= 0:
		defer wicCoUninitialize.Call()
	case uint32(hr) != rpcEChangedMode:
		ready <- false
		return
	}

	var factory *wicObject
	// The registered in-process class loads windowscodecs.dll.
	hr, _, _ = wicCoCreate.Call(uintptr(unsafe.Pointer(&wicFactoryClass)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(&wicFactoryID)), uintptr(unsafe.Pointer(&factory)))
	if int32(hr) < 0 {
		ready <- false
		return
	}
	defer factory.release()
	ready <- true

	for req := range requests {
		pixels, err := factory.decodeImage(req.payload, req.width, req.height)
		req.result <- wicResult{pixels: pixels, err: err}
	}
}

func decodeImageWithWIC(payload []byte, expectedW, expectedH int) ([]byte, bool, error) {
	// On arm64, SyscallN cannot pass Initialize's double in a floating-point register.
	if runtime.GOARCH == "arm64" {
		return nil, false, nil
	}
	requests := wicRequests()
	if requests == nil {
		return nil, false, nil
	}
	result := make(chan wicResult)
	requests <- wicRequest{payload: payload, width: expectedW, height: expectedH, result: result}
	decoded := <-result
	return decoded.pixels, true, decoded.err
}

func wicError(operation string, hr uintptr) error {
	return fmt.Errorf("decode image with WIC: %s failed (HRESULT 0x%08x)", operation, uint32(hr))
}

func (factory *wicObject) decodeImage(payload []byte, expectedW, expectedH int) ([]byte, error) {
	// WIC retains the memory pointer until the stream is released.
	var pin runtime.Pinner
	pin.Pin(&payload[0])
	defer pin.Unpin()

	var stream *wicObject
	hr, _, _ := syscall.SyscallN(factory.vtable[wicCreateStream], uintptr(unsafe.Pointer(factory)), uintptr(unsafe.Pointer(&stream)))
	if int32(hr) < 0 {
		return nil, wicError("CreateStream", hr)
	}
	defer stream.release()

	hr, _, _ = syscall.SyscallN(stream.vtable[wicInitializeFromMemory], uintptr(unsafe.Pointer(stream)),
		uintptr(unsafe.Pointer(&payload[0])), uintptr(len(payload)))
	if int32(hr) < 0 {
		return nil, wicError("InitializeFromMemory", hr)
	}

	var decoder *wicObject
	hr, _, _ = syscall.SyscallN(factory.vtable[wicCreateDecoderFromStream], uintptr(unsafe.Pointer(factory)),
		uintptr(unsafe.Pointer(stream)), 0, wicMetadataCacheOnDemand, uintptr(unsafe.Pointer(&decoder)))
	if int32(hr) < 0 {
		return nil, wicError("CreateDecoderFromStream", hr)
	}
	defer decoder.release()

	var frame *wicObject
	hr, _, _ = syscall.SyscallN(decoder.vtable[wicGetFrame], uintptr(unsafe.Pointer(decoder)), 0, uintptr(unsafe.Pointer(&frame)))
	if int32(hr) < 0 {
		return nil, wicError("GetFrame", hr)
	}
	defer frame.release()

	var width, height uint32
	hr, _, _ = syscall.SyscallN(frame.vtable[wicGetSize], uintptr(unsafe.Pointer(frame)),
		uintptr(unsafe.Pointer(&width)), uintptr(unsafe.Pointer(&height)))
	if int32(hr) < 0 {
		return nil, wicError("GetSize", hr)
	}
	if err := checkFrameDimensions(uint64(width), uint64(height)); err != nil {
		return nil, fmt.Errorf("frame image: %w", err)
	}
	if int(width) != expectedW || int(height) != expectedH {
		return nil, fmt.Errorf("image dimensions %dx%d do not match frame %dx%d", width, height, expectedW, expectedH)
	}

	var converter *wicObject
	hr, _, _ = syscall.SyscallN(factory.vtable[wicCreateFormatConverter], uintptr(unsafe.Pointer(factory)),
		uintptr(unsafe.Pointer(&converter)))
	if int32(hr) < 0 {
		return nil, wicError("CreateFormatConverter", hr)
	}
	defer converter.release()

	// The zero double alpha threshold takes two stack slots on 32-bit x86.
	if runtime.GOARCH == "386" {
		hr, _, _ = syscall.SyscallN(converter.vtable[wicInitializeConverter], uintptr(unsafe.Pointer(converter)),
			uintptr(unsafe.Pointer(frame)), uintptr(unsafe.Pointer(&wicBGRA)), wicDitherNone, 0, 0, 0, wicPaletteCustom)
	} else {
		hr, _, _ = syscall.SyscallN(converter.vtable[wicInitializeConverter], uintptr(unsafe.Pointer(converter)),
			uintptr(unsafe.Pointer(frame)), uintptr(unsafe.Pointer(&wicBGRA)), wicDitherNone, 0, 0, wicPaletteCustom)
	}
	if int32(hr) < 0 {
		return nil, wicError("Initialize converter", hr)
	}

	stride := int(width) * 4
	pixels := acquirePixels(stride * int(height))
	hr, _, _ = syscall.SyscallN(converter.vtable[wicCopyPixels], uintptr(unsafe.Pointer(converter)),
		0, uintptr(stride), uintptr(len(pixels)), uintptr(unsafe.Pointer(&pixels[0])))
	if int32(hr) < 0 {
		recyclePixels(pixels)
		return nil, wicError("CopyPixels", hr)
	}
	return pixels, nil
}

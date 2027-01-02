//go:build darwin

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	cfNumberSInt32Type    = 3
	cfNumberFloat64Type   = 6
	cfStringEncodingUTF8  = 0x08000100
	imageIOMaxPreviewEdge = 4096
)

var (
	imageIOOnce sync.Once
	imageIOOK   bool

	objcAutoreleasePoolPush func() uintptr
	objcAutoreleasePoolPop  func(pool uintptr)

	cfURLCreateFromFSRep   func(alloc uintptr, buf *byte, bufLen int64, isDir bool) uintptr
	cfDataCreateMutable    func(alloc uintptr, cap int64) uintptr
	cfDataGetLength        func(data uintptr) int64
	cfDataGetBytePtr       func(data uintptr) *byte
	cfDictionaryCreate     func(alloc uintptr, keys *uintptr, vals *uintptr, num int64, keyCB uintptr, valCB uintptr) uintptr
	cfNumberCreate         func(alloc uintptr, numType int64, valPtr unsafe.Pointer) uintptr
	cfStringCreateWithCStr func(alloc uintptr, cStr *byte, encoding uint32) uintptr
	cfRelease              func(ref uintptr)

	cgImageSourceCreateWithURL          func(url uintptr, opts uintptr) uintptr
	cgImageSourceCreateThumbnailAtIndex func(src uintptr, idx uint64, opts uintptr) uintptr
	cgImageDestCreateWithData           func(data uintptr, uti uintptr, count uint64, opts uintptr) uintptr
	cgImageDestAddImage                 func(dst uintptr, img uintptr, props uintptr)
	cgImageDestFinalize                 func(dst uintptr) bool

	symCFBooleanTrue                  uintptr
	symCFTypeDictionaryKeyCallBacks   uintptr
	symCFTypeDictionaryValueCallBacks uintptr
	symCGCreateThumbnailFromImgAlways uintptr
	symCGCreateThumbnailWithTransform uintptr
	symCGThumbnailMaxPixelSize        uintptr
	symCGDestLossyCompressionQuality  uintptr
	cfJPEGUTI                         uintptr
)

func loadDerefSymbol(lib uintptr, name string) (uintptr, error) {
	p, err := purego.Dlsym(lib, name)
	if err != nil {
		return 0, err
	}
	return **(**uintptr)(unsafe.Pointer(&p)), nil
}

func registerLibFuncErr(fptr any, lib uintptr, name string) bool {
	sym, err := purego.Dlsym(lib, name)
	if err != nil {
		return false
	}
	purego.RegisterFunc(fptr, sym)
	return true
}

func initDarwinImageIO() bool {
	imageIOOnce.Do(func() {
		libObjC, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			return
		}
		libCF, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			return
		}
		libIIO, err := purego.Dlopen("/System/Library/Frameworks/ImageIO.framework/ImageIO", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			return
		}
		symCFBooleanTrue, err = loadDerefSymbol(libCF, "kCFBooleanTrue")
		if err != nil {
			return
		}
		symCFTypeDictionaryKeyCallBacks, err = purego.Dlsym(libCF, "kCFTypeDictionaryKeyCallBacks")
		if err != nil {
			return
		}
		symCFTypeDictionaryValueCallBacks, err = purego.Dlsym(libCF, "kCFTypeDictionaryValueCallBacks")
		if err != nil {
			return
		}
		symCGCreateThumbnailFromImgAlways, err = loadDerefSymbol(libIIO, "kCGImageSourceCreateThumbnailFromImageAlways")
		if err != nil {
			return
		}
		symCGCreateThumbnailWithTransform, err = loadDerefSymbol(libIIO, "kCGImageSourceCreateThumbnailWithTransform")
		if err != nil {
			return
		}
		symCGThumbnailMaxPixelSize, err = loadDerefSymbol(libIIO, "kCGImageSourceThumbnailMaxPixelSize")
		if err != nil {
			return
		}
		symCGDestLossyCompressionQuality, err = loadDerefSymbol(libIIO, "kCGImageDestinationLossyCompressionQuality")
		if err != nil {
			return
		}

		if !registerLibFuncErr(&objcAutoreleasePoolPush, libObjC, "objc_autoreleasePoolPush") ||
			!registerLibFuncErr(&objcAutoreleasePoolPop, libObjC, "objc_autoreleasePoolPop") ||
			!registerLibFuncErr(&cfURLCreateFromFSRep, libCF, "CFURLCreateFromFileSystemRepresentation") ||
			!registerLibFuncErr(&cfDataCreateMutable, libCF, "CFDataCreateMutable") ||
			!registerLibFuncErr(&cfDataGetLength, libCF, "CFDataGetLength") ||
			!registerLibFuncErr(&cfDataGetBytePtr, libCF, "CFDataGetBytePtr") ||
			!registerLibFuncErr(&cfDictionaryCreate, libCF, "CFDictionaryCreate") ||
			!registerLibFuncErr(&cfNumberCreate, libCF, "CFNumberCreate") ||
			!registerLibFuncErr(&cfStringCreateWithCStr, libCF, "CFStringCreateWithCString") ||
			!registerLibFuncErr(&cfRelease, libCF, "CFRelease") ||
			!registerLibFuncErr(&cgImageSourceCreateWithURL, libIIO, "CGImageSourceCreateWithURL") ||
			!registerLibFuncErr(&cgImageSourceCreateThumbnailAtIndex, libIIO, "CGImageSourceCreateThumbnailAtIndex") ||
			!registerLibFuncErr(&cgImageDestCreateWithData, libIIO, "CGImageDestinationCreateWithData") ||
			!registerLibFuncErr(&cgImageDestAddImage, libIIO, "CGImageDestinationAddImage") ||
			!registerLibFuncErr(&cgImageDestFinalize, libIIO, "CGImageDestinationFinalize") {
			return
		}

		utiBytes := []byte("public.jpeg\x00")
		cfJPEGUTI = cfStringCreateWithCStr(0, &utiBytes[0], cfStringEncodingUTF8)
		runtime.KeepAlive(utiBytes)
		if cfJPEGUTI == 0 {
			return
		}
		imageIOOK = true
	})
	return imageIOOK
}

// imageIORawPreview decodes previewless RAW files in-process through macOS's
// native ImageIO.framework via purego (zero CGO, zero fork/exec, zero temp files).
func imageIORawPreview(ctx context.Context, path string, maxEdge int) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !initDarwinImageIO() {
		return nil, errors.New("ImageIO unavailable")
	}
	// ImageIO / RawCamera allocates Objective-C autoreleased objects internally;
	// Go worker OS threads have no Cocoa RunLoop, so lock the thread and drain
	// an explicit @autoreleasepool per call to prevent native memory leaks.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := objcAutoreleasePoolPush()
	defer objcAutoreleasePoolPop(pool)
	if maxEdge <= 0 {
		maxEdge = imageIOMaxPreviewEdge
	}
	pathBytes := []byte(path)
	if len(pathBytes) == 0 {
		return nil, errors.New("empty path")
	}
	urlRef := cfURLCreateFromFSRep(0, &pathBytes[0], int64(len(pathBytes)), false)
	runtime.KeepAlive(pathBytes)
	if urlRef == 0 {
		return nil, errors.New("ImageIO failed to build file URL")
	}
	defer cfRelease(urlRef)

	src := cgImageSourceCreateWithURL(urlRef, 0)
	if src == 0 {
		return nil, errors.New("ImageIO could not open image source")
	}
	defer cfRelease(src)

	maxPx := int32(maxEdge)
	maxPxNum := cfNumberCreate(0, cfNumberSInt32Type, unsafe.Pointer(&maxPx))
	runtime.KeepAlive(&maxPx)
	if maxPxNum == 0 {
		return nil, errors.New("ImageIO failed to build max pixel option")
	}
	defer cfRelease(maxPxNum)

	thumbKeys := [3]uintptr{
		symCGCreateThumbnailFromImgAlways,
		symCGCreateThumbnailWithTransform,
		symCGThumbnailMaxPixelSize,
	}
	thumbVals := [3]uintptr{
		symCFBooleanTrue,
		symCFBooleanTrue,
		maxPxNum,
	}
	thumbOpts := cfDictionaryCreate(0, &thumbKeys[0], &thumbVals[0], 3, symCFTypeDictionaryKeyCallBacks, symCFTypeDictionaryValueCallBacks)
	runtime.KeepAlive(&thumbKeys)
	runtime.KeepAlive(&thumbVals)
	if thumbOpts == 0 {
		return nil, errors.New("ImageIO failed to build thumbnail options")
	}
	defer cfRelease(thumbOpts)

	cgImg := cgImageSourceCreateThumbnailAtIndex(src, 0, thumbOpts)
	if cgImg == 0 {
		return nil, errors.New("ImageIO failed to decode preview image")
	}
	defer cfRelease(cgImg)

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	outData := cfDataCreateMutable(0, 0)
	if outData == 0 {
		return nil, errors.New("ImageIO failed to allocate output buffer")
	}
	defer cfRelease(outData)

	dest := cgImageDestCreateWithData(outData, cfJPEGUTI, 1, 0)
	if dest == 0 {
		return nil, errors.New("ImageIO failed to create JPEG destination")
	}
	defer cfRelease(dest)

	quality := float64(0.90)
	qualityNum := cfNumberCreate(0, cfNumberFloat64Type, unsafe.Pointer(&quality))
	runtime.KeepAlive(&quality)
	if qualityNum != 0 {
		defer cfRelease(qualityNum)
		encKeys := [1]uintptr{symCGDestLossyCompressionQuality}
		encVals := [1]uintptr{qualityNum}
		encProps := cfDictionaryCreate(0, &encKeys[0], &encVals[0], 1, symCFTypeDictionaryKeyCallBacks, symCFTypeDictionaryValueCallBacks)
		runtime.KeepAlive(&encKeys)
		runtime.KeepAlive(&encVals)
		if encProps != 0 {
			defer cfRelease(encProps)
			cgImageDestAddImage(dest, cgImg, encProps)
		} else {
			cgImageDestAddImage(dest, cgImg, 0)
		}
	} else {
		cgImageDestAddImage(dest, cgImg, 0)
	}

	if !cgImageDestFinalize(dest) {
		return nil, errors.New("ImageIO failed to encode JPEG")
	}
	n := cfDataGetLength(outData)
	if n < 16 || n > maxRawPreviewBytes {
		return nil, errors.New("ImageIO produced empty or oversized JPEG")
	}
	ptr := cfDataGetBytePtr(outData)
	if ptr == nil {
		return nil, errors.New("ImageIO output pointer nil")
	}
	return bytes.Clone(unsafe.Slice(ptr, int(n))), nil
}

// platformRawPreview decodes previewless RAW files via macOS ImageIO in-process
// (zero CGO, zero subprocess/temp-file overhead), falling back to /usr/bin/sips
// only if ImageIO cannot load or decode the file.
func platformRawPreview(ctx context.Context, path string) ([]byte, error) {
	if data, err := imageIORawPreview(ctx, path, imageIOMaxPreviewEdge); err == nil {
		return data, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "jianshan-raw-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	output := filepath.Join(dir, "preview.jpg")
	cmd := exec.CommandContext(ctx, "/usr/bin/sips", "-s", "format", "jpeg", "--resampleHeightWidthMax", "4096", path, "--out", output)
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("此 RAW 文件没有可用预览，系统也无法读取：%w", err)
	}
	return readEncoded(output, 64<<20)
}

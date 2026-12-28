//go:build windows

package secrets

import (
	"errors"
	"runtime"
	"syscall"
	"unsafe"
)

type dataBlob struct {
	Size uint32
	Data *byte
}

var (
	crypt32          = syscall.NewLazyDLL("crypt32.dll")
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	cryptProtectData = crypt32.NewProc("CryptProtectData")
	cryptUnprotect   = crypt32.NewProc("CryptUnprotectData")
	localFree        = kernel32.NewProc("LocalFree")
)

func blobFor(b []byte) dataBlob {
	blob := dataBlob{Size: uint32(len(b))}
	if len(b) > 0 {
		blob.Data = &b[0]
	}
	return blob
}

func protect(b []byte) ([]byte, error) {
	in, out := blobFor(b), dataBlob{}
	ok, _, _ := cryptProtectData.Call(uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0, 1, uintptr(unsafe.Pointer(&out)))
	runtime.KeepAlive(b)
	if ok == 0 {
		return nil, errors.New("Windows could not protect local credentials")
	}
	defer localFree.Call(uintptr(unsafe.Pointer(out.Data)))
	return append([]byte{}, unsafe.Slice(out.Data, int(out.Size))...), nil
}

func unprotect(b []byte) ([]byte, error) {
	in, out := blobFor(b), dataBlob{}
	ok, _, _ := cryptUnprotect.Call(uintptr(unsafe.Pointer(&in)), 0, 0, 0, 0, 1, uintptr(unsafe.Pointer(&out)))
	runtime.KeepAlive(b)
	if ok == 0 {
		return nil, errors.New("Windows could not unlock credentials for the current user")
	}
	defer localFree.Call(uintptr(unsafe.Pointer(out.Data)))
	return append([]byte{}, unsafe.Slice(out.Data, int(out.Size))...), nil
}

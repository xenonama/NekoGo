//go:build windows

package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

// Windows DPAPI (CryptProtectData / CryptUnprotectData) with the current
// user's default scope. Used to encrypt credentials at rest in config.json
// and the WARP identity mirror; the same user account can decrypt later
// without any key material stored beside the file.

var (
	crypt32DLL             = syscall.NewLazyDLL("crypt32.dll")
	procCryptProtectData   = crypt32DLL.NewProc("CryptProtectData")
	procCryptUnprotectData = crypt32DLL.NewProc("CryptUnprotectData")
	dpapiKernel32          = syscall.NewLazyDLL("kernel32.dll")
	procLocalFree          = dpapiKernel32.NewProc("LocalFree")
)

type dpapiBlob struct {
	cbData uint32
	pbData *byte
}

const cryptProtectUIForbidden = 0x1

func dpapiCall(protect bool, data []byte, entropy []byte) ([]byte, error) {
	if len(data) == 0 {
		return nil, nil
	}
	in := dpapiBlob{cbData: uint32(len(data)), pbData: &data[0]}
	var ent *dpapiBlob
	var entBytes []byte
	if len(entropy) > 0 {
		entBytes = entropy
		ent = &dpapiBlob{cbData: uint32(len(entropy)), pbData: &entBytes[0]}
	}
	var out dpapiBlob
	var err error
	if protect {
		var desc *uint16
		r1, _, e := procCryptProtectData.Call(
			uintptr(unsafe.Pointer(&in)),
			uintptr(unsafe.Pointer(desc)),
			uintptr(unsafe.Pointer(ent)),
			0,
			0,
			cryptProtectUIForbidden,
			uintptr(unsafe.Pointer(&out)),
		)
		if r1 == 0 {
			err = e
		}
	} else {
		var desc *uint16
		r1, _, e := procCryptUnprotectData.Call(
			uintptr(unsafe.Pointer(&in)),
			uintptr(unsafe.Pointer(&desc)),
			uintptr(unsafe.Pointer(ent)),
			0,
			0,
			cryptProtectUIForbidden,
			uintptr(unsafe.Pointer(&out)),
		)
		if desc != nil {
			procLocalFree.Call(uintptr(unsafe.Pointer(desc)))
		}
		if r1 == 0 {
			err = e
		}
	}
	if err != nil {
		return nil, fmt.Errorf("dpapi: %w", err)
	}
	if out.pbData == nil || out.cbData == 0 {
		return nil, fmt.Errorf("dpapi: empty result")
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.pbData)))
	res := make([]byte, out.cbData)
	copy(res, unsafe.Slice(out.pbData, out.cbData))
	return res, nil
}

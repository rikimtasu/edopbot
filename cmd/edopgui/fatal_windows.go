//go:build windows

package main

import (
	"fmt"
	"log"
	"os"
	"syscall"
	"unsafe"
)

var (
	user32DLL       = syscall.NewLazyDLL("user32.dll")
	procMessageBoxW = user32DLL.NewProc("MessageBoxW")
)

const mbOKIconError = 0x00000010

func fatalError(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	log.Print(msg)
	titlePtr, errTitle := syscall.UTF16PtrFromString("EDOPBot — Startup Error")
	msgPtr, errMsg := syscall.UTF16PtrFromString(msg)
	if errTitle == nil && errMsg == nil {
		_, _, _ = procMessageBoxW.Call(
			0,
			uintptr(unsafe.Pointer(msgPtr)),
			uintptr(unsafe.Pointer(titlePtr)),
			uintptr(mbOKIconError),
		)
	}
	os.Exit(1)
}

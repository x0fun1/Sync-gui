package main

import (
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

func init() {
	refreshExecutableIcon = func() {
		exe, err := os.Executable()
		if err != nil {
			return
		}
		path, err := windows.UTF16PtrFromString(exe)
		if err != nil {
			return
		}
		const (
			shcneUpdateItem = 0x2000
			shcnfPathW      = 0x5
		)
		notify := windows.NewLazySystemDLL("shell32.dll").NewProc("SHChangeNotify")
		if notify.Find() == nil {
			notify.Call(shcneUpdateItem, shcnfPathW, uintptr(unsafe.Pointer(path)), 0)
		}
	}
}

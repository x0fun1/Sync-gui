package main

/*
#include <dispatch/dispatch.h>
#include <stdint.h>
extern void startMenuOnMain(uintptr_t);
static void launchMenu(void *handle) {
	startMenuOnMain((uintptr_t)handle);
}
static void enqueueMenu(uintptr_t handle) {
	dispatch_async_f(dispatch_get_main_queue(), (void *)handle, launchMenu);
}
*/
import "C"

import (
	"runtime/cgo"

	"fyne.io/systray"
)

func init() {
	startTray = func(app *App) {
		start, _ := systray.RunWithExternalLoop(app.trayReady, func() {})
		handle := cgo.NewHandle(start)
		C.enqueueMenu(C.uintptr_t(handle))
	}
	stopTray = func() {}
}

//export startMenuOnMain
func startMenuOnMain(value C.uintptr_t) {
	handle := cgo.Handle(value)
	defer handle.Delete()
	handle.Value().(func())()
}

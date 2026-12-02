//go:build windows

package main

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows has several desktops per session: the normal one ("Default"), the sign-in and
// lock screen and UAC prompts ("Winlogon", the secure desktop). Screen capture and input
// only reach the desktop the calling *thread* is attached to, so all capture and input run
// on one OS-locked goroutine that follows whichever desktop currently receives input.
// Switching to the secure desktop only works for a SYSTEM process, which is what the
// service-launched session helper is.

var (
	pOpenInputDesktop = user32.NewProc("OpenInputDesktop")
	pSetThreadDesktop = user32.NewProc("SetThreadDesktop")
	pCloseDesktop     = user32.NewProc("CloseDesktop")
	pGetUserObjInfo   = user32.NewProc("GetUserObjectInformationW")
	pGetThreadDesktop = user32.NewProc("GetThreadDesktop")
)

const (
	uoiName              = 2
	desktopGenericAccess = 0x10000000 // GENERIC_ALL
)

var desktopCalls = make(chan func())

func init() {
	go func() {
		runtime.LockOSThread() // never unlocked: this thread belongs to the desktop worker
		cur := ""
		for f := range desktopCalls {
			cur = followInputDesktop(cur)
			f()
		}
	}()
}

// onDesktop runs f on the desktop worker thread and waits for it.
func onDesktop(f func()) {
	done := make(chan struct{})
	desktopCalls <- func() { f(); close(done) }
	<-done
}

func desktopName(h uintptr) string {
	var buf [256]uint16
	var n uint32
	r, _, _ := pGetUserObjInfo.Call(h, uoiName, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)*2), uintptr(unsafe.Pointer(&n)))
	if r == 0 {
		return ""
	}
	return windows.UTF16ToString(buf[:])
}

// followInputDesktop attaches the current thread to the input desktop if it changed.
func followInputDesktop(cur string) string {
	h, _, _ := pOpenInputDesktop.Call(0, 0, desktopGenericAccess)
	if h == 0 {
		return cur // e.g. not allowed for a normal user while UAC is showing
	}
	name := desktopName(h)
	if name == cur {
		pCloseDesktop.Call(h)
		return cur
	}
	if r, _, _ := pSetThreadDesktop.Call(h); r == 0 {
		pCloseDesktop.Call(h)
		return cur
	}
	// The previous desktop handle is released when the thread switches; we keep h open
	// while attached (a thread's desktop handle must stay valid).
	return name
}

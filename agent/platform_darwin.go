//go:build darwin

package main

/*
#cgo LDFLAGS: -framework CoreGraphics -framework ApplicationServices -framework CoreFoundation
#include <CoreGraphics/CoreGraphics.h>
#include <ApplicationServices/ApplicationServices.h>

static void hdMove(double x, double y, int dragButton) {
	CGEventType t = kCGEventMouseMoved;
	CGMouseButton b = kCGMouseButtonLeft;
	if (dragButton == 0) { t = kCGEventLeftMouseDragged; }
	if (dragButton == 2) { t = kCGEventRightMouseDragged; b = kCGMouseButtonRight; }
	CGEventRef e = CGEventCreateMouseEvent(NULL, t, CGPointMake(x, y), b);
	CGEventPost(kCGHIDEventTap, e);
	CFRelease(e);
}
static void hdButton(double x, double y, int btn, int down, int clicks) {
	CGEventType t; CGMouseButton b;
	if (btn == 2) { t = down ? kCGEventRightMouseDown : kCGEventRightMouseUp; b = kCGMouseButtonRight; }
	else if (btn == 1) { t = down ? kCGEventOtherMouseDown : kCGEventOtherMouseUp; b = kCGMouseButtonCenter; }
	else { t = down ? kCGEventLeftMouseDown : kCGEventLeftMouseUp; b = kCGMouseButtonLeft; }
	CGEventRef e = CGEventCreateMouseEvent(NULL, t, CGPointMake(x, y), b);
	CGEventSetIntegerValueField(e, kCGMouseEventClickState, clicks);
	CGEventPost(kCGHIDEventTap, e);
	CFRelease(e);
}
static void hdWheel(int dy) {
	CGEventRef e = CGEventCreateScrollWheelEvent(NULL, kCGScrollEventUnitLine, 1, -dy * 3);
	CGEventPost(kCGHIDEventTap, e);
	CFRelease(e);
}
static void hdKey(int code, int down, unsigned long long flags) {
	CGEventRef e = CGEventCreateKeyboardEvent(NULL, (CGKeyCode)code, down);
	CGEventSetFlags(e, (CGEventFlags)flags);
	CGEventPost(kCGHIDEventTap, e);
	CFRelease(e);
}
static void hdUnicode(UniChar *chars, int n) {
	for (int down = 1; down >= 0; down--) {
		CGEventRef e = CGEventCreateKeyboardEvent(NULL, 0, down);
		CGEventKeyboardSetUnicodeString(e, n, chars);
		CGEventPost(kCGHIDEventTap, e);
		CFRelease(e);
	}
}
static int hdCheckPermissions(void) {
	int ok = 1;
	if (!CGPreflightScreenCaptureAccess()) { CGRequestScreenCaptureAccess(); ok = 0; }
	const void *keys[] = { kAXTrustedCheckOptionPrompt };
	const void *vals[] = { kCFBooleanTrue };
	CFDictionaryRef opts = CFDictionaryCreate(NULL, keys, vals, 1, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	if (!AXIsProcessTrustedWithOptions(opts)) ok = 0;
	CFRelease(opts);
	return ok;
}
*/
import "C"

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"
)

const (
	macDir        = "/Library/Application Support/Remora"
	launchAgent   = "/Library/LaunchAgents/com.remora.agent.plist"
	launchAgentID = "com.remora.agent"
)

func configPath() string { return macDir + "/agent.json" }

func setupPlatform() {}

func osDescription() string {
	out, err := exec.Command("sw_vers", "-productVersion").Output()
	if err != nil {
		return "macOS"
	}
	return "macOS " + strings.TrimSpace(string(out))
}

func osascript(script string) error { return exec.Command("osascript", "-e", script).Run() }
func asQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func guiMessage(msg string) {
	osascript(fmt.Sprintf(`display dialog %s with title "Remora" buttons {"OK"} default button "OK"`, asQuote(msg)))
}

func askConsent(tech string) bool {
	err := osascript(fmt.Sprintf(`display dialog %s with title "Remora remote support" buttons {"Deny", "Allow"} default button "Allow" cancel button "Deny" with icon caution`,
		asQuote(consentPrompt(tech))))
	if err == nil {
		return true
	}
	return false
}

// ---- input via CoreGraphics events (needs Accessibility permission) ----

type macBackend struct {
	x, y     float64
	held     int // mouse button held, -1 none
	lastDown time.Time
	clicks   int
	mods     uint64
}

func newBackend() (backend, error) {
	if C.hdCheckPermissions() == 0 {
		log.Println("macOS permissions missing: allow Remora under System Settings > Privacy & Security > Screen Recording and Accessibility")
	}
	return &macBackend{held: -1}, nil
}

func (b *macBackend) move(x, y int) {
	b.x, b.y = float64(x), float64(y)
	C.hdMove(C.double(b.x), C.double(b.y), C.int(b.held))
}
func (b *macBackend) button(btn int, down bool) {
	if down {
		if time.Since(b.lastDown) < 400*time.Millisecond {
			b.clicks++
		} else {
			b.clicks = 1
		}
		b.lastDown = time.Now()
		b.held = btn
	} else {
		b.held = -1
	}
	d := 0
	if down {
		d = 1
	}
	C.hdButton(C.double(b.x), C.double(b.y), C.int(btn), C.int(d), C.int(b.clicks))
}
func (b *macBackend) wheel(dy int) { C.hdWheel(C.int(dy)) }

var macModFlags = map[string]uint64{
	"ShiftLeft": 0x20000, "ShiftRight": 0x20000, "ControlLeft": 0x40000, "ControlRight": 0x40000,
	"AltLeft": 0x80000, "AltRight": 0x80000, "MetaLeft": 0x100000, "MetaRight": 0x100000,
}

func (b *macBackend) key(k keyDef, down bool) {
	if f, ok := macModFlags[k.code]; ok {
		if down {
			b.mods |= f
		} else {
			b.mods &^= f
		}
	}
	d := 0
	if down {
		d = 1
	}
	C.hdKey(C.int(k.mac), C.int(d), C.ulonglong(b.mods))
}
func (b *macBackend) typeText(s string) {
	for _, r := range s {
		if r == '\n' {
			C.hdKey(36, 1, 0)
			C.hdKey(36, 0, 0)
			continue
		}
		u := utf16.Encode([]rune{r})
		C.hdUnicode((*C.UniChar)(unsafe.Pointer(&u[0])), C.int(len(u)))
	}
}

// ---- install / uninstall ----

func consoleUID() string {
	out, err := exec.Command("stat", "-f", "%u", "/dev/console").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func install(server, token string) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("run the install command with sudo")
	}
	cfg, err := enroll(server, token)
	if err != nil {
		return err
	}
	uid := consoleUID()
	if uid != "" {
		exec.Command("launchctl", "bootout", "gui/"+uid+"/"+launchAgentID).Run() // upgrade
	}
	if err := os.MkdirAll(macDir, 0o755); err != nil {
		return err
	}
	target := macDir + "/remora-agent"
	if err := copySelf(target); err != nil {
		return err
	}
	if err := saveConfig(cfg); err != nil {
		return err
	}
	os.Chmod(configPath(), 0o644) // runs in the user's GUI session; TODO(service): privileged helper
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>%s</string>
  <key>ProgramArguments</key><array><string>%s</string><string>run</string></array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>LimitLoadToSessionType</key><string>Aqua</string>
</dict></plist>
`, launchAgentID, target)
	if err := os.WriteFile(launchAgent, []byte(plist), 0o644); err != nil {
		return err
	}
	fmt.Println("Remora is installed. This computer is now available to your support team.")
	if uid != "" {
		if _, err := strconv.Atoi(uid); err == nil && uid != "0" {
			exec.Command("launchctl", "bootstrap", "gui/"+uid, launchAgent).Run()
		}
	}
	fmt.Println("macOS will ask to allow Remora under Privacy & Security > Screen Recording and Accessibility. Both are required.")
	return nil
}

func uninstall() error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("run the uninstall command with sudo")
	}
	if uid := consoleUID(); uid != "" {
		exec.Command("launchctl", "bootout", "gui/"+uid+"/"+launchAgentID).Run()
	}
	os.Remove(launchAgent)
	os.RemoveAll(macDir)
	fmt.Println("Remora has been removed.")
	return nil
}

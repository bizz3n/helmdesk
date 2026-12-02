//go:build windows

package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

var (
	user32           = windows.NewLazySystemDLL("user32.dll")
	kernel32         = windows.NewLazySystemDLL("kernel32.dll")
	shell32          = windows.NewLazySystemDLL("shell32.dll")
	pSendInput       = user32.NewProc("SendInput")
	pSetCursorPos    = user32.NewProc("SetCursorPos")
	pMapVirtualKey   = user32.NewProc("MapVirtualKeyW")
	pMessageBox      = user32.NewProc("MessageBoxW")
	pSetDPIAware     = user32.NewProc("SetProcessDPIAware")
	pAllocConsole    = kernel32.NewProc("AllocConsole")
	pSetConsoleTitle = kernel32.NewProc("SetConsoleTitleW")
	pShellExecute    = shell32.NewProc("ShellExecuteW")
)

const taskName = "Remora Agent"

func installDir() string { return filepath.Join(os.Getenv("ProgramFiles"), "Remora") }
func configPath() string {
	return filepath.Join(os.Getenv("ProgramData"), "Remora", "agent.json")
}

func setupPlatform() {
	pSetDPIAware.Call() // capture and cursor positions in real pixels on scaled displays
}

func setupLogFile(name string) {
	dir := filepath.Join(os.Getenv("LOCALAPPDATA"), "Remora")
	os.MkdirAll(dir, 0o755)
	if f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		log.SetOutput(f)
	}
	// Only one agent per machine (the first signed-in user's session wins).
	name16, _ := windows.UTF16PtrFromString(`Global\RemoraAgent`)
	if _, err := windows.CreateMutex(nil, false, name16); err == windows.ERROR_ALREADY_EXISTS {
		log.Println("another agent is already running")
		os.Exit(0)
	}
}

func osDescription() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE)
	if err != nil {
		return "Windows"
	}
	defer k.Close()
	name, _, _ := k.GetStringValue("ProductName")
	disp, _, _ := k.GetStringValue("DisplayVersion")
	build, _, _ := k.GetStringValue("CurrentBuild")
	if b := atoi(build); b >= 22000 { // ProductName still says "Windows 10" on Windows 11
		name = strings.Replace(name, "Windows 10", "Windows 11", 1)
	}
	return strings.TrimSpace(fmt.Sprintf("%s %s (build %s)", name, disp, build))
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}

func msgBox(text, title string, flags uintptr) int {
	t, _ := windows.UTF16PtrFromString(text)
	c, _ := windows.UTF16PtrFromString(title)
	r, _, _ := pMessageBox.Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), flags)
	return int(r)
}

const (
	mbOK        = 0x0
	mbYesNo     = 0x4
	mbIconError = 0x10
	mbIconQ     = 0x20
	mbIconInfo  = 0x40
	mbTopmost   = 0x40000
	mbSetFg     = 0x10000
	idYes       = 6
)

func showError(msg string) { msgBox(msg, "Remora", mbOK|mbIconError|mbTopmost|mbSetFg) }

func askConsent(tech string) bool {
	return msgBox(fmt.Sprintf("Technician \"%s\" is asking to view and control this computer.\n\nAllow the connection?\n\nYou can end it at any time by closing the Remora support window.", tech),
		"Remora remote support", mbYesNo|mbIconQ|mbTopmost|mbSetFg) == idYes
}

// ---- attended session console (shows the client that a session is active) ----

func attendedStart(code string) {
	pAllocConsole.Call()
	if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = f, f
		log.SetOutput(io.Discard)
	}
	t, _ := windows.UTF16PtrFromString("Remora remote support - close this window to end the session")
	pSetConsoleTitle.Call(uintptr(unsafe.Pointer(t)))
	fmt.Printf("Remora remote support\n=======================\nSupport code: %s\nConnecting...\n", code)
}
func attendedConnected() {
	fmt.Println("Connected. Your technician will ask for permission before seeing your screen.")
	fmt.Println("Close this window at any time to end the session.")
}
func viewersChanged(names []string) {
	if len(names) == 0 {
		fmt.Println(">> Nobody is viewing your screen right now.")
	} else {
		fmt.Printf(">> Now viewing your screen: %s\n", strings.Join(names, ", "))
	}
}
func attendedEnded() {
	fmt.Println("The session has ended. You can close this window.")
	msgBox("The remote support session has ended.", "Remora", mbOK|mbIconInfo|mbTopmost)
}

// ---- input via SendInput ----

type mouseInput struct {
	typ              uint32
	_                uint32
	dx, dy           int32
	mouseData, flags uint32
	time             uint32
	extra            uintptr
}
type keyInput struct {
	typ      uint32
	_        uint32
	vk, scan uint16
	flags    uint32
	time     uint32
	extra    uintptr
	_        [8]byte
}

const (
	inputMouse, inputKeyboard      = 0, 1
	keyExtended, keyUp, keyUnicode = 0x1, 0x2, 0x4
)

type winBackend struct{}

func newBackend() (backend, error) { return winBackend{}, nil }

func sendMouse(flags, data uint32) {
	in := mouseInput{typ: inputMouse, flags: flags, mouseData: data}
	onDesktop(func() { pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in)) })
}
func sendKey(vk, scan uint16, flags uint32) {
	in := keyInput{typ: inputKeyboard, vk: vk, scan: scan, flags: flags}
	onDesktop(func() { pSendInput.Call(1, uintptr(unsafe.Pointer(&in)), unsafe.Sizeof(in)) })
}

func (winBackend) move(x, y int) { onDesktop(func() { pSetCursorPos.Call(uintptr(x), uintptr(y)) }) }
func (winBackend) button(b int, down bool) {
	flags := map[int][2]uint32{0: {0x2, 0x4}, 1: {0x20, 0x40}, 2: {0x8, 0x10}}[b]
	if down {
		sendMouse(flags[0], 0)
	} else {
		sendMouse(flags[1], 0)
	}
}
func (winBackend) wheel(dy int) { sendMouse(0x800, uint32(int32(-dy*120))) }
func (winBackend) key(k keyDef, down bool) {
	scan, _, _ := pMapVirtualKey.Call(uintptr(k.vk), 0)
	var f uint32
	if k.ext {
		f |= keyExtended
	}
	if !down {
		f |= keyUp
	}
	sendKey(k.vk, uint16(scan), f)
}
func (winBackend) typeText(s string) {
	for _, u := range utf16.Encode([]rune(strings.ReplaceAll(s, "\r\n", "\n"))) {
		if u == '\n' {
			sendKey(0x0D, 0x1C, 0)
			sendKey(0x0D, 0x1C, keyUp)
			continue
		}
		sendKey(0, u, keyUnicode)
		sendKey(0, u, keyUnicode|keyUp)
	}
}

// ---- install / uninstall ----

func isElevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

// relaunchElevated re-runs this exe with the given args through the UAC prompt.
func relaunchElevated(args string) error {
	exe, _ := os.Executable()
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(exe)
	params, _ := windows.UTF16PtrFromString(args)
	r, _, _ := pShellExecute.Call(0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(file)), uintptr(unsafe.Pointer(params)), 0, 1)
	if r <= 32 {
		return fmt.Errorf("administrator permission is needed to install (code %d)", r)
	}
	return nil
}

func quoteArg(s string) string { return syscall.EscapeArg(s) }

func install(server, token string) error {
	if !isElevated() {
		return relaunchElevated(fmt.Sprintf("install --server %s --token %s", quoteArg(server), quoteArg(token)))
	}
	cfg, err := enroll(server, token)
	if err != nil {
		return err
	}
	removeService()                                                  // upgrade: the old service is replaced below
	exec.Command("schtasks", "/Delete", "/TN", taskName, "/F").Run() // pre-service versions
	exec.Command("taskkill", "/F", "/IM", "remora-agent.exe", "/FI", fmt.Sprintf("PID ne %d", os.Getpid())).Run()
	dir := installDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	target := filepath.Join(dir, "remora-agent.exe")
	if err := copySelf(target); err != nil {
		return fmt.Errorf("copy agent: %w", err)
	}
	if err := saveConfig(cfg); err != nil {
		return fmt.Errorf("save config: %w", err)
	}
	// Only SYSTEM and Administrators may read the machine key.
	exec.Command("icacls", dataDir(), "/inheritance:r", "/grant:r", "*S-1-5-18:(OI)(CI)F", "*S-1-5-32-544:(OI)(CI)F").Run()
	if err := installService(target); err != nil {
		return fmt.Errorf("install service: %w", err)
	}
	msgBox("Remora is installed. This computer is now available to your support team, including at the sign-in screen.", "Remora", mbOK|mbIconInfo|mbTopmost)
	return nil
}

func uninstall() error {
	if !isElevated() {
		return relaunchElevated("uninstall")
	}
	exec.Command("schtasks", "/Delete", "/TN", taskName, "/F").Run()
	removeService()
	os.RemoveAll(configPath())
	// The running exe can't delete itself: stop the service and remove files after exit.
	script := fmt.Sprintf(`ping -n 3 127.0.0.1 >nul & sc stop %s & ping -n 3 127.0.0.1 >nul & taskkill /F /IM remora-agent.exe & rmdir /S /Q "%s" & rmdir /S /Q "%s"`,
		serviceName, installDir(), dataDir())
	cmd := exec.Command("cmd", "/C", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP}
	if err := cmd.Start(); err != nil {
		return err
	}
	if !inServiceHelper && os.Getenv("USERNAME") != "" {
		msgBox("Remora has been removed from this computer.", "Remora", mbOK|mbIconInfo)
	}
	return nil
}

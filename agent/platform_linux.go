//go:build linux

package main

import (
	"bufio"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"syscall"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

const (
	installDirLinux = "/opt/remora"
	autostartFile   = "/etc/xdg/autostart/remora-agent.desktop"
)

func configPath() string { return "/etc/remora/agent.json" }
func setupPlatform()     {}

func osDescription() string {
	f, err := os.Open("/etc/os-release")
	if err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if v, ok := strings.CutPrefix(sc.Text(), "PRETTY_NAME="); ok {
				return "Linux: " + strings.Trim(v, `"`)
			}
		}
	}
	return "Linux"
}

func have(cmd string) bool { _, err := exec.LookPath(cmd); return err == nil }

func guiMessage(msg string) {
	if os.Getenv("DISPLAY") == "" {
		return
	}
	switch {
	case have("zenity"):
		exec.Command("zenity", "--info", "--title=Remora", "--text="+msg).Run()
	case have("kdialog"):
		exec.Command("kdialog", "--title", "Remora", "--msgbox", msg).Run()
	case have("notify-send"):
		exec.Command("notify-send", "Remora", msg).Run()
	}
}

func askConsent(tech string) bool {
	q := consentPrompt(tech)
	if os.Getenv("DISPLAY") != "" {
		switch {
		case have("zenity"):
			return exec.Command("zenity", "--question", "--title=Remora remote support", "--ok-label=Allow", "--cancel-label=Deny", "--text="+q).Run() == nil
		case have("kdialog"):
			return exec.Command("kdialog", "--title", "Remora remote support", "--yesno", q).Run() == nil
		case have("xmessage"):
			return exec.Command("xmessage", "-center", "-buttons", "Allow:0,Deny:1", q).Run() == nil
		}
	}
	return askConsentTerminal(tech)
}

// ---- input via the X11 XTEST extension ----

type x11Backend struct {
	c      *xgb.Conn
	root   xproto.Window
	keys   map[uint32]xproto.Keycode // keysym -> keycode
	shift  map[uint32]bool           // keysym needs Shift
	shiftK xproto.Keycode
}

func newBackend() (backend, error) {
	if os.Getenv("WAYLAND_DISPLAY") != "" && os.Getenv("DISPLAY") == "" {
		return nil, errors.New("Wayland sessions are not supported yet; sign in with an X11 (Xorg) session")
	}
	c, err := xgb.NewConn()
	if err != nil {
		return nil, err
	}
	if err := xtest.Init(c); err != nil {
		return nil, fmt.Errorf("XTEST extension missing: %w", err)
	}
	setup := xproto.Setup(c)
	b := &x11Backend{c: c, root: setup.DefaultScreen(c).Root, keys: map[uint32]xproto.Keycode{}, shift: map[uint32]bool{}}
	count := byte(setup.MaxKeycode - setup.MinKeycode + 1)
	km, err := xproto.GetKeyboardMapping(c, setup.MinKeycode, count).Reply()
	if err != nil {
		return nil, err
	}
	per := int(km.KeysymsPerKeycode)
	for i := 0; i < int(count); i++ {
		kc := xproto.Keycode(int(setup.MinKeycode) + i)
		for j := 0; j < per && j < 2; j++ {
			ks := uint32(km.Keysyms[i*per+j])
			if ks == 0 {
				continue
			}
			if _, ok := b.keys[ks]; !ok {
				b.keys[ks] = kc
				b.shift[ks] = j == 1
			}
		}
	}
	b.shiftK = b.keys[0xffe1]
	return b, nil
}

func (b *x11Backend) fake(typ byte, detail byte, x, y int16) {
	xtest.FakeInput(b.c, typ, detail, 0, b.root, x, y, 0)
}
func (b *x11Backend) move(x, y int) {
	b.fake(xproto.MotionNotify, 0, int16(x), int16(y))
	b.c.Sync()
}
func (b *x11Backend) button(btn int, down bool) {
	detail := map[int]byte{0: 1, 1: 2, 2: 3}[btn]
	if down {
		b.fake(xproto.ButtonPress, detail, 0, 0)
	} else {
		b.fake(xproto.ButtonRelease, detail, 0, 0)
	}
	b.c.Sync()
}
func (b *x11Backend) wheel(dy int) {
	btn := byte(5)
	if dy < 0 {
		btn, dy = 4, -dy
	}
	for i := 0; i < dy; i++ {
		b.fake(xproto.ButtonPress, btn, 0, 0)
		b.fake(xproto.ButtonRelease, btn, 0, 0)
	}
	b.c.Sync()
}
func (b *x11Backend) key(k keyDef, down bool) {
	kc, ok := b.keys[k.xks]
	if !ok {
		return
	}
	if down {
		b.fake(xproto.KeyPress, byte(kc), 0, 0)
	} else {
		b.fake(xproto.KeyRelease, byte(kc), 0, 0)
	}
	b.c.Sync()
}
func (b *x11Backend) typeText(s string) {
	for _, r := range s {
		ks := uint32(r)
		switch {
		case r == '\n':
			ks = 0xff0d
		case r == '\t':
			ks = 0xff09
		case r >= 0x100:
			ks = 0x01000000 | uint32(r)
		}
		kc, ok := b.keys[ks]
		if !ok {
			log.Printf("cannot type %q with the current keyboard layout", r)
			continue
		}
		if b.shift[ks] {
			b.fake(xproto.KeyPress, byte(b.shiftK), 0, 0)
		}
		b.fake(xproto.KeyPress, byte(kc), 0, 0)
		b.fake(xproto.KeyRelease, byte(kc), 0, 0)
		if b.shift[ks] {
			b.fake(xproto.KeyRelease, byte(b.shiftK), 0, 0)
		}
	}
	b.c.Sync()
}

// ---- install / uninstall ----

func install(server, token string) error {
	if err := requireRoot(); err != nil {
		return err
	}
	cfg, err := enroll(server, token)
	if err != nil {
		return err
	}
	exec.Command("pkill", "-f", installDirLinux+"/remora-agent run").Run() // upgrade
	if err := os.MkdirAll(installDirLinux, 0o755); err != nil {
		return err
	}
	target := installDirLinux + "/remora-agent"
	if err := copySelf(target); err != nil {
		return fmt.Errorf("copy agent: %w", err)
	}
	if err := saveConfig(cfg); err != nil {
		return err
	}
	// The agent runs inside the desktop session of whoever signs in, so it must be able to
	// read its config. TODO(service): move to a root service + per-session helper.
	os.Chmod(configPath(), 0o644)
	desktop := fmt.Sprintf("[Desktop Entry]\nType=Application\nName=Remora Agent\nExec=%s run\nNoDisplay=true\nX-GNOME-Autostart-enabled=true\n", target)
	os.MkdirAll("/etc/xdg/autostart", 0o755)
	if err := os.WriteFile(autostartFile, []byte(desktop), 0o644); err != nil {
		return fmt.Errorf("autostart: %w", err)
	}
	fmt.Println("Remora is installed. This computer is now available to your support team.")
	if u := consoleUser(); u != "" {
		if usr, err := user.Lookup(u); err == nil {
			display := os.Getenv("DISPLAY")
			if display == "" {
				display = ":0"
			}
			cmd := exec.Command("sudo", "-u", u, "env", "DISPLAY="+display, "XAUTHORITY="+usr.HomeDir+"/.Xauthority", target, "run")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if cmd.Start() == nil {
				fmt.Println("The agent is running now and will start automatically at every sign in.")
				return nil
			}
		}
	}
	fmt.Println("The agent will start automatically the next time someone signs in to the desktop.")
	return nil
}

func uninstall() error {
	if err := requireRoot(); err != nil {
		return err
	}
	os.Remove(autostartFile)
	os.RemoveAll("/etc/remora")
	os.RemoveAll(installDirLinux)
	exec.Command("pkill", "-f", installDirLinux+"/remora-agent run").Run()
	fmt.Println("Remora has been removed.")
	return nil
}

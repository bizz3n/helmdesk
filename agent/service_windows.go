//go:build windows

package main

import (
	"bufio"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

// The Windows agent is split in two processes:
//
//   - "service": a LocalSystem service that starts at boot. It has no desktop of its own,
//     so it launches the helper below into whichever session owns the physical console,
//     and relaunches it when that changes (sign in, sign out, user switch) or if it exits.
//   - "session": the helper. It runs as SYSTEM inside the console session, so it can see
//     and control the sign-in screen, lock screen and UAC prompts as well as the desktop.
//     It talks to the server exactly like the unattended agent on other platforms.
//
// The helper asks the service for things only a service may do (Ctrl+Alt+Del) by writing
// lines to its stdout, which the service reads through a pipe.

const serviceName = "RemoraAgent"

var (
	wtsapi32         = windows.NewLazySystemDLL("wtsapi32.dll")
	pWTSQuerySession = wtsapi32.NewProc("WTSQuerySessionInformationW")
	pWTSFreeMemory   = wtsapi32.NewProc("WTSFreeMemory")
	sasDLL           = windows.NewLazySystemDLL("sas.dll")
	pSendSAS         = sasDLL.NewProc("SendSAS")
	inServiceHelper  bool // true in the "session" helper process
)

func dataDir() string { return filepath.Join(os.Getenv("ProgramData"), "Remora") }

func serviceLog() {
	dir := filepath.Join(dataDir(), "logs")
	os.MkdirAll(dir, 0o755)
	name := filepath.Join(dir, "service.log")
	if st, err := os.Stat(name); err == nil && st.Size() > 5<<20 {
		os.Rename(name, name+".old")
	}
	if f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		log.SetOutput(f)
	}
}

// ---------------- service ----------------

type agentService struct{}

func runService() {
	serviceLog()
	if ok, _ := svc.IsWindowsService(); !ok {
		log.Println("'service' must be started by the Windows service manager")
		fmt.Println("This command is run by Windows. Use 'install' instead.")
		return
	}
	if err := svc.Run(serviceName, agentService{}); err != nil {
		log.Println("service failed:", err)
	}
}

func (agentService) Execute(_ []string, req <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); superviseHelper(stop) }()
	status <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	log.Println("service started")
	for c := range req {
		switch c.Cmd {
		case svc.Interrogate:
			status <- c.CurrentStatus
		case svc.Stop, svc.Shutdown:
			status <- svc.Status{State: svc.StopPending}
			close(stop)
			wg.Wait()
			log.Println("service stopped")
			return false, 0
		}
	}
	return false, 0
}

type helperProc struct {
	session uint32
	proc    windows.Handle
}

func (h *helperProc) running() bool {
	if h == nil || h.proc == 0 {
		return false
	}
	ev, _ := windows.WaitForSingleObject(h.proc, 0)
	return ev == uint32(windows.WAIT_TIMEOUT)
}

func (h *helperProc) kill() {
	if h != nil && h.proc != 0 {
		windows.TerminateProcess(h.proc, 0)
		windows.WaitForSingleObject(h.proc, 3000)
		windows.CloseHandle(h.proc)
		h.proc = 0
	}
}

func superviseHelper(stop <-chan struct{}) {
	var cur *helperProc
	backoff := time.Second
	defer func() { cur.kill() }()
	for {
		sid := windows.WTSGetActiveConsoleSessionId()
		if sid != 0xFFFFFFFF {
			if cur != nil && cur.session != sid {
				log.Printf("console moved to session %d; restarting helper", sid)
				cur.kill()
				cur = nil
			}
			if !cur.running() {
				if cur != nil {
					cur.kill()
				}
				h, err := launchHelper(sid)
				if err != nil {
					log.Printf("launch helper in session %d: %v", sid, err)
					time.Sleep(backoff)
					if backoff < 30*time.Second {
						backoff *= 2
					}
				} else {
					log.Printf("helper started in session %d", sid)
					cur, backoff = h, time.Second
				}
			}
		}
		select {
		case <-stop:
			return
		case <-time.After(2 * time.Second):
		}
	}
}

// launchHelper starts "remora-agent.exe session" as SYSTEM inside the given session.
func launchHelper(sid uint32) (*helperProc, error) {
	var self windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ALL_ACCESS, &self); err != nil {
		return nil, err
	}
	defer self.Close()
	var tok windows.Token
	if err := windows.DuplicateTokenEx(self, windows.MAXIMUM_ALLOWED, nil, windows.SecurityIdentification, windows.TokenPrimary, &tok); err != nil {
		return nil, err
	}
	defer tok.Close()
	if err := windows.SetTokenInformation(tok, windows.TokenSessionId, (*byte)(unsafe.Pointer(&sid)), 4); err != nil {
		return nil, fmt.Errorf("set session: %w", err)
	}

	// stdout pipe: the helper sends requests (e.g. Ctrl+Alt+Del) to the service.
	sa := &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), InheritHandle: 1}
	var rd, wr windows.Handle
	if err := windows.CreatePipe(&rd, &wr, sa, 0); err != nil {
		return nil, err
	}
	windows.SetHandleInformation(rd, windows.HANDLE_FLAG_INHERIT, 0)

	exe, _ := os.Executable()
	cmdline, _ := windows.UTF16PtrFromString(fmt.Sprintf(`"%s" session`, exe))
	desktop, _ := windows.UTF16PtrFromString(`winsta0\default`)
	si := &windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfo{})), Desktop: desktop,
		Flags: windows.STARTF_USESTDHANDLES, StdOutput: wr, StdErr: wr}
	var pi windows.ProcessInformation
	err := windows.CreateProcessAsUser(tok, nil, cmdline, nil, nil, true, windows.CREATE_NO_WINDOW, nil, nil, si, &pi)
	windows.CloseHandle(wr)
	if err != nil {
		windows.CloseHandle(rd)
		return nil, err
	}
	windows.CloseHandle(pi.Thread)
	go readHelperRequests(os.NewFile(uintptr(rd), "helper-stdout"))
	return &helperProc{session: sid, proc: pi.Process}, nil
}

func readHelperRequests(f *os.File) {
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		switch strings.TrimSpace(sc.Text()) {
		case "SAS":
			r, _, err := pSendSAS.Call(0) // FALSE = called by a service
			log.Printf("Ctrl+Alt+Del requested by technician (SendSAS: %v %v)", r, err)
		case "UNINSTALL":
			log.Println("uninstall requested by server")
			go uninstall()
		}
	}
}

// requestFromService is used by the helper; it is a no-op when not running under the service.
func requestFromService(line string) {
	if inServiceHelper {
		fmt.Fprintln(os.Stdout, line)
	}
}

// ---------------- session helper ----------------

func runSessionHelper() {
	inServiceHelper = true
	dir := filepath.Join(dataDir(), "logs")
	os.MkdirAll(dir, 0o755)
	if f, err := os.OpenFile(filepath.Join(dir, "session.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err == nil {
		log.SetOutput(f)
	}
	unattendedLoop()
}

// consoleUser returns the user signed in to the console session, or "" at the sign-in screen.
func consoleUserName() string {
	sid := windows.WTSGetActiveConsoleSessionId()
	var buf *uint16
	var n uint32
	if r, _, _ := pWTSQuerySession.Call(0, uintptr(sid), 5 /*WTSUserName*/, uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&n))); r == 0 {
		return ""
	}
	defer pWTSFreeMemory.Call(uintptr(unsafe.Pointer(buf)))
	name := windows.UTF16PtrToString(buf)
	if name == "" {
		return ""
	}
	if r, _, _ := pWTSQuerySession.Call(0, uintptr(sid), 7 /*WTSDomainName*/, uintptr(unsafe.Pointer(&buf)), uintptr(unsafe.Pointer(&n))); r != 0 {
		if d := windows.UTF16PtrToString(buf); d != "" {
			name = d + `\` + name
		}
	}
	return name
}

// ---------------- install / uninstall of the service ----------------

func installService(exe string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if s, err := m.OpenService(serviceName); err == nil { // upgrade
		s.Control(svc.Stop)
		waitStopped(s)
		s.Delete()
		s.Close()
		time.Sleep(time.Second)
	}
	s, err := m.CreateService(serviceName, exe, mgr.Config{
		DisplayName: "Remora Agent",
		Description: "Lets your support team view and control this computer through Remora.",
		StartType:   mgr.StartAutomatic,
	}, "service")
	if err != nil {
		return err
	}
	defer s.Close()
	s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 15 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 60 * time.Second},
	}, 86400)
	enableSoftwareSAS()
	return s.Start()
}

func waitStopped(s *mgr.Service) {
	for i := 0; i < 20; i++ {
		st, err := s.Query()
		if err != nil || st.State == svc.Stopped {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// enableSoftwareSAS lets services send Ctrl+Alt+Del (policy "SoftwareSASGeneration" = services).
func enableSoftwareSAS() {
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\Policies\System`, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	if v, _, err := k.GetIntegerValue("SoftwareSASGeneration"); err == nil && (v == 1 || v == 3) {
		return
	}
	k.SetDWordValue("SoftwareSASGeneration", 1)
}

func removeService() {
	m, err := mgr.Connect()
	if err != nil {
		return
	}
	defer m.Disconnect()
	if s, err := m.OpenService(serviceName); err == nil {
		s.Delete() // marked for deletion; removed once stopped
		s.Close()
	}
}

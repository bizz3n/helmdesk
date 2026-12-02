// Remora agent: connects a computer to a Remora server so technicians can view and
// control it from the browser.
//
// Usage:
//
//	remora-agent install --server https://support.example.com --token <install token>
//	remora-agent run                  (used by the autostart entry after install)
//	remora-agent uninstall
//	remora-agent --server URL --code 123456   (one-time attended support session)
//
// On Windows the server appends {server, code | installToken} to the .exe, so a
// double-click is enough.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const version = "0.1.0"

// Config is the persisted unattended-agent configuration.
type Config struct {
	Server string `json:"server"`
	ID     string `json:"id"`
	Key    string `json:"key"`
}

// Embedded is the trailer the server appends to Windows downloads.
type Embedded struct {
	Server       string `json:"server"`
	Code         string `json:"code,omitempty"`
	InstallToken string `json:"installToken,omitempty"`
}

var (
	flagServer   = flag.String("server", "", "server URL, e.g. https://support.example.com")
	flagCode     = flag.String("code", "", "6 digit support code (attended session)")
	flagToken    = flag.String("token", "", "install token (with the install command)")
	flagDemo     = flag.Bool("demo", false, "send a generated test screen instead of the real one (testing only)")
	flagInsecure = flag.Bool("insecure", false, "allow unencrypted http:// servers (testing only)")
	flagNoPrompt = flag.Bool("yes", false, "attended mode: skip the consent prompt (testing only)")
)

func main() {
	args := os.Args[1:]
	cmd := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	flag.CommandLine.Parse(args)
	setupPlatform()

	emb := readEmbedded()
	if emb != nil && *flagServer == "" {
		*flagServer = emb.Server
	}

	switch {
	case cmd == "install" || (cmd == "" && emb != nil && emb.InstallToken != ""):
		token := *flagToken
		if token == "" && emb != nil {
			token = emb.InstallToken
		}
		fatalIf(install(*flagServer, token))
	case cmd == "uninstall":
		fatalIf(uninstall())
	case cmd == "run":
		runUnattended()
	case cmd == "service": // Windows: started by the service manager
		runService()
	case cmd == "session": // Windows: helper launched by the service into the console session
		runSessionHelper()
	case cmd == "version":
		fmt.Println("remora-agent", version, runtime.GOOS, runtime.GOARCH)
	case cmd == "" && (*flagCode != "" || (emb != nil && emb.Code != "")):
		code := *flagCode
		if code == "" {
			code = emb.Code
		}
		runAttended(*flagServer, code)
	case cmd == "":
		if cfg, err := loadConfig(); err == nil && cfg.ID != "" {
			if runtime.GOOS == "windows" { // the service runs the agent; don't start a second copy
				showError("Remora is installed and running as a Windows service. Nothing else to do.")
				return
			}
			runUnattended()
			return
		}
		showError("This app needs a support code or installer from your IT provider's support portal.")
		os.Exit(2)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", cmd)
		os.Exit(2)
	}
}

func fatalIf(err error) {
	if err != nil {
		log.Println("error:", err)
		showError(err.Error())
		os.Exit(1)
	}
}

// ---------------- embedded config trailer ----------------

func readEmbedded() *Embedded {
	exe, err := os.Executable()
	if err != nil {
		return nil
	}
	f, err := os.Open(exe)
	if err != nil {
		return nil
	}
	defer f.Close()
	st, _ := f.Stat()
	if st.Size() < 12 {
		return nil
	}
	tail := make([]byte, 12)
	if _, err := f.ReadAt(tail, st.Size()-12); err != nil || string(tail[4:]) != "RMCFG001" {
		return nil
	}
	n := int64(tail[0]) | int64(tail[1])<<8 | int64(tail[2])<<16 | int64(tail[3])<<24
	if n <= 0 || n > 4096 || n > st.Size()-12 {
		return nil
	}
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, st.Size()-12-n); err != nil {
		return nil
	}
	var e Embedded
	if json.Unmarshal(buf, &e) != nil || e.Server == "" {
		return nil
	}
	return &e
}

// ---------------- config ----------------

func loadConfig() (*Config, error) {
	b, err := os.ReadFile(configPath())
	if err != nil {
		return nil, err
	}
	var c Config
	return &c, json.Unmarshal(b, &c)
}

func saveConfig(c *Config) error {
	if err := os.MkdirAll(filepath.Dir(configPath()), 0o755); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return os.WriteFile(configPath(), b, 0o600)
}

func checkServer(server string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(server, "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid server URL %q", server)
	}
	if u.Scheme != "https" && !(*flagInsecure && u.Scheme == "http") {
		return nil, fmt.Errorf("server must use https:// (use --insecure only for local testing)")
	}
	return u, nil
}

func hostInfo() (hostname, osName, username string) {
	hostname, _ = os.Hostname()
	return hostname, osDescription(), consoleUserName()
}

// enroll exchanges an install token for a machine id and key.
func enroll(server, token string) (*Config, error) {
	u, err := checkServer(server)
	if err != nil {
		return nil, err
	}
	if token == "" {
		return nil, errors.New("missing install token")
	}
	hn, osName, _ := hostInfo()
	body, _ := json.Marshal(map[string]string{"token": token, "hostname": hn, "os": osName})
	resp, err := http.Post(u.String()+"/api/agent/enroll", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("could not reach the server: %w", err)
	}
	defer resp.Body.Close()
	var out struct{ ID, Key, Error string }
	json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&out)
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("enrollment failed: %s", out.Error)
	}
	return &Config{Server: u.String(), ID: out.ID, Key: out.Key}, nil
}

// ---------------- connection ----------------

type session struct {
	ws      *websocket.Conn
	wmu     sync.Mutex
	scr     ScreenSource
	in      *Input
	ackCh   chan struct{}
	keyCh   chan struct{}
	mu      sync.Mutex
	stream  bool
	streamC *sync.Cond
	closed  bool
	attend  bool
}

func (s *session) send(v any) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.ws.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return s.ws.WriteJSON(v)
}

func (s *session) sendBinary(b []byte) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	s.ws.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return s.ws.WriteMessage(websocket.BinaryMessage, b)
}

func dial(server string) (*websocket.Conn, error) {
	u, err := checkServer(server)
	if err != nil {
		return nil, err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path = "/ws/agent"
	d := websocket.Dialer{HandshakeTimeout: 15 * time.Second, Proxy: http.ProxyFromEnvironment}
	ws, _, err := d.Dial(u.String(), nil)
	return ws, err
}

// serve runs one connection until it closes. Returns fatal=true when retrying is pointless.
func serve(ws *websocket.Conn, hello map[string]any, attended bool) (fatal bool, err error) {
	scr, err := newScreenSource(*flagDemo)
	if err != nil {
		return false, err
	}
	defer scr.Close()
	s := &session{ws: ws, scr: scr, in: newInput(scr), ackCh: make(chan struct{}, 1), keyCh: make(chan struct{}, 1), attend: attended}
	s.streamC = sync.NewCond(&s.mu)
	defer s.in.ReleaseAll()

	if err := s.send(hello); err != nil {
		return false, err
	}
	ws.SetReadLimit(1 << 20)
	go s.streamLoop()
	go func() { // heartbeat so the server updates "last seen"
		for {
			time.Sleep(60 * time.Second)
			s.mu.Lock()
			c := s.closed
			s.mu.Unlock()
			if c || s.send(map[string]string{"type": "ping"}) != nil {
				return
			}
		}
	}()
	defer func() {
		s.mu.Lock()
		s.closed = true
		s.streamC.Broadcast()
		s.mu.Unlock()
	}()

	for {
		ws.SetReadDeadline(time.Now().Add(120 * time.Second))
		_, data, err := ws.ReadMessage()
		if err != nil {
			return false, err
		}
		var m map[string]any
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m["type"] {
		case "welcome":
			log.Printf("connected as %v", m["id"])
			if attended {
				attendedConnected()
			}
		case "error":
			log.Printf("server: %v", m["message"])
			if f, _ := m["fatal"].(bool); f {
				showError(fmt.Sprint(m["message"]))
				return true, errors.New(fmt.Sprint(m["message"]))
			}
		case "stream":
			on, _ := m["on"].(bool)
			s.mu.Lock()
			s.stream = on
			s.streamC.Broadcast()
			s.mu.Unlock()
			if !on {
				s.in.ReleaseAll()
			}
		case "ack":
			select {
			case s.ackCh <- struct{}{}:
			default:
			}
		case "keyframe":
			select {
			case s.keyCh <- struct{}{}:
			default:
			}
		case "request":
			viewerID, _ := m["viewerId"].(string)
			tech, _ := m["technician"].(string)
			go func() {
				allowed := *flagNoPrompt || askConsent(tech)
				log.Printf("consent for %s: %v", tech, allowed)
				s.send(map[string]any{"type": "consent", "viewerId": viewerID, "allowed": allowed})
			}()
		case "viewers":
			list, _ := m["list"].([]any)
			names := make([]string, 0, len(list))
			for _, n := range list {
				names = append(names, fmt.Sprint(n))
			}
			viewersChanged(names)
		case "input":
			s.in.Handle(m)
		case "combo":
			c, _ := m["combo"].(string)
			if c == "cad" {
				requestFromService("SAS") // only a service may send Ctrl+Alt+Del
			} else {
				s.in.Combo(c)
			}
		case "uninstall":
			log.Println("server asked to uninstall")
			if !attended {
				if inServiceHelper {
					requestFromService("UNINSTALL")
				} else {
					uninstall()
				}
			}
			return true, errors.New("removed by server")
		}
	}
}

// streamLoop captures and sends frames while at least one viewer is watching.
func (s *session) streamLoop() {
	var lastHash uint32
	const minInterval = 66 * time.Millisecond // ~15 fps max
	for {
		s.mu.Lock()
		for !s.stream && !s.closed {
			s.streamC.Wait()
			lastHash = 0
		}
		closed := s.closed
		s.mu.Unlock()
		if closed {
			return
		}
		start := time.Now()
		force := false
		select {
		case <-s.keyCh:
			force = true
		default:
		}
		frame, w, h, hash, err := s.scr.Capture()
		if err != nil {
			log.Println("capture:", err)
			time.Sleep(time.Second)
			continue
		}
		if s.scr.SizeChanged(w, h) {
			s.send(map[string]any{"type": "info", "width": w, "height": h})
			force = true
		}
		if hash == lastHash && !force {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		lastHash = hash
		jpg, err := encodeJPEG(frame)
		if err != nil {
			continue
		}
		// Drain a stale ack, send, then wait for the server's ack (one frame in flight).
		select {
		case <-s.ackCh:
		default:
		}
		if s.sendBinary(jpg) != nil {
			return
		}
		select {
		case <-s.ackCh:
		case <-time.After(5 * time.Second):
		}
		if d := time.Since(start); d < minInterval {
			time.Sleep(minInterval - d)
		}
	}
}

func runUnattended() {
	setupLogFile("agent.log")
	unattendedLoop()
}

func unattendedLoop() {
	backoff := time.Second
	for {
		cfg, err := loadConfig()
		if err != nil || cfg.ID == "" {
			log.Println("not installed; exiting")
			return
		}
		ws, err := dial(cfg.Server)
		if err != nil {
			log.Println("connect:", err)
		} else {
			backoff = time.Second
			hn, osName, un := hostInfo()
			fatal, err := serve(ws, map[string]any{"type": "hello", "mode": "unattended", "id": cfg.ID, "key": cfg.Key,
				"hostname": hn, "os": osName, "user": un, "version": version}, false)
			ws.Close()
			log.Println("disconnected:", err)
			if fatal {
				return
			}
		}
		time.Sleep(backoff)
		if backoff < 60*time.Second {
			backoff *= 2
		}
	}
}

func runAttended(server, code string) {
	attendedStart(code)
	ws, err := dial(server)
	if err != nil {
		fatalIf(fmt.Errorf("could not connect to the support server: %w", err))
	}
	hn, osName, un := hostInfo()
	_, err = serve(ws, map[string]any{"type": "hello", "mode": "attended", "code": code,
		"hostname": hn, "os": osName, "user": un, "version": version}, true)
	ws.Close()
	log.Println("session ended:", err)
	attendedEnded()
}

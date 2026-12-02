# Remora

Self-hosted, browser-based remote support. Technicians sign in (password + mandatory 2FA)
and view and control Windows, macOS and Linux computers from the browser. Computers join
either **unattended** (an installer from the dashboard) or **attended** (a one-time support
code; the client must click Allow). Everything is recorded in an audit log.

See [ARCHITECTURE.md](ARCHITECTURE.md) for the design, security model and roadmap.

```
server/   Node.js 22 server: API, dashboard, WebSocket relay, SQLite storage
agent/    Go agent for Windows, macOS and Linux (single binary, no runtime needed)
test/     End-to-end test (real X11 desktop on Xvfb)
```

## Put it on a VPS (recommended)

You need an Ubuntu 22.04+/Debian 12+ VPS (1 vCPU / 1 GB RAM is enough to start) and a
domain name, for example `support.example.com`.

1. In your DNS, create an **A record** for `support.example.com` pointing to the VPS's IP.
2. On the VPS:

   ```bash
   git clone https://github.com/bizz3n/helmdesk.git remora && cd remora
   sudo ./deploy/install.sh support.example.com
   ```

The script installs Node.js 22, Go (to build the agents) and Caddy (automatic HTTPS
certificates), copies the app to `/opt/remora`, stores data in `/var/lib/remora`, and
runs it as the `remora` systemd service on 127.0.0.1 behind Caddy. At the end it prints the
`admin` password once. Sign in at `https://support.example.com` and scan the 2FA QR code.

- **Update:** `git pull && sudo ./deploy/install.sh`
- **Logs:** `journalctl -u remora -f`
- **Settings:** `/etc/remora/server.env`, then `sudo systemctl restart remora`
- **Back up:** `/var/lib/remora` (the SQLite database)

## Run it by hand (development)

Requirements: Node.js 22.13+ (built-in SQLite), Go 1.26+ to build the agents.

```bash
./scripts/build-agents.sh            # Windows + Linux agents into agent/dist
cd server && npm install && npm start  # http://localhost:8080
```

macOS agents must be built **on a Mac** (they use Apple's CoreGraphics through cgo):

```bash
cd agent
CGO_ENABLED=1 GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o dist/remora-agent-darwin-arm64 .
CGO_ENABLED=1 GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o dist/remora-agent-darwin-amd64 .
```

Copy those two files into `/opt/remora/agent/dist/` on the server to offer Mac downloads.

On first start the server prints a password for the user `admin` (or uses `ADMIN_PASSWORD`).

### Server settings (environment variables)

| Variable | Meaning |
|---|---|
| `PORT`, `HOST` | Listen port (default 8080) and address (default 0.0.0.0) |
| `PUBLIC_URL` | The https address clients and agents use. Set this in production |
| `TLS_CERT`, `TLS_KEY` | Serve HTTPS directly instead of behind a reverse proxy |
| `TRUST_PROXY=1` | Trust `X-Forwarded-For` / `X-Forwarded-Proto` from your reverse proxy |
| `DATA_DIR` | Where the SQLite database lives (default `./data`) |
| `AGENT_DIR` | Where agent binaries are (default `../agent/dist`) |
| `ADMIN_PASSWORD` | Password for the first `admin` user (otherwise random) |
| `BRAND_NAME` | Name shown in the UI and prompts |

Agents refuse plain `http://` servers unless started with `--insecure`, so HTTPS is required
outside of local testing.

## Adding computers

**Unattended (always available):** Installers tab → choose a group, how many computers and
how long the link is valid → Create installer.
- Windows: download and run the .exe. It asks for admin rights once, installs to
  `C:\Program Files\Remora` and registers the **Remora Agent** Windows service. The
  computer is then reachable whenever it's on, including at the sign-in and lock screen and
  during UAC prompts, and technicians can send Ctrl+Alt+Del.
- macOS / Linux: paste the shown command into a terminal (it uses `sudo`). macOS then asks
  for **Screen Recording** and **Accessibility** permission; both are needed.

**Attended (one-time help):** Support sessions tab → Create support code. Send the client
the link (or the 6 digit code for `https://your-server/join`). They download and run the
app, then click **Allow** when it asks. Codes work once and expire after 30 minutes.

## Test

```bash
cd agent && CGO_ENABLED=0 go build -o dist/remora-agent-linux-amd64 .
cd .. && sudo node test/e2e.mjs /tmp/shots   # needs Xvfb and Playwright with Chromium
```

The test signs in with 2FA, creates an installer, installs the Linux agent, watches a real
X11 desktop, clicks and types into it, checks client consent (deny and allow), checks that
install tokens and support codes can't be reused, and checks the audit log.

## Known limits of this first version

- **Video** is JPEG frames over WebSocket through the server (works through any firewall;
  uses more bandwidth than video codecs). WebRTC is the planned upgrade.
- **Primary monitor only.** No clipboard sync, file transfer or chat yet.
- **Windows:** the service shows the physical console session. Remote Desktop (RDP)
  sessions on servers aren't shown yet. Not yet tested on a real Windows PC.
- **macOS:** needs to be built on a Mac, and should be signed and notarized with an Apple
  Developer ID for a smooth install. Not tested yet.
- **Linux:** X11 sessions only. Wayland-only desktops need the PipeWire screen-cast portal.
- **Code signing:** unsigned Windows downloads trigger SmartScreen warnings. Signing will
  require moving the appended config out of the file tail.
- On macOS and Linux the machine key is stored in a file readable by local users (the agent
  runs as the signed-in user). On Windows it is readable only by SYSTEM and Administrators.

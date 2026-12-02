# Remora: architecture proposal and MVP scope

Remora is a working name for a self-hosted, browser-based remote support tool.
Technicians sign in to a web dashboard, see the computers they support, and view and
control them from the browser. Clients can be helped two ways: **unattended** (an agent
is installed and always reachable) and **attended** (the client joins with a one-time
code and must click "Allow" before anyone sees their screen).

## Components

```
 Technician browser                 Remora server (Node.js)                 Client PC (Windows)
 ┌──────────────────┐   HTTPS +    ┌──────────────────────────────┐   WSS    ┌───────────────────┐
 │ Dashboard (SPA)  │──WebSocket──▶│ Auth: password + TOTP 2FA,   │◀─────────│ remora-agent.exe│
 │ Viewer (canvas)  │◀─────────────│   roles, session cookies     │ outbound │  screen capture   │
 └──────────────────┘              │ Relay: frames ▶ viewers,     │  only    │  input injection  │
                                   │   input ▶ agent              │          │  consent prompt   │
 Client browser                    │ SQLite: users, machines,     │          └───────────────────┘
 ┌──────────────────┐              │   join codes, audit log      │
 │ /join page       │─────HTTPS───▶│ Serves agent with embedded   │
 └──────────────────┘              │   server URL + join code     │
                                   └──────────────────────────────┘
```

1. **Server (relay + API + dashboard).** One Node.js process. It serves the dashboard,
   the REST API, and two WebSocket endpoints: `/ws/agent` for agents and `/ws/view` for
   technician viewers. Every agent connection is outbound from the client PC, so no port
   forwarding or VPN is needed on the client side. Storage is SQLite (built into Node 22).
2. **Agent (Go, single .exe).** Captures the screen, encodes JPEG, sends frames over the
   WebSocket, and applies mouse and keyboard input with the Windows `SendInput` API.
   One binary handles both modes: it reads its server URL and join code or install token
   from data the server appends to the .exe at download time, so the client only has to
   double-click it.
3. **Viewer (browser).** A canvas that draws frames and turns mouse and keyboard events
   into normalized input messages.

## Windows agent: service + session helper

On Windows the installer registers a LocalSystem service (`RemoraAgent`). A service has no
screen, so it launches `remora-agent.exe session` as SYSTEM inside the session that owns
the physical console, and relaunches it whenever that changes (sign in, sign out, switch
user) or the helper exits. Because the helper is SYSTEM, its capture and input thread can
follow the input desktop onto the secure desktop, so technicians see and control the
sign-in screen, lock screen and UAC prompts. Ctrl+Alt+Del is sent by the service itself
(`SendSAS`), at the helper's request over a pipe. The machine key is readable only by SYSTEM
and Administrators.

## Transport: why relay first, WebRTC later

The MVP sends JPEG frames through the server over WebSockets, with one frame in flight
at a time (the server acks each frame, so a slow technician connection lowers the frame
rate instead of building lag). This works through every firewall and NAT that allows
HTTPS, and it is simple to audit because all traffic passes the server.

Phase 2 adds **WebRTC** with H.264/VP8 video: the server becomes the signaling channel,
peers try a direct connection, and a TURN server is the fallback. This cuts bandwidth by
roughly 5 to 10 times and lowers latency, at the cost of a TURN server to run.

## Security model

| Area | MVP behavior |
|---|---|
| Passwords | scrypt hashes, 10 character minimum, login rate limiting per IP and username |
| 2FA | TOTP (any authenticator app) is **mandatory** for every technician; set up at first login; codes can't be reused |
| Sessions | Random 256-bit token in an HttpOnly, SameSite=Strict cookie (Secure under HTTPS); only a hash is stored; 12 hour lifetime |
| Roles | `admin` (users, install tokens, audit log, all machines) and `technician` (machines and support sessions) |
| Attended consent | The agent shows a Windows prompt naming the technician; nothing is captured until the client clicks Yes. A banner-style notice stays in the console while connected |
| Unattended enrollment | Admin creates a single-use or limited-use install token that expires; each agent then gets its own random key (only the hash is stored) |
| Audit log | Logins, failed logins, 2FA changes, user changes, enrollments, join codes, every view and control start and stop, with user, IP and time |
| Transport | Run behind HTTPS (built-in TLS via `TLS_CERT`/`TLS_KEY`, or a reverse proxy such as Caddy). Agents refuse plain `ws://` unless started with `-insecure` |

## MVP scope (this first version)

In:
- Technician logins with roles, mandatory TOTP 2FA, admin user management
- Machine list with online status, OS and last seen
- Attended sessions: technician makes a 6 digit code, client opens `/join`, downloads the
  agent, approves the consent prompt
- Unattended agents: an admin clicks **Download installer** in the dashboard, which hands out
  the agent with the server URL and a fresh install token baked in. Running it on the client
  PC enrolls the machine, copies the agent to Program Files and registers it to start at logon
- Browser viewer with mouse, keyboard and a view-only toggle (Ctrl+Alt+Del is not in the MVP)
- Audit log page

Not yet (planned):
- WebRTC video, multiple monitors, clipboard sync, file transfer, chat
- Code signing (needed to avoid SmartScreen warnings; appended config must then move to
  a signed-friendly spot such as the file name or a resource)
- macOS and Linux agents (the agent compiles for Linux today with a demo screen source
  for testing)
- SSO (OIDC), per-group permissions, session recording

## Guesses to confirm

- Clients are mostly Windows 10/11. **Guess**: macOS support can wait.
- One company, tens of technicians, hundreds of machines, self-hosted on one Linux VM.
  **Guess**: SQLite is enough at that size; PostgreSQL is a later swap.

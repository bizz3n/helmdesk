// WebSocket relay between agents (client PCs) and viewers (technician browsers).
import crypto from 'node:crypto';
import { WebSocketServer } from 'ws';
import { db, now } from './db.js';
import { audit } from './audit.js';
import { sha256, randomToken } from './auth.js';

const AGENT_MAX_MSG = 16 * 1024 * 1024;
const VIEWER_MAX_MSG = 64 * 1024;
const VIEWER_BUFFER_LIMIT = 4 * 1024 * 1024; // skip frames for slow viewers

/** machineId -> live agent connection */
export const agents = new Map();

export const isOnline = (id) => agents.has(id);

function send(ws, obj) { if (ws.readyState === 1) ws.send(JSON.stringify(obj)); }

export function createRelay({ authenticateUpgrade, clientIp }) {
  const agentWss = new WebSocketServer({ noServer: true, maxPayload: AGENT_MAX_MSG });
  const viewerWss = new WebSocketServer({ noServer: true, maxPayload: VIEWER_MAX_MSG });

  // ---------------- agents ----------------
  agentWss.on('connection', (ws, req) => {
    const ip = clientIp(req);
    let agent = null;
    const helloTimer = setTimeout(() => ws.close(4001, 'hello timeout'), 10000);

    ws.on('message', (data, isBinary) => {
      if (!agent) {
        if (isBinary) return ws.close(4002, 'expected hello');
        clearTimeout(helloTimer);
        let msg; try { msg = JSON.parse(data); } catch { return ws.close(4002, 'bad json'); }
        agent = handleHello(ws, msg, ip);
        return;
      }
      if (isBinary) return onFrame(agent, data);
      let msg; try { msg = JSON.parse(data); } catch { return; }
      onAgentMessage(agent, msg);
    });
    ws.on('close', () => { clearTimeout(helloTimer); if (agent) onAgentClose(agent); });
    ws.on('error', () => {});
  });

  function handleHello(ws, msg, ip) {
    if (msg?.type !== 'hello') { ws.close(4002, 'expected hello'); return null; }
    const info = {
      hostname: String(msg.hostname || '').slice(0, 100),
      os: String(msg.os || '').slice(0, 100),
      username: String(msg.user || '').slice(0, 100),
    };
    let machine;
    if (msg.mode === 'unattended') {
      machine = db.prepare('SELECT * FROM machines WHERE id=? AND kind=?').get(String(msg.id || ''), 'unattended');
      const ok = machine && machine.key_hash &&
        crypto.timingSafeEqual(Buffer.from(machine.key_hash), Buffer.from(sha256(String(msg.key || ''))));
      if (!ok) {
        audit(null, 'agent.auth_failed', { target: String(msg.id || '').slice(0, 64), ip });
        send(ws, { type: 'error', fatal: true, message: 'Unknown machine or bad key. Re-install the agent.' });
        ws.close(4003, 'auth'); return null;
      }
    } else if (msg.mode === 'attended') {
      const code = String(msg.code || '');
      const sess = db.prepare('SELECT * FROM support_sessions WHERE code=?').get(code);
      if (!sess || sess.status !== 'waiting' || sess.expires_at < now()) {
        audit(null, 'join.rejected', { target: code.slice(0, 12), ip });
        send(ws, { type: 'error', fatal: true, message: 'This support code is not valid or has expired.' });
        ws.close(4003, 'code'); return null;
      }
      const id = 'a-' + randomToken(9);
      db.prepare(`INSERT INTO machines (id,name,hostname,os,username,kind,created_at) VALUES (?,?,?,?,?,'attended',?)`)
        .run(id, sess.label || info.hostname || 'Support session', info.hostname, info.os, info.username, now());
      db.prepare(`UPDATE support_sessions SET status='connected', machine_id=? WHERE code=?`).run(id, code);
      machine = db.prepare('SELECT * FROM machines WHERE id=?').get(id);
      audit(null, 'join.connected', { target: id, ip, detail: { code, hostname: info.hostname } });
    } else { ws.close(4002, 'mode'); return null; }

    // Replace any stale connection for the same machine.
    agents.get(machine.id)?.ws.close(4004, 'replaced');

    db.prepare('UPDATE machines SET hostname=?, os=?, username=?, last_seen=?, last_ip=? WHERE id=?')
      .run(info.hostname, info.os, info.username, now(), ip, machine.id);
    const agent = {
      ws, id: machine.id, kind: machine.kind, ip,
      viewers: new Map(),          // viewerId -> viewer
      consented: new Set(),        // user ids allowed during this connection
      lastFrame: null, info: null, streaming: false,
    };
    agents.set(machine.id, agent);
    send(ws, { type: 'welcome', id: machine.id, kind: machine.kind });
    return agent;
  }

  function onFrame(agent, data) {
    agent.lastFrame = data;
    for (const v of agent.viewers.values()) {
      if (v.state === 'live' && v.ws.bufferedAmount < VIEWER_BUFFER_LIMIT) v.ws.send(data, { binary: true });
    }
    send(agent.ws, { type: 'ack' });
  }

  function onAgentMessage(agent, msg) {
    if (msg.type === 'info') {
      agent.info = { width: msg.width | 0, height: msg.height | 0 };
      for (const v of agent.viewers.values()) if (v.state === 'live') send(v.ws, { type: 'info', ...agent.info });
    } else if (msg.type === 'consent') {
      const v = agent.viewers.get(msg.viewerId);
      if (!v) return;
      audit(v.user, msg.allowed ? 'session.consent_granted' : 'session.consent_denied', { target: agent.id, ip: agent.ip });
      if (msg.allowed) { agent.consented.add(v.user.id); goLive(agent, v); }
      else { send(v.ws, { type: 'status', state: 'denied' }); v.ws.close(1000, 'denied'); }
    } else if (msg.type === 'ping') {
      db.prepare('UPDATE machines SET last_seen=? WHERE id=?').run(now(), agent.id);
    }
  }

  function onAgentClose(agent) {
    if (agents.get(agent.id) !== agent) return;
    agents.delete(agent.id);
    db.prepare('UPDATE machines SET last_seen=? WHERE id=?').run(now(), agent.id);
    for (const v of agent.viewers.values()) { send(v.ws, { type: 'status', state: 'offline' }); v.ws.close(1000, 'agent offline'); }
    if (agent.kind === 'attended') {
      db.prepare(`UPDATE support_sessions SET status='ended' WHERE machine_id=?`).run(agent.id);
      audit(null, 'join.ended', { target: agent.id });
    }
  }

  function updateStreaming(agent) {
    const want = [...agent.viewers.values()].some((v) => v.state === 'live');
    if (want !== agent.streaming) { agent.streaming = want; send(agent.ws, { type: 'stream', on: want }); }
  }

  function goLive(agent, v) {
    v.state = 'live';
    send(v.ws, { type: 'status', state: 'live', control: v.control });
    if (agent.info) send(v.ws, { type: 'info', ...agent.info });
    if (agent.lastFrame && agent.streaming) v.ws.send(agent.lastFrame, { binary: true });
    updateStreaming(agent);
    send(agent.ws, { type: 'viewers', list: viewerList(agent) });
    audit(v.user, 'session.view_start', { target: agent.id, ip: v.ip });
  }

  const viewerList = (agent) => [...agent.viewers.values()].filter((v) => v.state === 'live').map((v) => v.user.username);

  // ---------------- viewers ----------------
  viewerWss.on('connection', (ws, req, user, machineId) => {
    const agent = agents.get(machineId);
    if (!agent) { send(ws, { type: 'status', state: 'offline' }); return ws.close(1000, 'offline'); }
    const v = { id: randomToken(8), ws, user, ip: clientIp(req), state: 'pending', control: false, since: now() };
    agent.viewers.set(v.id, v);

    if (agent.kind === 'attended' && !agent.consented.has(user.id)) {
      v.state = 'waiting';
      send(ws, { type: 'status', state: 'waiting-consent' });
      send(agent.ws, { type: 'request', viewerId: v.id, technician: user.username });
      audit(user, 'session.consent_requested', { target: machineId, ip: v.ip });
    } else goLive(agent, v);

    ws.on('message', (data, isBinary) => {
      if (isBinary || v.state !== 'live') return;
      let msg; try { msg = JSON.parse(data); } catch { return; }
      if (msg.type === 'control') {
        v.control = !!msg.on;
        audit(user, v.control ? 'session.control_on' : 'session.control_off', { target: machineId, ip: v.ip });
        send(ws, { type: 'status', state: 'live', control: v.control });
      } else if (msg.type === 'input' && v.control) {
        const input = sanitizeInput(msg);
        if (input) send(agent.ws, input);
      } else if (msg.type === 'refresh') {
        send(agent.ws, { type: 'keyframe' });
      } else if (msg.type === 'key-combo' && v.control && ['win', 'alttab', 'taskmgr', 'cad'].includes(msg.combo)) {
        send(agent.ws, { type: 'combo', combo: msg.combo });
        audit(user, 'session.key_combo', { target: machineId, detail: msg.combo });
      }
    });
    ws.on('close', () => {
      agent.viewers.delete(v.id);
      if (v.state === 'live') audit(user, 'session.view_end', { target: machineId, ip: v.ip, detail: { seconds: Math.round((now() - v.since) / 1000) } });
      if (v.state === 'waiting') send(agent.ws, { type: 'cancel', viewerId: v.id });
      updateStreaming(agent);
      send(agent.ws, { type: 'viewers', list: viewerList(agent) });
    });
    ws.on('error', () => {});
  });

  const clamp01 = (n) => Math.min(1, Math.max(0, Number(n) || 0));
  function sanitizeInput(m) {
    switch (m.kind) {
      case 'mm': return { type: 'input', kind: 'mm', x: clamp01(m.x), y: clamp01(m.y) };
      case 'md': case 'mu': return { type: 'input', kind: m.kind, x: clamp01(m.x), y: clamp01(m.y), b: [0, 1, 2].includes(m.b) ? m.b : 0 };
      case 'wheel': return { type: 'input', kind: 'wheel', dy: Math.max(-10, Math.min(10, Math.round(Number(m.dy) || 0))) };
      case 'kd': case 'ku':
        if (typeof m.code !== 'string' || !/^[A-Za-z0-9]{1,24}$/.test(m.code)) return null;
        return { type: 'input', kind: m.kind, code: m.code };
      case 'text':
        if (typeof m.text !== 'string' || m.text.length > 1000) return null;
        return { type: 'input', kind: 'text', text: m.text };
      default: return null;
    }
  }

  // Keepalive pings so dead TCP connections are noticed.
  setInterval(() => {
    for (const wss of [agentWss, viewerWss]) for (const ws of wss.clients) {
      if (ws.isAlive === false) { ws.terminate(); continue; }
      ws.isAlive = false; ws.ping();
    }
  }, 30000).unref();
  for (const wss of [agentWss, viewerWss]) wss.on('connection', (ws) => { ws.isAlive = true; ws.on('pong', () => { ws.isAlive = true; }); });

  return function handleUpgrade(req, socket, head) {
    const url = new URL(req.url, 'http://x');
    if (url.pathname === '/ws/agent') {
      agentWss.handleUpgrade(req, socket, head, (ws) => agentWss.emit('connection', ws, req));
    } else if (url.pathname === '/ws/view') {
      const user = authenticateUpgrade(req);
      const machineId = url.searchParams.get('machine') || '';
      if (!user) { socket.write('HTTP/1.1 401 Unauthorized\r\n\r\n'); return socket.destroy(); }
      viewerWss.handleUpgrade(req, socket, head, (ws) => viewerWss.emit('connection', ws, req, user, machineId));
    } else socket.destroy();
  };
}

/** Disconnect an agent (e.g. when the machine is deleted). */
export function kickAgent(id, uninstall = false) {
  const a = agents.get(id);
  if (!a) return;
  if (uninstall) send(a.ws, { type: 'uninstall' });
  a.ws.close(4005, 'removed');
}

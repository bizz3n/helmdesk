// Remora technician dashboard
const $ = (s, el = document) => el.querySelector(s);
const $$ = (s, el = document) => [...el.querySelectorAll(s)];
const esc = (s) => String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const fmtTime = (t) => (t ? new Date(t).toLocaleString() : '—');
function ago(t) {
  if (!t) return 'never';
  const s = Math.round((Date.now() - t) / 1000);
  if (s < 60) return 'just now';
  if (s < 3600) return `${Math.round(s / 60)} min ago`;
  if (s < 86400) return `${Math.round(s / 3600)} h ago`;
  return `${Math.round(s / 86400)} d ago`;
}
const osIcon = (os = '') => (/win/i.test(os) ? 'Windows' : /mac|darwin/i.test(os) ? 'macOS' : /linux/i.test(os) ? 'Linux' : os || '—');

async function api(method, url, body) {
  const res = await fetch(url, {
    method, credentials: 'same-origin',
    headers: body ? { 'Content-Type': 'application/json' } : {},
    body: body ? JSON.stringify(body) : undefined,
  });
  const data = await res.json().catch(() => ({}));
  if (res.status === 401 && !url.startsWith('/api/login') && !url.startsWith('/api/mfa')) { boot(); }
  if (!res.ok) throw new Error(data.error || `Request failed (${res.status})`);
  return data;
}

// ---------- tiny dialog helper ----------
function dialog({ title, html = '', fields = [], ok = 'OK', danger = false }) {
  const dlg = $('#dlg'), form = $('#dlg-form');
  form.innerHTML = `<h2>${esc(title)}</h2>${html}${fields.map((f) =>
    `<label>${esc(f.label)}<input name="${f.name}" type="${f.type || 'text'}" value="${esc(f.value || '')}" ${f.required ? 'required' : ''} ${f.minlength ? `minlength="${f.minlength}"` : ''}></label>`).join('')}
    <div class="row end"><button value="cancel" formnovalidate class="ghost">Cancel</button><button value="ok" class="${danger ? 'danger' : 'primary'}">${esc(ok)}</button></div>`;
  dlg.showModal();
  return new Promise((resolve) => {
    dlg.onclose = () => resolve(dlg.returnValue === 'ok' ? Object.fromEntries(new FormData(form)) : null);
  });
}
function toast(msg, isErr = false) {
  const t = document.createElement('div');
  t.className = 'toast' + (isErr ? ' err' : ''); t.textContent = msg;
  document.body.append(t); setTimeout(() => t.remove(), 3500);
}
const guard = (fn) => async (...a) => { try { await fn(...a); } catch (e) { toast(e.message, true); } };

// ---------- views ----------
let me = null;
function show(view) {
  $$('body > section').forEach((s) => s.classList.toggle('hidden', s.id !== view));
}
async function boot() {
  const r = await api('GET', '/api/me');
  document.title = r.brand; $$('.brand-name').forEach((e) => (e.textContent = r.brand));
  me = r.user;
  if (!me) return show('v-login');
  if (r.mfa === 'setup') return startMfaSetup();
  if (r.mfa === 'verify') { show('v-mfa-verify'); return $('#f-mfa-verify input').focus(); }
  $('#me-name').textContent = `${me.username} (${me.role})`;
  $$('[data-admin]').forEach((e) => e.classList.toggle('hidden', me.role !== 'admin'));
  show('v-app');
  openTab(location.hash.slice(1) || 'machines');
}

function formHandler(form, fn) {
  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    const err = $('[data-err]', form); if (err) err.textContent = '';
    const btn = $('button.primary', form); if (btn) btn.disabled = true;
    try { await fn(Object.fromEntries(new FormData(form)), form); }
    catch (ex) { if (err) err.textContent = ex.message; else toast(ex.message, true); }
    finally { if (btn) btn.disabled = false; }
  });
}

formHandler($('#f-login'), async (d) => {
  const r = await api('POST', '/api/login', d);
  $('#f-login').reset();
  if (r.next === 'mfa-setup') startMfaSetup(); else { show('v-mfa-verify'); $('#f-mfa-verify input').focus(); }
});
async function startMfaSetup() {
  show('v-mfa-setup');
  const r = await api('POST', '/api/mfa/setup');
  $('#mfa-qr').src = r.qr; $('#mfa-secret').textContent = r.secret.match(/.{1,4}/g).join(' ');
}
formHandler($('#f-mfa-setup'), async (d, f) => { await api('POST', '/api/mfa/verify', d); f.reset(); boot(); });
formHandler($('#f-mfa-verify'), async (d, f) => { await api('POST', '/api/mfa/verify', d); f.reset(); boot(); });
$$('[data-logout]').forEach((b) => b.addEventListener('click', async () => { await api('POST', '/api/logout'); boot(); }));
$('#btn-password').addEventListener('click', guard(async () => {
  const d = await dialog({ title: 'Change password', ok: 'Change', fields: [
    { name: 'current', label: 'Current password', type: 'password', required: true },
    { name: 'next', label: 'New password (10+ characters)', type: 'password', required: true, minlength: 10 }] });
  if (d) { await api('POST', '/api/me/password', d); toast('Password changed'); }
}));

// ---------- tabs ----------
let refreshTimer = null;
const loaders = { machines: loadMachines, support: loadSessions, installers: loadInstallers, users: loadUsers, audit: () => loadAudit(true) };
function openTab(name) {
  if (!loaders[name]) name = 'machines';
  $$('#tabs button').forEach((b) => b.classList.toggle('active', b.dataset.tab === name));
  $$('.tab').forEach((t) => t.classList.toggle('hidden', t.id !== `t-${name}`));
  history.replaceState(null, '', `#${name}`);
  clearInterval(refreshTimer);
  guard(loaders[name])();
  if (name === 'machines' || name === 'support') refreshTimer = setInterval(guard(loaders[name]), 4000);
}
$('#tabs').addEventListener('click', (e) => { if (e.target.dataset.tab) openTab(e.target.dataset.tab); });

// ---------- machines ----------
let machines = [];
async function loadMachines() {
  machines = await api('GET', '/api/machines');
  renderMachines();
}
function renderMachines() {
  const q = $('#m-filter').value.toLowerCase(), onlineOnly = $('#m-online').checked;
  const list = machines.filter((m) => (!onlineOnly || m.online) &&
    [m.name, m.group, m.user, m.os, m.hostname].join(' ').toLowerCase().includes(q));
  $('#m-empty').classList.toggle('hidden', machines.length > 0);
  $('#m-rows').innerHTML = list.map((m) => `
    <tr data-id="${esc(m.id)}">
      <td><span class="dot ${m.online ? 'on' : ''}" title="${m.online ? 'Online' : 'Offline'}"></span></td>
      <td><b>${esc(m.name)}</b>${m.kind === 'attended' ? ` <span class="pill amber">Support code ${esc(m.code || '')}</span>` : ''}<div class="small muted">${esc(m.hostname || '')}</div></td>
      <td>${esc(m.group || '')}</td>
      <td title="${esc(m.os)}">${esc(osIcon(m.os))}</td>
      <td>${esc(m.user || '')}</td>
      <td>${m.online ? 'Online now' : esc(ago(m.lastSeen))}</td>
      <td class="actions">
        <button class="primary" data-act="connect" ${m.online ? '' : 'disabled'}>Connect</button>
        ${m.kind === 'unattended' ? '<button class="ghost" data-act="edit">Edit</button>' : ''}
        ${me.role === 'admin' && m.kind === 'unattended' ? '<button class="ghost danger-text" data-act="delete">Remove</button>' : ''}
      </td>
    </tr>`).join('');
}
$('#m-filter').addEventListener('input', renderMachines);
$('#m-online').addEventListener('change', renderMachines);
$('#m-rows').addEventListener('click', guard(async (e) => {
  const act = e.target.dataset.act; if (!act) return;
  const m = machines.find((x) => x.id === e.target.closest('tr').dataset.id);
  if (act === 'connect') openViewer(m);
  if (act === 'edit') {
    const d = await dialog({ title: 'Edit computer', ok: 'Save', fields: [{ name: 'name', label: 'Name', value: m.name, required: true }, { name: 'group', label: 'Group', value: m.group }] });
    if (d) { await api('PATCH', `/api/machines/${m.id}`, d); loadMachines(); }
  }
  if (act === 'delete') {
    const d = await dialog({ title: `Remove ${m.name}?`, danger: true, ok: 'Remove',
      html: `<p>The computer will disappear from the list and its key stops working.</p><label class="chk"><input type="checkbox" name="uninstall" value="1" checked> Also uninstall the agent if it's online</label>` });
    if (d) { await api('DELETE', `/api/machines/${m.id}${d.uninstall ? '?uninstall=1' : ''}`); loadMachines(); }
  }
}));

// ---------- support sessions ----------
async function loadSessions() {
  const rows = await api('GET', '/api/sessions');
  $('#s-rows').innerHTML = rows.map((s) => `<tr><td class="code">${esc(s.code)}</td><td>${esc(s.label)}</td><td>${esc(s.createdBy)}</td>
    <td>${new Date(s.expiresAt).toLocaleTimeString()}</td><td class="actions"><button class="ghost" data-copy="${esc(location.origin)}/join?code=${esc(s.code)}">Copy link</button><button class="ghost danger-text" data-cancel="${esc(s.code)}">Cancel</button></td></tr>`).join('')
    || '<tr><td colspan="5" class="muted">No codes waiting.</td></tr>';
}
formHandler($('#f-session'), async (d, f) => {
  const r = await api('POST', '/api/sessions', d); f.reset();
  const box = $('#new-code');
  box.classList.remove('hidden');
  box.innerHTML = `<div class="big-code">${esc(r.code)}</div>
    <p>Give the client this code, or send them the link. It works once and expires in 30 minutes.</p>
    <div class="row"><input readonly value="${esc(r.joinUrl)}"><button class="ghost" data-copy="${esc(r.joinUrl)}">Copy link</button></div>`;
  loadSessions();
});
document.addEventListener('click', async (e) => {
  const c = e.target.dataset?.copy;
  if (c) { await navigator.clipboard.writeText(c).catch(() => {}); toast('Copied'); }
});
$('#s-rows').addEventListener('click', guard(async (e) => {
  if (e.target.dataset.cancel) { await api('DELETE', `/api/sessions/${e.target.dataset.cancel}`); loadSessions(); }
}));

// ---------- installers ----------
const TARGET_NAMES = {
  'windows-amd64': 'Windows (64-bit)', 'windows-arm64': 'Windows on ARM', 'darwin-arm64': 'macOS (Apple silicon)',
  'darwin-amd64': 'macOS (Intel)', 'linux-amd64': 'Linux (x86-64)', 'linux-arm64': 'Linux (ARM64)',
};
async function loadInstallers() {
  const rows = await api('GET', '/api/installers');
  $('#i-rows').innerHTML = rows.map((t) => `<tr><td>${esc(t.group) || '<span class="muted">none</span>'}</td><td>${t.usesLeft}</td><td>${fmtTime(t.expiresAt)}</td><td>${esc(t.createdBy)}</td>
    <td class="actions"><button class="ghost danger-text" data-revoke="${t.id}">Revoke</button></td></tr>`).join('')
    || '<tr><td colspan="5" class="muted">No active installer links.</td></tr>';
}
formHandler($('#f-installer'), async (d) => {
  const r = await api('POST', '/api/installers', { group: d.group, uses: Number(d.uses), days: Number(d.days) });
  const box = $('#new-installer');
  box.classList.remove('hidden');
  const items = Object.entries(r.links).map(([t, url]) => {
    const win = t.startsWith('windows');
    const cmd = `curl -fsSLo remora-agent "${url}" && chmod +x remora-agent && sudo ./remora-agent install --server "${r.server}" --token "${r.token}" && rm remora-agent`;
    return `<div class="dl"><b>${esc(TARGET_NAMES[t] || t)}</b>
      ${win ? `<p class="small">Download and run on the computer (it asks for admin rights once):</p><a class="button primary" href="${esc(url)}">Download installer</a>`
            : `<p class="small">Run in a terminal on the computer:</p><div class="row"><input readonly value="${esc(cmd)}"><button class="ghost" data-copy="${esc(cmd)}">Copy</button></div>`}</div>`;
  }).join('') || '<p class="err">No agent builds found on the server. See README: build the agents into agent/dist.</p>';
  box.innerHTML = `<p>This installer link works for <b>${r.uses}</b> computer(s) until <b>${fmtTime(r.expiresAt)}</b>. Treat it like a password: anyone with it can add a computer to your dashboard.</p>${items}`;
  loadInstallers();
});
$('#i-rows').addEventListener('click', guard(async (e) => {
  if (e.target.dataset.revoke) { await api('DELETE', `/api/installers/${e.target.dataset.revoke}`); loadInstallers(); }
}));

// ---------- users ----------
let users = [];
async function loadUsers() {
  users = await api('GET', '/api/users');
  $('#u-rows').innerHTML = users.map((u) => `<tr data-id="${u.id}"><td><b>${esc(u.username)}</b></td>
    <td><select data-act="role" ${u.id === me.id ? 'disabled' : ''}><option value="technician" ${u.role === 'technician' ? 'selected' : ''}>Technician</option><option value="admin" ${u.role === 'admin' ? 'selected' : ''}>Admin</option></select></td>
    <td>${u.totpEnabled ? '<span class="pill green">On</span>' : '<span class="pill amber">Not set up</span>'}</td>
    <td>${u.disabled ? '<span class="pill red">Disabled</span>' : 'Active'}</td>
    <td class="actions">${u.id === me.id ? '<span class="muted small">you</span>' : `
      <button class="ghost" data-act="pw">Reset password</button>
      <button class="ghost" data-act="mfa">Reset 2FA</button>
      <button class="ghost" data-act="toggle">${u.disabled ? 'Enable' : 'Disable'}</button>
      <button class="ghost danger-text" data-act="del">Delete</button>`}</td></tr>`).join('');
}
formHandler($('#f-user'), async (d, f) => { await api('POST', '/api/users', d); f.reset(); toast('User added. They set up 2FA at first sign in.'); loadUsers(); });
$('#u-rows').addEventListener('change', guard(async (e) => {
  if (e.target.dataset.act === 'role') { await api('PATCH', `/api/users/${e.target.closest('tr').dataset.id}`, { role: e.target.value }); loadUsers(); }
}));
$('#u-rows').addEventListener('click', guard(async (e) => {
  const act = e.target.dataset.act; if (!act || act === 'role') return;
  const u = users.find((x) => x.id === Number(e.target.closest('tr').dataset.id));
  if (act === 'pw') {
    const d = await dialog({ title: `Reset password for ${u.username}`, ok: 'Reset', fields: [{ name: 'password', label: 'New password (10+ characters)', type: 'password', required: true, minlength: 10 }] });
    if (d) await api('PATCH', `/api/users/${u.id}`, d);
  }
  if (act === 'mfa' && await dialog({ title: `Reset 2FA for ${u.username}?`, html: '<p>They will be signed out and must set up 2FA again at next sign in.</p>', ok: 'Reset 2FA', danger: true }))
    await api('PATCH', `/api/users/${u.id}`, { resetMfa: true });
  if (act === 'toggle') await api('PATCH', `/api/users/${u.id}`, { disabled: !u.disabled });
  if (act === 'del' && await dialog({ title: `Delete ${u.username}?`, ok: 'Delete', danger: true })) await api('DELETE', `/api/users/${u.id}`);
  loadUsers();
}));

// ---------- audit ----------
let auditRows = [];
async function loadAudit(reset) {
  const before = !reset && auditRows.length ? auditRows.at(-1).id : '';
  const rows = await api('GET', `/api/audit?q=${encodeURIComponent($('#a-filter').value)}&before=${before}`);
  auditRows = reset ? rows : auditRows.concat(rows);
  $('#a-rows').innerHTML = auditRows.map((a) => `<tr class="${/fail|denied|rate|reject/.test(a.action) ? 'warn' : ''}"><td>${fmtTime(a.ts)}</td><td>${esc(a.username || '')}</td><td><code>${esc(a.action)}</code></td>
    <td>${esc(a.target || '')}</td><td>${esc(a.ip || '')}</td><td class="small">${esc(a.detail || '')}</td></tr>`).join('');
  $('#a-more').classList.toggle('hidden', rows.length < 200);
}
let auditDebounce;
$('#a-filter').addEventListener('input', () => { clearTimeout(auditDebounce); auditDebounce = setTimeout(guard(() => loadAudit(true)), 300); });
$('#a-more').addEventListener('click', guard(() => loadAudit(false)));

// ---------- remote viewer ----------
let vw = null;
function openViewer(m) {
  show('v-viewer');
  clearInterval(refreshTimer);
  $('#vw-title').textContent = m.name;
  $('#vw-control').checked = false;
  const canvas = $('#vw-canvas'), ctx = canvas.getContext('2d');
  const proto = location.protocol === 'https:' ? 'wss' : 'ws';
  const ws = new WebSocket(`${proto}://${location.host}/ws/view?machine=${encodeURIComponent(m.id)}`);
  ws.binaryType = 'blob';
  vw = { ws, m, control: false, fit: true, pending: null };
  setStatus('Connecting…');

  let drawing = false, nextBlob = null;
  async function draw(blob) {
    if (drawing) { nextBlob = blob; return; }
    drawing = true;
    try {
      const bmp = await createImageBitmap(blob);
      if (canvas.width !== bmp.width || canvas.height !== bmp.height) { canvas.width = bmp.width; canvas.height = bmp.height; layout(); }
      ctx.drawImage(bmp, 0, 0); bmp.close();
      $('#vw-msg').textContent = '';
    } catch {}
    drawing = false;
    if (nextBlob) { const b = nextBlob; nextBlob = null; draw(b); }
  }
  ws.onmessage = (e) => {
    if (typeof e.data !== 'string') return draw(e.data);
    const msg = JSON.parse(e.data);
    if (msg.type === 'status') {
      if (msg.state === 'waiting-consent') { setStatus('Waiting for client', 'amber'); $('#vw-msg').textContent = 'Waiting for the client to click Allow on their screen…'; }
      if (msg.state === 'live') { vw.control = !!msg.control; $('#vw-control').checked = vw.control; setStatus(vw.control ? 'Controlling' : 'Viewing', 'green'); }
      if (msg.state === 'denied') { setStatus('Declined', 'red'); $('#vw-msg').textContent = 'The client declined the connection.'; }
      if (msg.state === 'offline') { setStatus('Offline', 'red'); $('#vw-msg').textContent = 'The computer went offline.'; }
    }
  };
  ws.onclose = () => { if (vw?.ws === ws && !/Declined|Offline/.test($('#vw-status').textContent)) { setStatus('Disconnected', 'red'); } };
  $('#vw-stage').focus();
}
function setStatus(text, color = '') { const s = $('#vw-status'); s.textContent = text; s.className = `pill ${color}`; }
function closeViewer() {
  if (vw) { vw.ws.close(); vw = null; }
  if (document.fullscreenElement) document.exitFullscreen();
  show('v-app'); openTab('machines');
}
function layout() {
  const c = $('#vw-canvas');
  c.classList.toggle('fit', !!vw?.fit);
}
const vsend = (o) => vw?.ws.readyState === 1 && vw.ws.send(JSON.stringify(o));
$('#vw-close').addEventListener('click', closeViewer);
$('#vw-fit').addEventListener('click', () => { if (vw) { vw.fit = !vw.fit; $('#vw-fit').textContent = vw.fit ? 'Fit' : 'Actual size'; layout(); } });
$('#vw-full').addEventListener('click', () => $('#v-viewer').requestFullscreen?.());
$('#vw-control').addEventListener('change', (e) => { vsend({ type: 'control', on: e.target.checked }); $('#vw-stage').focus(); });
$('#vw-combo').addEventListener('change', (e) => { if (e.target.value) vsend({ type: 'key-combo', combo: e.target.value }); e.target.value = ''; $('#vw-stage').focus(); });
$('#vw-paste').addEventListener('click', guard(async () => {
  const text = await navigator.clipboard.readText();
  if (text) vsend({ type: 'input', kind: 'text', text: text.slice(0, 1000) });
  $('#vw-stage').focus();
}));

const canvasEl = $('#vw-canvas');
function pos(e) {
  const r = canvasEl.getBoundingClientRect();
  return { x: (e.clientX - r.left) / r.width, y: (e.clientY - r.top) / r.height };
}
let moveQueued = null;
canvasEl.addEventListener('mousemove', (e) => {
  if (!vw?.control) return;
  const first = !moveQueued; moveQueued = pos(e);
  if (first) requestAnimationFrame(() => { vsend({ type: 'input', kind: 'mm', ...moveQueued }); moveQueued = null; });
});
canvasEl.addEventListener('mousedown', (e) => { if (vw?.control) { e.preventDefault(); $('#vw-stage').focus(); vsend({ type: 'input', kind: 'md', b: e.button, ...pos(e) }); } });
canvasEl.addEventListener('mouseup', (e) => { if (vw?.control) { e.preventDefault(); vsend({ type: 'input', kind: 'mu', b: e.button, ...pos(e) }); } });
canvasEl.addEventListener('contextmenu', (e) => { if (vw?.control) e.preventDefault(); });
canvasEl.addEventListener('wheel', (e) => { if (vw?.control) { e.preventDefault(); vsend({ type: 'input', kind: 'wheel', dy: Math.sign(e.deltaY) * Math.max(1, Math.round(Math.abs(e.deltaY) / 100)) }); } }, { passive: false });
const stage = $('#vw-stage');
stage.addEventListener('keydown', (e) => { if (vw?.control && e.code) { e.preventDefault(); vsend({ type: 'input', kind: 'kd', code: e.code }); } });
stage.addEventListener('keyup', (e) => { if (vw?.control && e.code) { e.preventDefault(); vsend({ type: 'input', kind: 'ku', code: e.code }); } });

boot().catch((e) => toast(e.message, true));

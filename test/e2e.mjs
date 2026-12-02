// End-to-end test on Linux: server + real agent on a virtual X11 display (Xvfb).
// Proves login + 2FA, installer download + enrollment, live screen view, real mouse and
// keyboard injection, attended consent (deny and allow), and the audit log.
//
// Run as root (the installer writes /opt/remora and /etc/remora):
//   node test/e2e.mjs [screenshot-dir]
import { spawn, execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { createRequire } from 'node:module';
const { chromium } = createRequire(import.meta.url)('playwright');
import { totpAt } from '../server/src/auth.js';

const ROOT = path.resolve(import.meta.dirname, '..');
const SHOTS = process.argv[2] || path.join(os.tmpdir(), 'remora-shots');
const PORT = 18080, BASE = `http://localhost:${PORT}`, DISPLAY = ':99';
const ADMIN_PW = 'correct-horse-battery';
fs.mkdirSync(SHOTS, { recursive: true });
const procs = [];
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const step = (s) => console.log(`\n▶ ${s}`);
function run(cmd, args, opts = {}) {
  const p = spawn(cmd, args, { stdio: ['ignore', 'pipe', 'pipe'], ...opts });
  p.stdout.on('data', (d) => process.env.VERBOSE && process.stdout.write(`[${path.basename(cmd)}] ${d}`));
  p.stderr.on('data', (d) => process.env.VERBOSE && process.stdout.write(`[${path.basename(cmd)}] ${d}`));
  procs.push(p); return p;
}
async function waitFor(fn, what, ms = 15000) {
  const t = Date.now();
  while (Date.now() - t < ms) { try { const v = await fn(); if (v) return v; } catch {} await sleep(200); }
  throw new Error(`timed out waiting for ${what}`);
}
const ok = (cond, msg) => { if (!cond) throw new Error('FAILED: ' + msg); console.log('  ✓ ' + msg); };

let browser, target;
try {
  step('Start virtual display, a target app on it, and the server');
  run('Xvfb', [DISPLAY, '-screen', '0', '1280x800x24', '-nolisten', 'tcp']);
  await sleep(800);
  // The "client desktop": a browser window on the virtual display with a text box.
  target = await chromium.launch({ headless: false, env: { ...process.env, DISPLAY }, args: ['--window-position=0,0', '--window-size=1280,800', '--no-first-run'] });
  const tpage = await target.newPage({ viewport: null });
  await tpage.setContent(`<body style="font:24px sans-serif;background:#f3efe2;margin:0;padding:40px">
    <h1>Client desktop (Xvfb)</h1><p>Clicks: <b id=c>0</b></p>
    <textarea id=t style="width:600px;height:120px;font-size:24px"></textarea>
    <script>document.addEventListener('mousedown',()=>c.textContent=+c.textContent+1)</script></body>`);

  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'hd-data-'));
  run('node', ['--no-warnings', 'src/index.js'], { cwd: path.join(ROOT, 'server'),
    env: { ...process.env, PORT, DATA_DIR: dataDir, ADMIN_PASSWORD: ADMIN_PW, AGENT_DIR: path.join(ROOT, 'agent/dist') } });
  await waitFor(() => fetch(BASE + '/api/me').then((r) => r.ok), 'server');

  browser = await chromium.launch();
  const ctx = await browser.newContext({ viewport: { width: 1360, height: 860 } });
  const page = await ctx.newPage();
  page.on('pageerror', (e) => console.log('  page error:', e.message));

  step('Sign in and enroll 2FA');
  await page.goto(BASE);
  await page.screenshot({ path: `${SHOTS}/01-login.png` });
  await page.fill('#f-login [name=username]', 'admin');
  await page.fill('#f-login [name=password]', ADMIN_PW);
  await page.click('#f-login button.primary');
  await page.waitForSelector('#mfa-secret:not(:empty)');
  await page.screenshot({ path: `${SHOTS}/02-2fa-setup.png` });
  const secret = (await page.textContent('#mfa-secret')).replace(/\s/g, '');
  await page.fill('#f-mfa-setup [name=code]', totpAt(secret, Math.floor(Date.now() / 30000)));
  await page.click('#f-mfa-setup button.primary');
  await page.waitForSelector('#v-app:not(.hidden)');
  ok(true, 'signed in with password + TOTP');

  step('Create an installer and install the agent');
  await page.click('[data-tab=installers]');
  await page.fill('#f-installer [name=group]', 'Acme Corp');
  await page.click('#f-installer button.primary');
  await page.waitForSelector('#new-installer:not(.hidden) .dl');
  await page.screenshot({ path: `${SHOTS}/03-installer.png`, fullPage: true });
  const cmd = await page.locator('#new-installer input[readonly]').first().inputValue();
  const url = cmd.match(/curl -fsSLo remora-agent "([^"]+)"/)[1];
  const token = cmd.match(/--token "([^"]+)"/)[1];
  const bin = path.join(os.tmpdir(), 'remora-agent-dl');
  fs.writeFileSync(bin, Buffer.from(await (await fetch(url)).arrayBuffer()), { mode: 0o755 });
  console.log(execFileSync(bin, ['install', '--server', BASE, '--token', token, '--insecure']).toString().trim());
  ok(fs.existsSync('/etc/remora/agent.json') && fs.existsSync('/etc/xdg/autostart/remora-agent.desktop'), 'installed config + autostart entry');
  const reuse = await fetch(BASE + '/api/agent/enroll', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ token, hostname: 'x' }) });
  ok(reuse.status === 403, 'single-use install token cannot be reused');
  run('/opt/remora/remora-agent', ['run', '--insecure'], { env: { ...process.env, DISPLAY, HOME: fs.mkdtempSync(path.join(os.tmpdir(), 'hd-home-')) } });

  step('See the computer online and connect');
  await page.click('[data-tab=machines]');
  await page.waitForSelector('#m-rows .dot.on');
  await page.screenshot({ path: `${SHOTS}/04-computers.png` });
  ok(true, 'machine shows online in Acme Corp');
  await page.click('#m-rows button[data-act=connect]');
  await waitFor(() => page.evaluate(() => document.querySelector('#vw-canvas').width > 100), 'first frame');
  await sleep(800);
  await page.screenshot({ path: `${SHOTS}/05-viewer.png` });
  ok(true, 'live screen received from real X11 capture');

  step('Control: click into the text box and type');
  await page.check('#vw-control');
  await waitFor(async () => (await page.textContent('#vw-status')) === 'Controlling', 'control on');
  const box = await tpage.evaluate(() => {
    const r = document.querySelector('#t').getBoundingClientRect();
    return { x: window.screenX + r.x + 40, y: window.screenY + (window.outerHeight - window.innerHeight) + r.y + 30 };
  });
  const cb = await page.locator('#vw-canvas').boundingBox();
  await page.mouse.click(cb.x + (box.x / 1280) * cb.width, cb.y + (box.y / 800) * cb.height);
  // (keyboard.type doesn't hold Shift for capitals, so press Shift explicitly like a person would)
  await page.keyboard.press('Shift+KeyH');
  await page.keyboard.type('ello from remora');
  await page.keyboard.press('Shift+Digit1');
  await page.keyboard.press('Enter');
  await page.keyboard.type('line 2');
  await waitFor(async () => (await tpage.inputValue('#t')).includes('line 2'), 'typed text', 8000);
  const typed = await tpage.inputValue('#t');
  ok(typed === 'Hello from remora!\nline 2', `text arrived on the client exactly: ${JSON.stringify(typed)}`);
  ok(Number(await tpage.textContent('#c')) >= 1, 'mouse click arrived on the client');
  await sleep(700);
  await page.screenshot({ path: `${SHOTS}/06-viewer-control.png` });
  await page.click('#vw-close');

  step('Attended session: client denies, then allows');
  await page.click('[data-tab=support]');
  await page.fill('#f-session [name=label]', 'Jane at Acme, ticket 4411');
  await page.click('#f-session button.primary');
  const code1 = (await page.textContent('.big-code')).trim();
  await page.screenshot({ path: `${SHOTS}/07-support-code.png` });

  const join = await ctx.newPage();
  await join.goto(`${BASE}/join?code=${code1}`);
  await join.waitForSelector('#next:not(.hidden)');
  await join.screenshot({ path: `${SHOTS}/08-client-join.png` });
  await join.close();

  const agentBin = path.join(ROOT, 'agent/dist/remora-agent-linux-amd64');
  // No dialog tool and no terminal: the prompt cannot be answered, so it counts as Deny.
  run(agentBin, ['--server', BASE, '--code', code1, '--demo', '--insecure']);
  await page.click('[data-tab=machines]');
  await page.waitForSelector('#m-rows .pill.amber');
  await page.locator('#m-rows tr', { hasText: 'Jane at Acme' }).locator('button[data-act=connect]').click();
  await waitFor(async () => (await page.textContent('#vw-status')) === 'Declined', 'decline');
  ok(true, 'client declined: technician sees nothing');
  await page.screenshot({ path: `${SHOTS}/09-declined.png` });
  await page.click('#vw-close');

  await page.click('[data-tab=support]');
  await page.click('#f-session button.primary');
  const code2 = await waitFor(async () => { const c = (await page.textContent('.big-code')).trim(); return c !== code1 && c; }, 'new code');
  run(agentBin, ['--server', BASE, '--code', code2, '--demo', '--insecure', '--yes']);
  await page.click('[data-tab=machines]');
  await page.waitForSelector(`#m-rows .pill.amber:has-text("${code2}")`);
  await page.locator('#m-rows tr', { hasText: code2 }).locator('button[data-act=connect]').click();
  await waitFor(async () => (await page.textContent('#vw-status')) === 'Viewing', 'live after consent');
  await waitFor(() => page.evaluate(() => document.querySelector('#vw-canvas').width > 100), 'attended frame');
  ok(true, 'client allowed: live view');
  await page.click('#vw-close');

  const reused = spawn(agentBin, ['--server', BASE, '--code', code2, '--demo', '--insecure', '--yes']);
  const code = await new Promise((r) => reused.on('exit', r));
  ok(code === 0, 'a support code only works once (second agent rejected and exited)');

  step('Audit log');
  await page.click('[data-tab=audit]');
  await page.waitForSelector('#a-rows tr');
  await page.screenshot({ path: `${SHOTS}/10-audit.png` });
  const actions = await page.$$eval('#a-rows code', (els) => els.map((e) => e.textContent));
  for (const a of ['mfa.enrolled', 'installer.created', 'agent.enrolled', 'session.view_start', 'session.control_on', 'session.consent_denied', 'session.consent_granted', 'join.rejected'])
    ok(actions.includes(a), `audit has ${a}`);

  console.log(`\nALL PASSED. Screenshots in ${SHOTS}`);
} catch (e) {
  console.error('\n' + e.stack);
  try { const p = browser.contexts()[0].pages()[0]; await p.screenshot({ path: `${SHOTS}/FAILED.png` }); console.error('status:', await p.textContent('#vw-status'), '| msg:', await p.textContent('#vw-msg')); } catch {}
  process.exitCode = 1;
} finally {
  await browser?.close(); await target?.close();
  for (const p of procs) p.kill();
  try { execFileSync('/opt/remora/remora-agent', ['uninstall']); } catch {}
  setTimeout(() => process.exit(), 300);
}

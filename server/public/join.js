const $ = (s) => document.querySelector(s);
const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

function detect() {
  const ua = navigator.userAgent, plat = navigator.userAgentData?.platform || navigator.platform || '';
  if (/win/i.test(plat) || /Windows/.test(ua)) return 'windows';
  if (/mac/i.test(plat) || /Mac OS X/.test(ua)) return 'darwin';
  if (/linux/i.test(plat) || /Linux/.test(ua)) return 'linux';
  return '';
}
const arm = /arm|aarch64/i.test(navigator.userAgent);

async function go(code) {
  $('#err').textContent = '';
  const res = await fetch(`/api/join/${encodeURIComponent(code)}`);
  const data = await res.json().catch(() => ({}));
  if (!res.ok) { $('#err').textContent = data.error || 'Something went wrong.'; return; }
  const os = detect(), avail = data.platforms;
  const pick = (o) => avail.find((t) => t === `${o}-${arm ? 'arm64' : 'amd64'}`) || avail.find((t) => t.startsWith(o));
  const mine = pick(os);
  const url = (t) => `${location.origin}/dl/join/${encodeURIComponent(code)}/${t}`;
  const command = (t) => `cd /tmp && curl -fsSLo remora-support "${url(t)}" && chmod +x remora-support && ./remora-support --server "${data.server}" --code ${code}`;
  let html = '';
  if (mine?.startsWith('windows')) {
    html = `<ol class="steps"><li>Click <b>Download</b> below.</li><li>Open the downloaded file. If Windows asks, choose <b>Run</b>.</li><li>Click <b>Allow</b> when asked if the technician may connect.</li></ol>
      <a class="button primary" href="${esc(url(mine))}">Download</a>`;
  } else if (mine) {
    const cmd = command(mine);
    html = `<ol class="steps"><li>Open the <b>Terminal</b> app.</li><li>Paste this command and press Enter:</li></ol><pre>${esc(cmd)}</pre>
      <button class="ghost" id="copy">Copy command</button>
      <p class="small">Then click <b>Allow</b> when asked if the technician may connect.${os === 'darwin' ? ' macOS will also ask you to allow Screen Recording and Accessibility for the app.' : ''}</p>`;
  }
  const others = avail.filter((t) => t !== mine).map((t) => `<a href="${esc(url(t))}">${esc(t)}</a>`).join(' · ');
  if (!mine) html = '<p>Choose your system:</p>';
  if (others) html += `<p class="small muted">Other systems: ${others}</p>`;
  if (!avail.length) html = '<p class="err">The support app is not available on this server yet. Please tell your technician.</p>';
  $('#dl').innerHTML = html;
  $('#copy')?.addEventListener('click', () => navigator.clipboard.writeText(command(mine)));
  $('#f-code').classList.add('hidden'); $('#next').classList.remove('hidden');
}

$('#f-code').addEventListener('submit', (e) => { e.preventDefault(); go(new FormData(e.target).get('code').trim()); });
const pre = new URLSearchParams(location.search).get('code');
if (pre && /^\d{6}$/.test(pre)) { $('#f-code [name=code]').value = pre; go(pre); }

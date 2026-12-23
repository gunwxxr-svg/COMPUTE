const $ = (id) => document.getElementById(id);
const STORAGE_KEY = 'deamon_token';
let token = localStorage.getItem(STORAGE_KEY) || '';
let activeTab = 'agents';
let drivePath = '';
let pollTimer = null;

if ('serviceWorker' in navigator) {
  navigator.serviceWorker.register('/app/sw.js').catch(() => {});
}

async function api(path, opts = {}) {
  const headers = Object.assign({}, opts.headers || {}, { 'X-Demon-Token': token });
  if (opts.body && !headers['Content-Type']) headers['Content-Type'] = 'application/json';
  const res = await fetch(path, Object.assign({}, opts, { headers }));
  if (res.status === 401 || res.status === 429) {
    lockApp('Session rejected (' + res.status + '). Check DEMON_TOKEN.');
    throw new Error('Unauthorized');
  }
  return res.json();
}

function fmtBytes(b) {
  if (!b) return '0 B';
  const u = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (b >= 1024 && i < u.length - 1) { b /= 1024; i++; }
  return b.toFixed(i >= 2 ? 1 : 0) + ' ' + u[i];
}

function esc(s) {
  return String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}

function lockApp(msg) {
  token = '';
  localStorage.removeItem(STORAGE_KEY);
  $('authCard').classList.remove('hidden');
  $('appBody').classList.add('hidden');
  $('tabBar').classList.add('hidden');
  $('connPill').textContent = 'Locked';
  $('connPill').className = 'pill bad';
  if (msg) $('authErr').textContent = msg;
}

async function unlockApp(candidate) {
  token = (candidate || '').trim();
  if (!token) return;
  $('authErr').textContent = 'Verifying...';
  try {
    const res = await api('/api/demon/cluster/status');
    localStorage.setItem(STORAGE_KEY, token);
    $('authCard').classList.add('hidden');
    $('appBody').classList.remove('hidden');
    $('tabBar').classList.remove('hidden');
    $('connPill').textContent = res.vm1?.version || 'Online';
    $('connPill').className = 'pill ok';
    $('authErr').textContent = '';
    refreshAll();
  } catch (e) {
    lockApp('Invalid token or unreachable VM-1.');
  }
}

async function refreshAgents() {
  const [ag, tk] = await Promise.all([api('/api/demon/agents'), api('/api/demon/tasks')]);
  $('agentGrid').innerHTML = (ag.agents || []).map((a) => `
    <div class="tile">
      <div class="row between">
        <strong>${esc(a.name)}</strong>
        <span class="pill ${a.installed ? (a.signed_in ? 'ok' : 'warn') : 'bad'}">${a.installed ? (a.signed_in ? 'Ready' : 'Auth') : 'Off'}</span>
      </div>
      <div class="muted mt">${esc(a.detail || a.role)}</div>
    </div>`).join('');

  $('taskList').innerHTML = (tk.tasks || []).length ? tk.tasks.slice(0, 12).map((t) => `
    <div class="tile mt">
      <div class="row between">
        <span><strong>${esc(t.agent)}</strong> · ${esc(t.id)}</span>
        <span class="pill ${t.status === 'done' ? 'ok' : t.status === 'running' ? 'warn' : 'bad'}">${esc(t.status)}</span>
      </div>
      <div class="muted mt">${esc(t.prompt)}</div>
      ${t.output ? `<pre>${esc(t.output)}</pre>` : ''}
      ${t.status === 'running' ? `<button class="warn sm mt" onclick="abortTask('${esc(t.id)}')">Abort</button>` : ''}
    </div>`).join('') : '<div class="muted">No tasks yet.</div>';
}

window.abortTask = async (id) => {
  await api('/api/demon/tasks/abort', { method: 'POST', body: JSON.stringify({ id }) });
  refreshAgents();
};

async function refreshRepos() {
  const [rData, runData] = await Promise.all([api('/api/demon/repos'), api('/api/demon/compute/runs')]);
  const list = rData.repos || [];
  $('repoSummary').textContent = `${rData.configured || 0} / ${rData.total || 0} ready (${rData.tokens_ok || 0} tokens)`;

  const opts = list.filter((r) => r.configured).map((r) => `<option value="${esc(r.id)}">${esc(r.id)} · ${esc(r.name)} (${esc(r.account)})</option>`).join('');
  $('taskRepo').innerHTML = `<option value="">Default Workspace</option>` + opts;
  $('computeRepo').innerHTML = `<option value="auto">Auto-Pick Worker Repo</option>` + opts;

  $('reposList').innerHTML = list.map((r) => `
    <div class="tile mt">
      <div class="row between">
        <strong>${esc(r.id)} · ${esc(r.name)}</strong>
        <div>
          <span class="pill">${esc(r.account)}</span>
          <span class="pill ${r.token_present ? 'ok' : 'bad'}">${r.token_present ? 'Token OK' : 'No Token'}</span>
        </div>
      </div>
      <div class="muted mt">${esc(r.url)} (${esc(r.branch)})</div>
      <div class="mt">${esc(r.mission)}</div>
      <div class="row mt">
        ${r.configured ? `<button class="sec sm" onclick="syncRepo('${esc(r.id)}')">${r.local_cloned ? 'Pull' : 'Clone'}</button>
        <button class="sm" onclick="quickCompute('${esc(r.id)}')">Run Workflow</button>` : `<span class="muted">Placeholder — update repos/repos.yaml</span>`}
      </div>
    </div>`).join('');

  const runs = runData.runs || [];
  $('runsList').innerHTML = runs.length ? runs.slice(0, 10).map((run) => `
    <div class="tile mt">
      <div class="row between">
        <span><strong>${esc(run.owner_repo)}</strong> · ${esc(run.name)}</span>
        <span class="pill ${run.conclusion === 'success' ? 'ok' : run.status === 'completed' ? 'bad' : 'warn'}">${esc(run.conclusion || run.status)}</span>
      </div>
      <div class="row mt">
        <a class="pill" href="${esc(run.url)}" target="_blank" rel="noopener">GitHub Log</a>
        <button class="sec sm" onclick="collectRun('${esc(run.repo_id)}', ${run.run_id})">Save Artifacts → Drive</button>
      </div>
    </div>`).join('') : '<div class="muted">No recent workflow runs found.</div>';
}

window.syncRepo = async (id) => {
  $('computeOut').classList.remove('hidden');
  $('computeOut').textContent = `Syncing ${id}...`;
  const res = await api('/api/demon/repos/sync', { method: 'POST', body: JSON.stringify({ id }) });
  $('computeOut').textContent = JSON.stringify(res, null, 2);
  refreshRepos();
};

window.quickCompute = async (id) => {
  $('computeOut').classList.remove('hidden');
  $('computeOut').textContent = `Dispatching ${id}...`;
  const res = await api('/api/demon/compute/dispatch', {
    method: 'POST',
    body: JSON.stringify({
      repo: id,
      task: $('computeTask').value || 'manual-run',
      source_url: $('computeSourceUrl').value.trim(),
      drive_dest: $('computeDriveDest').value.trim() || 'daily',
      chunk_size_mb: $('computeChunkMB').value.trim() || '25',
      command: $('computeCommand').value.trim()
    })
  });
  $('computeOut').textContent = JSON.stringify(res, null, 2);
  setTimeout(refreshRepos, 2500);
};

window.collectRun = async (repo, run_id) => {
  $('computeOut').classList.remove('hidden');
  $('computeOut').textContent = `Collecting artifacts from run ${run_id}...`;
  const res = await api('/api/demon/compute/collect', { method: 'POST', body: JSON.stringify({ repo, run_id }) });
  $('computeOut').textContent = JSON.stringify(res, null, 2);
};

async function refreshCluster() {
  const c = await api('/api/demon/cluster/status');
  const v1 = c.vm1 || {};
  const m1 = v1.memory || {};
  const ramPct = m1.ram_total_mb ? Math.round(((m1.ram_total_mb - m1.ram_avail_mb) / m1.ram_total_mb) * 100) : 0;
  const v2 = c.vm2 || {};
  $('clusterView').innerHTML = `
    <div class="tile">
      <div class="row between"><strong>VM-1 (${esc(v1.hostname || 'prod')})</strong><span class="pill ok">${esc(v1.version)}</span></div>
      <div class="muted mt">RAM free: ${m1.ram_avail_mb} / ${m1.ram_total_mb} MB · Swap free: ${m1.swap_free_mb} / ${m1.swap_total_mb} MB</div>
      <div class="bar"><i style="width:${ramPct}%"></i></div>
    </div>
    <div class="tile mt">
      <div class="row between"><strong>VM-2 (Clone / Canary)</strong><span class="pill ${v2.online ? 'ok' : (v2.configured ? 'bad' : 'warn')}">${v2.online ? 'Online' : (v2.configured ? 'Offline' : 'Not Configured')}</span></div>
      <div class="muted mt">${v2.configured ? esc(v2.host + ':' + v2.port) : 'Set VM2_HOST in /etc/demon/secrets.env'}</div>
    </div>
    ${c.last_log ? `<pre>${esc(c.last_log)}</pre>` : ''}`;
}

async function refreshDrive() {
  const [st, fl] = await Promise.all([
    api('/api/demon/storage/status'),
    api('/api/demon/storage/files?path=' + encodeURIComponent(drivePath))
  ]);
  const d = st.drive_mount || {};
  const l = st.local_disk || {};
  const modeLabel = st.mode === 'api' ? 'API Mode (Zero VM Egress)' : (d.mounted ? 'Mounted' : 'Not Mounted');
  $('driveStats').innerHTML = `
    <div class="tile">
      <div class="row between"><strong>5TB Google Drive</strong><span class="pill ${d.mounted ? 'ok' : 'warn'}">${modeLabel}</span></div>
      <div class="muted mt">Free: ${fmtBytes(d.free_bytes)} / ${fmtBytes(d.total_bytes)} · Remote: ${esc(st.rclone?.remote || d.path)}</div>
    </div>
    <div class="tile mt">
      <div class="row between"><strong>VM-1 Local Boot Disk</strong><span class="pill ok">Local</span></div>
      <div class="muted mt">Free: ${fmtBytes(l.free_bytes)} / ${fmtBytes(l.total_bytes)}</div>
    </div>`;

  $('drivePath').textContent = '/' + drivePath;
  const items = fl.files || [];
  $('driveFiles').innerHTML = items.length ? items.map((f) => `
    <div class="row between mt" style="border-bottom:1px solid var(--border);padding-bottom:6px">
      <span>${f.is_dir ? '📁' : '📄'} ${esc(f.name)}</span>
      ${f.is_dir ? `<button class="sec sm" onclick="openDriveDir('${esc(f.name)}')">Open</button>` : `<span class="muted">${fmtBytes(f.size)}</span>`}
    </div>`).join('') : `<div class="muted">${esc(fl.error || 'Empty directory')}</div>`;
}

window.openDriveDir = (name) => {
  drivePath = drivePath ? drivePath + '/' + name : name;
  refreshDrive();
};

async function refreshAgyAuth() {
  const st = await api('/api/agy/accounts');
  const cur = st.current || {};
  const list = st.accounts || [];
  $('agyAccountsView').innerHTML = `
    <div class="tile">
      <div class="row between">
        <strong>Active: ${cur.signedIn ? esc(cur.email || 'Signed In') : 'Not Signed In'}</strong>
        <span class="pill ${cur.signedIn ? 'ok' : 'bad'}">${cur.signedIn ? 'Active' : 'Signed Out'}</span>
      </div>
    </div>
    ${list.map((a) => `
      <div class="row between mt">
        <span>${esc(a.email)} ${a.active ? '✅' : ''}</span>
        <button class="sec sm" onclick="switchAgy('${esc(a.email)}')">Use</button>
      </div>`).join('')}`;
}

window.switchAgy = async (email) => {
  $('agyAuthMsg').textContent = 'Switching account & restarting hub...';
  const res = await api('/api/agy/accounts/switch', { method: 'POST', body: JSON.stringify({ email, saveCurrent: true, restartHub: true }) });
  $('agyAuthMsg').textContent = res.success ? `Switched to ${email}` : (res.error || 'Failed');
  refreshAgyAuth();
};

async function refreshAll() {
  if (!token) return;
  try {
    if (activeTab === 'agents') await refreshAgents();
    if (activeTab === 'repos') await refreshRepos();
    if (activeTab === 'cluster') await refreshCluster();
    if (activeTab === 'drive') await refreshDrive();
    if (activeTab === 'auth') await refreshAgyAuth();
  } catch (e) {}
}

document.querySelectorAll('#tabBar button').forEach((btn) => {
  btn.addEventListener('click', () => {
    activeTab = btn.dataset.tab;
    document.querySelectorAll('#tabBar button').forEach((b) => b.classList.toggle('active', b === btn));
    document.querySelectorAll('.tab-panel').forEach((p) => p.classList.toggle('hidden', p.id !== 'tab-' + activeTab));
    refreshAll();
  });
});

$('loginBtn').onclick = () => unlockApp($('tokenInput').value);
$('refreshBtn').onclick = refreshAll;
$('logoutAppBtn').onclick = () => lockApp('Locked.');

$('runTaskBtn').onclick = async () => {
  const prompt = $('taskPrompt').value.trim();
  if (!prompt) return;
  $('taskMsg').textContent = 'Starting...';
  const res = await api('/api/demon/tasks', {
    method: 'POST',
    body: JSON.stringify({ agent: $('taskAgent').value, repo: $('taskRepo').value, prompt })
  });
  $('taskMsg').textContent = res.success ? `Running ${res.task.id}` : (res.error || 'Error');
  if (res.success) $('taskPrompt').value = '';
  refreshAgents();
};

$('ctxBtn').onclick = async () => {
  const res = await api('/api/demon/context');
  alert((res.markdown || '').slice(0, 3500));
};

$('dispatchBtn').onclick = async () => {
  $('computeOut').classList.remove('hidden');
  $('computeOut').textContent = 'Dispatching Direct-to-Drive GitHub workflow...';
  const res = await api('/api/demon/compute/dispatch', {
    method: 'POST',
    body: JSON.stringify({
      repo: $('computeRepo').value,
      account: $('computeAccount').value,
      task: $('computeTask').value.trim() || 'daily-job',
      source_url: $('computeSourceUrl').value.trim(),
      drive_dest: $('computeDriveDest').value.trim() || 'daily',
      chunk_size_mb: $('computeChunkMB').value.trim() || '25',
      command: $('computeCommand').value.trim()
    })
  });
  $('computeOut').textContent = JSON.stringify(res, null, 2);
  setTimeout(refreshRepos, 2500);
};

$('syncSecretsBtn').onclick = async () => {
  if (!confirm('Push local rclone.conf (base64) as RCLONE_CONF_B64 secret to all configured repos?')) return;
  $('computeOut').classList.remove('hidden');
  $('computeOut').textContent = 'Syncing RCLONE_CONF_B64 to configured repos...';
  const res = await api('/api/demon/compute/sync-secrets', { method: 'POST', body: '{}' });
  $('computeOut').textContent = JSON.stringify(res, null, 2);
};

$('cloneSyncBtn').onclick = async () => {
  $('clusterOut').classList.remove('hidden');
  $('clusterOut').textContent = 'Syncing branch to VM-2...';
  const res = await api('/api/demon/cluster/clone-sync', { method: 'POST' });
  $('clusterOut').textContent = JSON.stringify(res, null, 2);
  refreshCluster();
};

$('upgradeBtn').onclick = async () => {
  if (!confirm('Stage latest build on VM-2 canary and promote to VM-1?')) return;
  $('clusterOut').classList.remove('hidden');
  $('clusterOut').textContent = 'Downloading artifact & testing on VM-2...';
  const res = await api('/api/demon/cluster/upgrade', { method: 'POST', body: '{}' });
  $('clusterOut').textContent = JSON.stringify(res, null, 2);
};

$('rollbackBtn').onclick = async () => {
  if (!confirm('Rollback VM-1 to previous binary?')) return;
  const res = await api('/api/demon/cluster/rollback', { method: 'POST' });
  $('clusterOut').classList.remove('hidden');
  $('clusterOut').textContent = JSON.stringify(res, null, 2);
};

$('backupBtn').onclick = async () => {
  const res = await api('/api/demon/storage/backup', { method: 'POST' });
  alert(res.success ? `Backed up ${res.files_copied} files to ${res.destination}` : res.error);
  refreshDrive();
};
$('driveRootBtn').onclick = () => { drivePath = ''; refreshDrive(); };

$('agySaveBtn').onclick = async () => {
  const res = await api('/api/agy/accounts/save', { method: 'POST', body: '{}' });
  $('agyAuthMsg').textContent = res.success ? 'Saved current AGY login.' : (res.error || 'Failed');
  refreshAgyAuth();
};
$('agyClearBtn').onclick = async () => {
  const res = await api('/api/agy/accounts/clear', { method: 'POST', body: JSON.stringify({ saveCurrent: true }) });
  $('agyAuthMsg').textContent = res.success ? 'Cleared active login locally.' : (res.error || 'Failed');
  refreshAgyAuth();
};
$('agyImportBtn').onclick = async () => {
  $('agyAuthMsg').textContent = 'Importing token and restarting AGY hub...';
  try {
    const parsed = JSON.parse($('agyTokenJson').value);
    const res = await api('/api/agy/accounts/import', {
      method: 'POST',
      body: JSON.stringify({ token: parsed, restartHub: true, force: true })
    });
    $('agyAuthMsg').textContent = res.success ? `Imported & signed in as ${res.current?.email || 'account'}!` : (res.error || 'Import failed');
    refreshAgyAuth();
  } catch (e) {
    $('agyAuthMsg').textContent = 'Invalid JSON pasted.';
  }
};
$('agyStartOauthBtn').onclick = async () => {
  $('agyAuthMsg').textContent = 'Starting Google login on VM-1...';
  const res = await api('/api/auth/start-login', { method: 'POST', body: '{}' });
  const link = res.loginUrl || (await api('/api/auth/login-url')).loginUrl;
  if (link) {
    $('agyOauthLink').href = link;
    $('agyOauthLink').classList.remove('hidden');
    $('agyAuthMsg').textContent = 'Tap "2. Open Google Sign-In", login, then copy the localhost URL after redirect.';
  } else {
    $('agyAuthMsg').textContent = 'Login started; click Sync or wait 2s if link not ready yet.';
  }
};
$('agyFinishOauthBtn').onclick = async () => {
  $('agyAuthMsg').textContent = 'Forwarding callback to VM-1 hub...';
  const res = await api('/api/auth/forward-callback', {
    method: 'POST',
    body: JSON.stringify({ url: $('agyCallbackUrl').value.trim() })
  });
  $('agyAuthMsg').textContent = res.success ? 'AGY Sign-In completed!' : (res.error || 'Callback failed');
  refreshAgyAuth();
};

if (token) {
  unlockApp(token);
}
pollTimer = setInterval(() => {
  if (token && (activeTab === 'agents' || activeTab === 'cluster')) refreshAll();
}, 8000);

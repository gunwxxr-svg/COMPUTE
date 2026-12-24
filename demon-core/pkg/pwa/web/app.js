const $ = (id) => document.getElementById(id);
const STORAGE_KEY = 'deamon_token';
let token = localStorage.getItem(STORAGE_KEY) || '';
let activeTab = 'agents';
let drivePath = '';
let pollTimer = null;
let logAbort = null;
let logBuffer = [];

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
  stopLogStream();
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
    startLogStream();
  } catch (e) {
    lockApp('Invalid token or unreachable DEAMON server.');
  }
}

function stopLogStream() {
  if (logAbort) {
    logAbort.abort();
    logAbort = null;
  }
}

function renderLogs() {
  const filter = ($('logFilter')?.value || '').toLowerCase();
  const visible = filter ? logBuffer.filter((e) => (e.source || '').toLowerCase().includes(filter) || (e.level || '').toLowerCase().includes(filter)) : logBuffer;
  const el = $('logConsole');
  if (!el) return;
  el.textContent = visible.length ? visible.map((e) => {
    const t = (e.time || '').replace('T', ' ').replace('Z', '');
    const task = e.task_id ? ` [${e.task_id}]` : '';
    return `[${t}] [${e.level}] [${e.source}]${task} ${e.message}`;
  }).join('\n') : 'No matching log lines yet.';
  if ($('logAutoScroll')?.checked) el.scrollTop = el.scrollHeight;
}

async function startLogStream() {
  stopLogStream();
  if (!token) return;
  logAbort = new AbortController();
  const pill = $('logStatusPill');
  if (pill) { pill.textContent = 'Connecting'; pill.className = 'pill warn'; }
  try {
    const res = await fetch('/api/demon/logs/stream', {
      headers: { 'X-Demon-Token': token },
      signal: logAbort.signal
    });
    if (!res.ok || !res.body) throw new Error('Stream HTTP ' + res.status);
    if (pill) { pill.textContent = 'Live SSE'; pill.className = 'pill ok'; }
    const reader = res.body.getReader();
    const dec = new TextDecoder();
    let carry = '';
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      carry += dec.decode(value, { stream: true });
      const blocks = carry.split('\n\n');
      carry = blocks.pop() || '';
      for (const blk of blocks) {
        const line = blk.split('\n').find((l) => l.startsWith('data: '));
        if (!line) continue;
        try {
          const obj = JSON.parse(line.slice(6));
          logBuffer.push(obj);
          if (logBuffer.length > 350) logBuffer.splice(0, logBuffer.length - 350);
        } catch (_) {}
      }
      renderLogs();
    }
  } catch (e) {
    if (e.name === 'AbortError') return;
    if (pill) { pill.textContent = 'Reconnecting'; pill.className = 'pill bad'; }
    setTimeout(() => { if (token) startLogStream(); }, 3500);
  }
}

async function refreshAgents() {
  const [ag, tk, pl, sc] = await Promise.all([
    api('/api/demon/agents'),
    api('/api/demon/tasks'),
    api('/api/demon/pool'),
    api('/api/demon/schedules')
  ]);
  const boss = ag.boss || {};
  $('bossAgent').value = boss.boss_agent || 'auto';
  if (document.activeElement !== $('bossModel')) $('bossModel').value = boss.boss_model || '';
  if (document.activeElement !== $('bossMaxParallel')) $('bossMaxParallel').value = boss.max_parallel || 3;
  $('bossAutoFailover').checked = boss.auto_failover !== false;
  if (document.activeElement !== $('bossMission')) $('bossMission').value = boss.autonomous_mission || '';

  $('agentGrid').innerHTML = (ag.agents || []).map((a) => `
    <div class="tile">
      <div class="row between">
        <strong>${esc(a.name)}</strong>
        <div>
          ${a.is_boss ? `<span class="pill boss">BOSS</span>` : ''}
          <span class="pill ${a.installed ? (a.signed_in ? 'ok' : 'warn') : 'bad'}">${a.installed ? (a.signed_in ? 'Ready' : 'Auth') : 'Off'}</span>
        </div>
      </div>
      <div class="muted mt">${esc(a.detail || a.role)}</div>
    </div>`).join('');

  const curAcc = $('taskAccount').value;
  $('taskAccount').innerHTML = `<option value="">Auto Failover Pool</option>` + (pl.accounts || []).map((a) =>
    `<option value="${esc(a.id)}">${esc(a.provider)} · ${esc(a.label)} (${esc(a.status)})</option>`).join('');
  if (curAcc) $('taskAccount').value = curAcc;

  const scheds = sc.schedules || [];
  $('schedList').innerHTML = scheds.length ? scheds.map((s) => `
    <div class="tile mt">
      <div class="row between">
        <strong>${esc(s.name)} (${esc(s.agent)} / ${s.interval_minutes}m)</strong>
        <span class="pill ${s.enabled ? 'ok' : 'warn'}">${s.enabled ? 'Active' : 'Paused'} · #${s.run_count || 0}</span>
      </div>
      <div class="muted mt">${esc(s.prompt)}</div>
      <div class="row mt">
        <button class="sec sm" onclick="runSchedule('${esc(s.id)}')">Run Now</button>
        <button class="sec sm" onclick="removeSchedule('${esc(s.id)}')">Delete</button>
      </div>
    </div>`).join('') : '<div class="muted">No 24/7 schedules yet.</div>';

  $('taskList').innerHTML = (tk.tasks || []).length ? tk.tasks.slice(0, 15).map((t) => `
    <div class="tile mt">
      <div class="row between">
        <span><strong>${esc(t.agent)}</strong>${t.role === 'boss' ? ' ★' : ''} · ${esc(t.id)}</span>
        <div>
          ${t.account_id ? `<span class="pill">${esc(t.account_label || t.account_id)}</span>` : ''}
          ${t.failovers ? `<span class="pill warn">Failover x${t.failovers}</span>` : ''}
          <span class="pill ${t.status === 'done' ? 'ok' : (t.status === 'running' || t.status === 'queued') ? 'warn' : 'bad'}">${esc(t.status)}</span>
        </div>
      </div>
      <div class="muted mt">${esc(t.prompt)}</div>
      ${t.output ? `<pre>${esc(t.output.slice(-3000))}</pre>` : ''}
      ${(t.status === 'running' || t.status === 'queued') ? `<button class="warn sm mt" onclick="abortTask('${esc(t.id)}')">Abort</button>` : ''}
    </div>`).join('') : '<div class="muted">No tasks yet.</div>';
}

window.abortTask = async (id) => {
  await api('/api/demon/tasks/abort', { method: 'POST', body: JSON.stringify({ id }) });
  refreshAgents();
};

window.runSchedule = async (id) => {
  await api('/api/demon/schedules/run', { method: 'POST', body: JSON.stringify({ id }) });
  refreshAgents();
};

window.removeSchedule = async (id) => {
  await api('/api/demon/schedules/remove', { method: 'POST', body: JSON.stringify({ id }) });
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
      chunk_size_mb: $('computeChunkMB').value.trim() || '0',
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
      <div class="muted mt">${v2.configured ? esc(v2.host + ':' + v2.port) : 'Single-VM GCP mode: Set VM2_HOST only if using a canary clone VM'}</div>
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
      <div class="row between"><strong>5TB Google Drive</strong><span class="pill ${d.mounted || st.mode === 'api' ? 'ok' : 'warn'}">${modeLabel}</span></div>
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

async function refreshPoolAndAuth() {
  const [pl, st] = await Promise.all([api('/api/demon/pool'), api('/api/agy/accounts')]);
  const sum = pl.summary || {};
  $('poolSummaryRow').innerHTML = Object.keys(sum).length ? Object.entries(sum).map(([prov, s]) =>
    `<span class="pill ${s.ready > 0 ? 'ok' : 'warn'}">${esc(prov)}: ${s.ready}/${s.total} ready</span>`).join('')
    : '<span class="muted">No pooled accounts added yet. Import AGY or add API keys below.</span>';

  const accs = pl.accounts || [];
  $('poolList').innerHTML = accs.map((a) => `
    <div class="tile mt">
      <div class="row between">
        <span><strong>${esc(a.provider)}</strong> · ${esc(a.label)}</span>
        <div>
          <span class="pill ${a.status === 'ready' ? 'ok' : a.status === 'cooldown' ? 'warn' : 'bad'}">${a.status === 'cooldown' ? `Cooldown ${Math.ceil(a.cooldown_left_sec / 60)}m` : esc(a.status)}</span>
        </div>
      </div>
      <div class="muted mt">OK: ${a.success_count || 0} · Quota Hits: ${a.quota_hits || 0}${a.secret_masked ? ' · Key: ' + esc(a.secret_masked) : ''}${a.model ? ' · Model: ' + esc(a.model) : ''}</div>
      ${a.last_error ? `<div class="muted mt" style="color:var(--warn)">${esc(a.last_error)}</div>` : ''}
      <div class="row mt">
        ${a.status === 'cooldown' ? `<button class="sec sm" onclick="resetPool('${esc(a.id)}')">Unblock</button>` : ''}
        <button class="sec sm" onclick="removePool('${esc(a.id)}')">Remove</button>
      </div>
    </div>`).join('');

  const cur = st.current || {};
  const list = st.accounts || [];
  $('agyAccountsView').innerHTML = `
    <div class="tile">
      <div class="row between">
        <strong>Active AGY: ${cur.signedIn ? esc(cur.email || 'Signed In') : 'Not Signed In'}</strong>
        <span class="pill ${cur.signedIn ? 'ok' : 'bad'}">${cur.signedIn ? 'Active' : 'Signed Out'}</span>
      </div>
    </div>
    ${list.map((a) => `
      <div class="row between mt">
        <span>${esc(a.email)} ${a.active ? '✅' : ''}</span>
        <button class="sec sm" onclick="switchAgy('${esc(a.email)}')">Use</button>
      </div>`).join('')}`;
}

window.resetPool = async (id) => {
  await api('/api/demon/pool/reset-cooldown', { method: 'POST', body: JSON.stringify({ id }) });
  refreshPoolAndAuth();
};

window.removePool = async (id) => {
  await api('/api/demon/pool/remove', { method: 'POST', body: JSON.stringify({ id }) });
  refreshPoolAndAuth();
};

window.switchAgy = async (email) => {
  $('agyAuthMsg').textContent = 'Switching account & restarting hub...';
  const res = await api('/api/agy/accounts/switch', { method: 'POST', body: JSON.stringify({ email, saveCurrent: true, restartHub: true }) });
  $('agyAuthMsg').textContent = res.success ? `Switched to ${email}` : (res.error || 'Failed');
  refreshPoolAndAuth();
};

async function refreshAll() {
  if (!token) return;
  try {
    if (activeTab === 'agents') await refreshAgents();
    if (activeTab === 'logs') renderLogs();
    if (activeTab === 'repos') await refreshRepos();
    if (activeTab === 'cluster') await refreshCluster();
    if (activeTab === 'drive') await refreshDrive();
    if (activeTab === 'auth') await refreshPoolAndAuth();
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

$('saveBossBtn').onclick = async () => {
  $('bossMsg').textContent = 'Saving...';
  const res = await api('/api/demon/boss', {
    method: 'POST',
    body: JSON.stringify({
      boss_agent: $('bossAgent').value,
      boss_model: $('bossModel').value.trim(),
      max_parallel: parseInt($('bossMaxParallel').value || '3', 10),
      auto_failover: $('bossAutoFailover').checked,
      autonomous_mission: $('bossMission').value.trim()
    })
  });
  $('bossMsg').textContent = res.success ? `Boss saved: ${res.boss.boss_agent}` : (res.error || 'Failed');
  refreshAgents();
};

$('runTaskBtn').onclick = async () => {
  const prompt = $('taskPrompt').value.trim();
  if (!prompt) return;
  $('taskMsg').textContent = 'Starting...';
  const res = await api('/api/demon/tasks', {
    method: 'POST',
    body: JSON.stringify({
      agent: $('taskAgent').value,
      account_id: $('taskAccount').value,
      repo: $('taskRepo').value,
      model: $('taskModel').value.trim(),
      prompt
    })
  });
  $('taskMsg').textContent = res.success ? `Queued ${res.task.id} (${res.task.agent})` : (res.error || 'Error');
  if (res.success) $('taskPrompt').value = '';
  refreshAgents();
};

$('runBatchBtn').onclick = async () => {
  const prompt = $('taskPrompt').value.trim();
  if (!prompt) return;
  const targets = Array.from(document.querySelectorAll('.batch-ag:checked')).map((el) => el.value);
  if (!targets.length) { $('taskMsg').textContent = 'Select at least 1 subagent'; return; }
  $('taskMsg').textContent = `Launching ${targets.length} parallel tasks...`;
  const res = await api('/api/demon/tasks/batch', {
    method: 'POST',
    body: JSON.stringify({
      tasks: targets.map((ag) => ({ agent: ag, repo: $('taskRepo').value, model: $('taskModel').value.trim(), prompt }))
    })
  });
  $('taskMsg').textContent = res.success ? `Launched ${res.tasks.length} parallel tasks` : (res.error || 'Batch failed');
  if (res.success) $('taskPrompt').value = '';
  refreshAgents();
};

$('addSchedBtn').onclick = async () => {
  const prompt = $('schedPrompt').value.trim();
  if (!prompt) return;
  const res = await api('/api/demon/schedules/upsert', {
    method: 'POST',
    body: JSON.stringify({
      name: $('schedName').value.trim() || '24/7 Mission',
      agent: $('schedAgent').value,
      interval_minutes: parseInt($('schedInterval').value || '60', 10),
      prompt,
      enabled: true
    })
  });
  if (res.success) { $('schedName').value = ''; $('schedPrompt').value = ''; }
  refreshAgents();
};

$('logFilter').onchange = renderLogs;
$('clearLogBtn').onclick = () => { logBuffer = []; renderLogs(); };
$('tailJournalBtn').onclick = async () => {
  const res = await api('/api/demon/logs/recent?limit=100&systemd=1');
  if (Array.isArray(res.systemd) && res.systemd.length) {
    $('logConsole').textContent = res.systemd.join('\n');
  } else {
    logBuffer = res.logs || [];
    renderLogs();
  }
};

$('ctxBtn').onclick = async () => {
  const res = await api('/api/demon/context');
  alert((res.markdown || '').slice(0, 3500));
};

$('dispatchBtn').onclick = async () => {
  $('computeOut').classList.remove('hidden');
  $('computeOut').textContent = 'Dispatching GitHub workflow...';
  const res = await api('/api/demon/compute/dispatch', {
    method: 'POST',
    body: JSON.stringify({
      repo: $('computeRepo').value,
      account: $('computeAccount').value,
      task: $('computeTask').value.trim() || 'daily-job',
      source_url: $('computeSourceUrl').value.trim(),
      drive_dest: $('computeDriveDest').value.trim() || 'daily',
      chunk_size_mb: $('computeChunkMB').value.trim() || '0',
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

$('resetCooldownBtn').onclick = async () => {
  await api('/api/demon/pool/reset-cooldown', { method: 'POST', body: '{}' });
  refreshPoolAndAuth();
};
$('captureLocalBtn').onclick = async () => {
  const res = await api('/api/demon/pool/capture', { method: 'POST', body: '{}' });
  $('poolMsg').textContent = `Captured ${res.captured || 0} local credential(s).`;
  refreshPoolAndAuth();
};
$('syncAgyPoolBtn').onclick = async () => {
  const res = await api('/api/demon/pool/import-agy', { method: 'POST', body: '{}' });
  $('poolMsg').textContent = `Synced ${res.imported || 0} AGY account(s) into pool.`;
  refreshPoolAndAuth();
};
$('addPoolBtn').onclick = async () => {
  const raw = $('poolSecretInput').value.trim();
  const body = {
    provider: $('poolProvider').value,
    label: $('poolLabel').value.trim(),
    email: $('poolEmail').value.trim(),
    model: $('poolModel').value.trim(),
    priority: parseInt($('poolPriority').value || '10', 10),
    env_key_name: $('poolEnvKey').value.trim(),
    enabled: true
  };
  if (raw.startsWith('{')) body.token_text = raw;
  else body.api_key = raw;

  const res = await api('/api/demon/pool/upsert', { method: 'POST', body: JSON.stringify(body) });
  $('poolMsg').textContent = res.success ? `Saved ${res.account.id} (${res.account.status})` : (res.error || 'Failed');
  if (res.success) { $('poolSecretInput').value = ''; $('poolLabel').value = ''; }
  refreshPoolAndAuth();
};

$('cloneSyncBtn').onclick = async () => {
  $('clusterOut').classList.remove('hidden');
  $('clusterOut').textContent = 'Syncing branch to VM-2...';
  const res = await api('/api/demon/cluster/clone-sync', { method: 'POST' });
  $('clusterOut').textContent = JSON.stringify(res, null, 2);
  refreshCluster();
};
$('upgradeBtn').onclick = async () => {
  if (!confirm('Download latest build, canary-check, swap binary, and restart VM-1?')) return;
  $('clusterOut').classList.remove('hidden');
  $('clusterOut').textContent = 'Upgrading DEAMON...';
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
  $('agyAuthMsg').textContent = res.success ? 'Saved current AGY login & synced pool.' : (res.error || 'Failed');
  refreshPoolAndAuth();
};
$('agyClearBtn').onclick = async () => {
  const res = await api('/api/agy/accounts/clear', { method: 'POST', body: JSON.stringify({ saveCurrent: true }) });
  $('agyAuthMsg').textContent = res.success ? 'Cleared active login locally.' : (res.error || 'Failed');
  refreshPoolAndAuth();
};
$('agyImportBtn').onclick = async () => {
  $('agyAuthMsg').textContent = 'Importing token and syncing pool...';
  try {
    const parsed = JSON.parse($('agyTokenJson').value);
    const res = await api('/api/agy/accounts/import', {
      method: 'POST',
      body: JSON.stringify({ token: parsed, restartHub: true, force: true })
    });
    if (res.success) await api('/api/demon/pool/import-agy', { method: 'POST', body: '{}' });
    $('agyAuthMsg').textContent = res.success ? `Imported & pooled ${res.current?.email || 'account'}!` : (res.error || 'Import failed');
    refreshPoolAndAuth();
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
    $('agyAuthMsg').textContent = 'Tap Open Sign-In, login, then paste localhost URL below.';
  } else {
    $('agyAuthMsg').textContent = 'Login started; click Sync if link not ready yet.';
  }
};
$('agyFinishOauthBtn').onclick = async () => {
  $('agyAuthMsg').textContent = 'Completing AGY login...';
  const res = await api('/api/auth/forward-callback', {
    method: 'POST',
    body: JSON.stringify({ url: $('agyCallbackUrl').value.trim() })
  });
  if (res.success) await api('/api/demon/pool/import-agy', { method: 'POST', body: '{}' });
  $('agyAuthMsg').textContent = res.success ? 'AGY Sign-In completed & pooled!' : (res.error || 'Callback failed');
  refreshPoolAndAuth();
};

if (token) {
  unlockApp(token);
}
pollTimer = setInterval(() => {
  if (token && (activeTab === 'agents' || activeTab === 'cluster')) refreshAll();
}, 5000);

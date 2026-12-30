const $ = (id) => document.getElementById(id);
const STORAGE_KEY = 'deamon_token';
let token = localStorage.getItem(STORAGE_KEY) || '';
let pollTimer = null;
let logAbort = null;
let logBuffer = [];
let drivePath = '';
let activeThreadId = null; // null = full Main Boss stream; task ID = focus on specific Boss or Subagent thread
let cachedTasks = [];
let cachedBoss = {};
let cachedAgents = [];
let cachedReports = [];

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

function esc(s) {
  return String(s ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}

function fmtBytes(b) {
  if (!b) return '0 B';
  const u = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  while (b >= 1024 && i < u.length - 1) { b /= 1024; i++; }
  return b.toFixed(i >= 2 ? 1 : 0) + ' ' + u[i];
}

function statusBadge(st) {
  if (st === 'done') return 'ok';
  if (st === 'running' || st === 'queued') return 'run';
  return 'err';
}

function openDrawer() {
  $('drawer').classList.add('open');
  $('drawerBackdrop').classList.remove('hidden');
}

function closeDrawer() {
  $('drawer').classList.remove('open');
  $('drawerBackdrop').classList.add('hidden');
}

const SHEET_TITLES = {
  agents: '🔑 Agents, Install & OAuth Logins',
  schedules: '⏰ 24/7 Clock Schedules & Reports',
  connectors: '🔌 YouTube, Social & Webhook Bridges',
  repos: '⚡ 20 Repos & Zero-Egress Cloud Compute',
  drive: '☁️ 5 TB Google Drive Storage',
  console: '📟 Live Console, Boss Config & VM-1'
};

function openSheet(name) {
  closeDrawer();
  $('sheetTitle').textContent = SHEET_TITLES[name] || 'Control Panel';
  document.querySelectorAll('.sheet-sec').forEach((el) => el.classList.add('hidden'));
  const target = $('sheet-' + name);
  if (target) target.classList.remove('hidden');
  $('sheetOverlay').classList.remove('hidden');
  refreshAll();
}

function closeSheet() {
  $('sheetOverlay').classList.add('hidden');
}

function lockApp(msg) {
  stopLogStream();
  if (pollTimer) { clearInterval(pollTimer); pollTimer = null; }
  token = '';
  localStorage.removeItem(STORAGE_KEY);
  $('authCard').classList.remove('hidden');
  $('appBody').classList.add('hidden');
  if (msg) $('authErr').textContent = msg;
}

async function unlockApp(candidate) {
  token = (candidate || '').trim();
  if (!token) return;
  $('authErr').textContent = 'Connecting...';
  try {
    const res = await api('/api/demon/cluster/status');
    localStorage.setItem(STORAGE_KEY, token);
    $('authCard').classList.add('hidden');
    $('appBody').classList.remove('hidden');
    $('connPill').textContent = res.vm1?.version || 'Online';
    $('connPill').className = 'pill ok';
    $('authErr').textContent = '';
    await refreshAll();
    startLogStream();
    if (!pollTimer) pollTimer = setInterval(refreshLiveChat, 3500);
  } catch (e) {
    lockApp('Invalid DEMON_TOKEN or unreachable server.');
  }
}

function stopLogStream() {
  if (logAbort) { logAbort.abort(); logAbort = null; }
}

function renderLogs() {
  const filter = ($('logFilter')?.value || '').toLowerCase();
  const visible = filter
    ? logBuffer.filter((e) => (e.source || '').toLowerCase().includes(filter) || (e.level || '').toLowerCase().includes(filter) || (e.message || '').toLowerCase().includes(filter))
    : logBuffer;
  const el = $('logConsole');
  if (!el) return;
  el.textContent = visible.length ? visible.map((e) => {
    const t = (e.time || '').replace('T', ' ').replace('Z', '');
    return `[${t}] [${e.level}] [${e.source}]${e.task_id ? ' [' + e.task_id + ']' : ''} ${e.message}`;
  }).join('\n') : 'Waiting for DEAMON events...';
  el.scrollTop = el.scrollHeight;
}

async function startLogStream() {
  stopLogStream();
  if (!token) return;
  logAbort = new AbortController();
  const pill = $('logStatusPill');
  if (pill) { pill.textContent = 'Connecting'; pill.className = 'pill warn'; }
  try {
    const res = await fetch('/api/demon/logs/stream', { headers: { 'X-Demon-Token': token }, signal: logAbort.signal });
    if (!res.ok || !res.body) throw new Error('HTTP ' + res.status);
    if (pill) { pill.textContent = 'LIVE SSE'; pill.className = 'pill ok'; }
    const reader = res.body.getReader();
    const dec = new TextDecoder();
    let buf = '';
    while (true) {
      const { value, done } = await reader.read();
      if (done) break;
      buf += dec.decode(value, { stream: true });
      const parts = buf.split('\n\n');
      buf = parts.pop() || '';
      for (const block of parts) {
        for (const line of block.split('\n')) {
          if (line.startsWith('data:')) {
            try {
              logBuffer.push(JSON.parse(line.slice(5).trim()));
              if (logBuffer.length > 300) logBuffer.shift();
            } catch {}
          }
        }
      }
      renderLogs();
    }
  } catch (e) {
    if (e?.name !== 'AbortError' && pill) {
      pill.textContent = 'Reconnecting';
      pill.className = 'pill warn';
      setTimeout(() => { if (token) startLogStream(); }, 3000);
    }
  }
}

function buildHierarchy() {
  const byId = new Map(cachedTasks.map((t) => [t.id, t]));
  const childrenMap = new Map();
  const roots = [];
  for (const t of cachedTasks) {
    if (t.parent_task_id && byId.has(t.parent_task_id)) {
      if (!childrenMap.has(t.parent_task_id)) childrenMap.set(t.parent_task_id, []);
      childrenMap.get(t.parent_task_id).push(t);
    } else {
      roots.push(t);
    }
  }
  roots.sort((a, b) => (a.started_at || '').localeCompare(b.started_at || ''));
  for (const [, arr] of childrenMap) {
    arr.sort((a, b) => (a.started_at || '').localeCompare(b.started_at || ''));
  }
  return { byId, childrenMap, roots };
}

function renderDrawerThreads() {
  const q = ($('threadSearch')?.value || '').trim().toLowerCase();
  const { childrenMap, roots } = buildHierarchy();
  const newestFirst = [...roots].reverse();
  const tree = $('threadTree');
  if (!newestFirst.length) {
    tree.innerHTML = '<div class="tiny muted" style="padding:8px">No chats yet. Send a message to DEAMON Boss below.</div>';
    return;
  }
  let html = '';
  for (const root of newestFirst) {
    const kids = childrenMap.get(root.id) || [];
    const rootText = (root.prompt || '').toLowerCase();
    const kidMatches = kids.some((k) => (k.prompt || '').toLowerCase().includes(q) || (k.agent || '').toLowerCase().includes(q));
    if (q && !rootText.includes(q) && !(root.agent || '').toLowerCase().includes(q) && !kidMatches) continue;

    const activeRoot = activeThreadId === root.id ? 'active' : '';
    const dotCls = root.status === 'running' ? 'run' : root.status === 'error' ? 'err' : 'live';
    html += `<div class="thread-group">
      <button class="thread-row ${activeRoot}" data-thread="${esc(root.id)}">
        <div class="truncate" style="flex:1">
          <span class="dot ${dotCls}" style="margin-right:5px"></span>
          <strong class="tiny">${esc((root.role || 'boss').toUpperCase())} (${esc(root.agent)})</strong>
          <div class="tiny muted truncate">${esc((root.prompt || '').slice(0, 48))}</div>
        </div>
        <span class="badge ${statusBadge(root.status)}">${esc(root.status)}</span>
      </button>`;
    if (kids.length) {
      html += '<div class="thread-children">';
      for (const k of kids) {
        const activeSub = activeThreadId === k.id ? 'active' : '';
        html += `<button class="sub-row ${activeSub}" data-thread="${esc(k.id)}">
          <span class="truncate">└ <b>${esc(k.agent)}</b>: ${esc((k.prompt || '').slice(0, 34))}</span>
          <span class="badge ${statusBadge(k.status)}">${esc(k.status)}</span>
        </button>`;
      }
      html += '</div>';
    }
    html += '</div>';
  }
  tree.innerHTML = html;
  tree.querySelectorAll('[data-thread]').forEach((btn) => {
    btn.onclick = () => {
      activeThreadId = btn.dataset.thread;
      closeDrawer();
      renderChatStream();
      renderDrawerThreads();
    };
  });
}

function renderChatStream() {
  const { byId, childrenMap, roots } = buildHierarchy();
  const bossEng = cachedBoss.boss_agent || 'auto';
  $('bossEngineBadge').textContent = bossEng;
  $('drawerBossTag').textContent = `Boss: ${bossEng} · Turbo`;

  const selected = activeThreadId ? byId.get(activeThreadId) : null;
  if (selected && selected.parent_task_id) {
    $('subThreadBar').classList.remove('hidden');
    $('subThreadLabel').textContent = `Subagent ${selected.agent} · Parent Boss: ${selected.parent_task_id}`;
    $('chatTitle').textContent = `Subagent · ${selected.agent}`;
    $('chatSubTitle').textContent = `Parent Task ${selected.parent_task_id} · Account: ${selected.account_label || 'pool'}`;
  } else if (selected) {
    $('subThreadBar').classList.remove('hidden');
    $('subThreadLabel').textContent = `Focused Boss Thread (${selected.id})`;
    $('chatTitle').textContent = 'DEAMON Main Boss';
    $('chatSubTitle').textContent = `${selected.agent} · ${(childrenMap.get(selected.id) || []).length} subagent delegations`;
  } else {
    $('subThreadBar').classList.add('hidden');
    $('chatTitle').textContent = 'DEAMON Main Boss';
    $('chatSubTitle').textContent = `Turbo Mode · Delegates to Subagents & 20 Repos`;
  }

  if (cachedReports.length) {
    $('reportBanner').classList.remove('hidden');
    $('reportText').textContent = `[${cachedReports[0].agent}] ${cachedReports[0].summary}`;
  } else {
    $('reportBanner').classList.add('hidden');
  }

  const stream = $('chatStream');
  const displayItems = selected ? [selected] : roots;
  if (!displayItems.length) {
    stream.innerHTML = `<div class="empty-state">
      <h2>DEAMON Super-Agent Ready</h2>
      <p class="muted mt-xs">Main Boss runs 24/7 on your GCP VM in Turbo Mode. Give any goal, mention any time ("9 bje"), and watch Boss delegate to Subagents here.</p>
      <div class="quick-chips">
        <button class="chip" data-quick="Audit all connected repos and summarize status via subagents">Audit 20 Repos</button>
        <button class="chip" data-quick="Set daily 09:00 IST routine to check GitHub workers and backup 5TB Drive">9 bje Daily Job</button>
        <button class="chip" data-quick="Install opencode and check agent pool readiness">Setup Subagents</button>
      </div>
    </div>`;
    stream.querySelectorAll('[data-quick]').forEach((c) => {
      c.onclick = () => { $('chatInput').value = c.dataset.quick; $('chatInput').focus(); };
    });
    return;
  }

  const wasNearBottom = stream.scrollHeight - stream.scrollTop - stream.clientHeight < 90;
  let html = '';
  for (const t of displayItems) {
    const kids = childrenMap.get(t.id) || [];
    const acctTag = t.account_label ? ` · ${esc(t.account_label)}` : '';
    const failTag = t.failovers ? ` · Failovers:${t.failovers}` : '';
    const timeStr = (t.started_at || '').replace('T', ' ').slice(11, 19);
    const liveBadge = t.status === 'running' ? '<button class="btn danger xs abort-btn" data-abort="' + esc(t.id) + '">Abort</button>' : '';

    html += `<div class="turn">
      <div class="msg-user">${esc(t.prompt)}</div>
      <div class="msg-boss">
        <div class="msg-head">
          <div class="row gap-xs">
            <span class="badge ${statusBadge(t.status)}">${esc(t.status)}</span>
            <strong>${esc((t.role || 'boss').toUpperCase())} · ${esc(t.agent)}</strong>
            <span class="tiny muted">${esc(timeStr)}${acctTag}${failTag}</span>
          </div>
          ${liveBadge}
        </div>
        <pre class="msg-out">${esc(t.output || (t.status === 'queued' ? 'Queued...' : 'Running in Turbo Mode...'))}</pre>`;

    if (kids.length) {
      html += `<div class="sub-cards"><div class="tiny muted">Boss → Subagent Delegations (${kids.length})</div>`;
      for (const k of kids) {
        html += `<div class="sub-card">
          <div class="row between gap-xs">
            <div class="row gap-xs">
              <span class="badge ${statusBadge(k.status)}">${esc(k.status)}</span>
              <strong class="tiny">Boss → ${esc(k.agent)}</strong>
              <span class="tiny muted">${esc(k.id)}</span>
            </div>
            <button class="btn ghost xs open-sub-btn" data-open-sub="${esc(k.id)}">Open Chat ↗</button>
          </div>
          <div class="tiny mt-xs"><b>Instruction:</b> ${esc(k.prompt)}</div>
          <pre class="sub-card-out">${esc(k.output || 'Working...')}</pre>
        </div>`;
      }
      html += `</div>`;
    }
    html += `</div></div>`;
  }
  stream.innerHTML = html;
  stream.querySelectorAll('.abort-btn').forEach((b) => {
    b.onclick = async () => { await api('/api/demon/tasks/abort', { method: 'POST', body: JSON.stringify({ id: b.dataset.abort }) }); refreshLiveChat(); };
  });
  stream.querySelectorAll('.open-sub-btn').forEach((b) => {
    b.onclick = () => { activeThreadId = b.dataset.openSub; renderChatStream(); renderDrawerThreads(); };
  });
  if (wasNearBottom || !selected) stream.scrollTop = stream.scrollHeight;
}

async function refreshLiveChat() {
  if (!token) return;
  try {
    const [tRes, rRes] = await Promise.all([api('/api/demon/tasks'), api('/api/demon/reports')]);
    cachedTasks = tRes.tasks || [];
    cachedReports = rRes.reports || [];
    renderChatStream();
    renderDrawerThreads();
  } catch {}
}

async function sendChatMessage() {
  const prompt = $('chatInput').value.trim();
  if (!prompt) return;
  let agent = $('composeAgent').value;
  let parentId = '';
  const focused = activeThreadId ? cachedTasks.find((t) => t.id === activeThreadId) : null;
  if (focused && focused.parent_task_id && agent === 'main') {
    agent = focused.agent;
    parentId = focused.parent_task_id;
  }
  $('chatInput').value = '';
  $('chatInput').style.height = 'auto';
  try {
    const res = await api('/api/demon/tasks', {
      method: 'POST',
      body: JSON.stringify({
        agent,
        prompt,
        repo: $('composeRepo').value,
        parent_task_id: parentId
      })
    });
    if (!res.success && res.error) {
      alert('Failed: ' + res.error);
      return;
    }
    if (res.task && !parentId) activeThreadId = null;
    await refreshLiveChat();
  } catch (e) {
    alert('Error: ' + e.message);
  }
}

async function loadAgentsAndPool() {
  const [ag, pool] = await Promise.all([api('/api/demon/agents'), api('/api/demon/pool')]);
  cachedBoss = ag.boss || {};
  cachedAgents = ag.agents || [];
  if (ag.boss) {
    $('bossAgent').value = ag.boss.boss_agent || 'auto';
    if ($('workerAgent')) $('workerAgent').value = ag.boss.worker_agent || 'auto';
    $('bossMaxParallel').value = ag.boss.max_parallel || 3;
    $('bossModel').value = ag.boss.boss_model || '';
    if ($('workerModel')) $('workerModel').value = ag.boss.worker_model || '';
    $('bossMission').value = ag.boss.autonomous_mission || '';
    $('bossAutoFailover').checked = ag.boss.auto_failover !== false;
  }
  const bossTag = ag.resolved_boss || ag.boss?.boss_agent || 'auto';
  const workerTag = ag.resolved_worker || ag.boss?.worker_agent || 'auto';
  if ($('drawerBossTag')) $('drawerBossTag').textContent = `Boss: ${bossTag} · Worker: ${workerTag}`;
  if ($('bossEngineBadge')) $('bossEngineBadge').textContent = `${bossTag} → ${workerTag}`;
  $('agentGrid').innerHTML = cachedAgents.map((a) => {
    const st = a.installed ? (a.signed_in ? 'Ready' : 'Need Login') : 'Missing CLI';
    const cls = a.installed ? (a.signed_in ? 'ok' : 'run') : 'err';
    const roleBadge = a.is_boss ? 'BIG BOSS' : (a.is_worker ? 'WORKER' : st);
    const instBtn = !a.installed && a.id !== 'shell' && a.id !== 'main' && a.id !== 'small'
      ? `<button class="btn sec xs mt-xs install-cli-btn" data-install="${esc(a.id)}">Install ${esc(a.id)}</button>`
      : '';
    return `<div class="agent-tile">
      <div class="row between"><strong>${esc(a.id)}</strong><span class="badge ${cls}">${roleBadge}</span></div>
      <div class="tiny muted mt-xs">${esc(a.name)}</div>
      <div class="tiny muted">${a.installed ? st : 'Not on VM'} · Pool: ${a.pool_ready || 0}/${a.pool_total || 0}</div>
      ${instBtn}
    </div>`;
  }).join('');

  document.querySelectorAll('.install-cli-btn').forEach((btn) => {
    btn.onclick = async () => {
      const id = btn.dataset.install;
      const cmds = {
        opencode: 'curl -fsSL https://opencode.ai/install | bash || npm install -g opencode-ai',
        claude: 'curl -fsSL https://claude.ai/install.sh | bash || npm install -g @anthropic-ai/claude-code',
        codex: 'npm install -g @openai/codex',
        agy: 'curl -fsSL http://127.0.0.1:1234/api/agy/cli/install -X POST -H "X-Demon-Token: $DEMON_TOKEN"',
        dsh: 'echo "Install deepseek CLI or point --dsh-bin"'
      };
      btn.textContent = 'Installing...';
      await api('/api/demon/tasks', { method: 'POST', body: JSON.stringify({ agent: 'shell', prompt: cmds[id] || 'echo unknown' }) });
      closeSheet();
      refreshLiveChat();
    };
  });

  const accs = pool.accounts || [];
  $('poolList').innerHTML = accs.length ? accs.map((a) => `
    <div class="list-item">
      <div class="row between">
        <div><strong>${esc(a.label)}</strong> <span class="badge">${esc(a.provider)}</span> <span class="tiny muted">${esc(a.id)}</span></div>
        <button class="btn danger xs del-pool" data-id="${esc(a.id)}">Remove</button>
      </div>
      <div class="tiny muted mt-xs">Env: <code>${esc(a.env_var || 'default')}</code> · ${a.in_cooldown ? '<span style="color:#f59e0b">Cooldown</span>' : '<span style="color:#22c55e">Ready</span>'} · OK:${a.success_count} 429:${a.quota_hits}</div>
    </div>`).join('') : '<div class="tiny muted">No pooled accounts yet. Tap Auto-Capture or save keys above.</div>';
  document.querySelectorAll('.del-pool').forEach((b) => {
    b.onclick = async () => { await api('/api/demon/pool/remove', { method: 'POST', body: JSON.stringify({ id: b.dataset.id }) }); loadAgentsAndPool(); };
  });
}

async function loadSchedulesAndReports() {
  const [sRes, rRes] = await Promise.all([api('/api/demon/schedules'), api('/api/demon/reports')]);
  const scheds = sRes.schedules || [];
  cachedReports = rRes.reports || [];
  $('schedList').innerHTML = scheds.length ? scheds.map((s) => {
    const timing = s.at_time ? `Daily ${s.at_time} IST` : s.run_at ? `Once ${s.run_at}` : `Every ${s.interval_minutes}m`;
    return `<div class="list-item">
      <div class="row between">
        <strong>${esc(s.name)} <span class="badge">${esc(s.agent)}</span> <span class="badge ok">${esc(timing)}</span></strong>
        <div class="row gap-xs">
          <button class="btn primary xs run-sched" data-id="${esc(s.id)}">Run</button>
          <button class="btn danger xs del-sched" data-id="${esc(s.id)}">Del</button>
        </div>
      </div>
      <div class="tiny muted mt-xs">${esc(s.prompt)}</div>
      <div class="tiny muted">Next: ${esc((s.next_run_at || 'done').replace('T', ' ').slice(0, 19))} · Runs: ${s.run_count}</div>
    </div>`;
  }).join('') : '<div class="tiny muted">No 24/7 schedules saved yet.</div>';
  document.querySelectorAll('.run-sched').forEach((b) => { b.onclick = async () => { await api('/api/demon/schedules/run', { method: 'POST', body: JSON.stringify({ id: b.dataset.id }) }); closeSheet(); refreshLiveChat(); }; });
  document.querySelectorAll('.del-sched').forEach((b) => { b.onclick = async () => { await api('/api/demon/schedules/remove', { method: 'POST', body: JSON.stringify({ id: b.dataset.id }) }); loadSchedulesAndReports(); }; });

  $('reportList').innerHTML = cachedReports.length ? cachedReports.map((r) => `
    <div class="list-item">
      <div class="row between"><strong class="tiny">${esc(r.agent)} (${esc(r.status)})</strong><span class="tiny muted">${esc((r.created_at || '').replace('T', ' ').slice(0, 19))}</span></div>
      <div class="tiny mt-xs">${esc(r.summary)}</div>
    </div>`).join('') : '<div class="tiny muted">No Boss/Subagent reports logged yet.</div>';
}

async function loadConnectors() {
  const res = await api('/api/demon/connectors');
  const list = res.connectors || [];
  $('connList').innerHTML = list.length ? list.map((c) => `
    <div class="list-item">
      <div class="row between">
        <div><strong>${esc(c.name)}</strong> <span class="badge">${esc(c.kind)}</span> ${c.has_secret ? `<span class="badge ok">${esc(c.mask_hint || 'keyed')}</span>` : ''}</div>
        <div class="row gap-xs">
          <button class="btn primary xs test-conn" data-id="${esc(c.id)}">Test</button>
          <button class="btn danger xs del-conn" data-id="${esc(c.id)}">Del</button>
        </div>
      </div>
      <div class="tiny muted mt-xs">${esc(c.endpoint || '(CLI / worker mode)')}</div>
    </div>`).join('') : '<div class="tiny muted">No bridges yet. Add YouTube upload, n8n, Telegram, or webhook bridges above.</div>';
  document.querySelectorAll('.test-conn').forEach((b) => {
    b.onclick = async () => {
      const r = await api('/api/demon/connectors/dispatch', { method: 'POST', body: JSON.stringify({ id: b.dataset.id, payload: { ping: 'deamon' } }) });
      $('connMsg').textContent = r.success ? `Dispatched OK (HTTP ${r.http_status})` : (r.error || 'Dispatch error');
    };
  });
  document.querySelectorAll('.del-conn').forEach((b) => {
    b.onclick = async () => { await api('/api/demon/connectors/remove', { method: 'POST', body: JSON.stringify({ id: b.dataset.id }) }); loadConnectors(); };
  });
}

async function loadReposAndCompute() {
  const [rp, rn] = await Promise.all([api('/api/demon/repos'), api('/api/demon/compute/runs')]);
  const repos = rp.repos || [];
  const opts = '<option value="auto">Auto-Pick Compute Repo</option>' + repos.map((r) => `<option value="${esc(r.id)}">${esc(r.id)} (${esc(r.account)})</option>`).join('');
  $('computeRepo').innerHTML = opts;
  $('composeRepo').innerHTML = '<option value="">Workspace: Default</option>' + repos.map((r) => `<option value="${esc(r.id)}">${esc(r.id)}</option>`).join('');
  $('repoList').innerHTML = repos.map((r) => `
    <div class="list-item">
      <div class="row between">
        <div><strong>${esc(r.id)}</strong> <span class="badge">${esc(r.account)}</span></div>
        <button class="btn sec xs sync-repo" data-id="${esc(r.id)}">Sync</button>
      </div>
      <div class="tiny muted">${esc(r.url)}</div>
    </div>`).join('');
  document.querySelectorAll('.sync-repo').forEach((b) => {
    b.onclick = async () => { await api('/api/demon/repos/sync', { method: 'POST', body: JSON.stringify({ id: b.dataset.id }) }); loadReposAndCompute(); };
  });
  const runs = rn.runs || [];
  $('runsList').innerHTML = runs.length ? runs.slice(0, 10).map((r) => `
    <div class="list-item">
      <div class="row between"><strong class="tiny">${esc(r.repo_id)}</strong><span class="badge ${r.conclusion === 'success' ? 'ok' : r.status === 'completed' ? 'err' : 'run'}">${esc(r.conclusion || r.status)}</span></div>
      <div class="tiny muted">${esc(r.title)}</div>
    </div>`).join('') : '<div class="tiny muted">No recent GitHub worker runs.</div>';
}

async function loadDrive() {
  const [st, ls] = await Promise.all([api('/api/demon/storage/status'), api('/api/demon/storage/list?path=' + encodeURIComponent(drivePath))]);
  const a = st.drive_about || {};
  $('driveQuota').textContent = `Used: ${fmtBytes(a.used)} / Total: ${fmtBytes(a.total)} · VM Free: ${fmtBytes(st.vm_free_bytes)} · Mode: ${st.drive_mode || 'api'}`;
  const items = ls.items || [];
  $('driveList').innerHTML = items.length ? items.map((it) => `
    <div class="list-item row between">
      <span class="tiny">${it.IsDir ? '📁' : '📄'} ${esc(it.Name)}</span>
      ${it.IsDir ? `<button class="btn sec xs open-dir" data-name="${esc(it.Name)}">Open</button>` : `<span class="tiny muted">${fmtBytes(it.Size)}</span>`}
    </div>`).join('') : '<div class="tiny muted">Empty Drive folder or rclone.conf pending on VM.</div>';
  document.querySelectorAll('.open-dir').forEach((b) => {
    b.onclick = () => { drivePath = drivePath ? drivePath + '/' + b.dataset.name : b.dataset.name; $('drivePathInput').value = drivePath; loadDrive(); };
  });
}

async function loadClusterAndLogs() {
  const [cRes, lRes] = await Promise.all([api('/api/demon/cluster/status'), api('/api/demon/logs/recent?limit=120')]);
  const v = cRes.vm1 || {};
  $('vm1Status').innerHTML = `Version: <b>${esc(v.version || '?')}</b> · RAM free: ${v.mem_free_mb || 0}/${v.mem_total_mb || 0} MB · Swap free: ${v.swap_free_mb || 0}/${v.swap_total_mb || 0} MB`;
  if (!logBuffer.length && lRes.events) {
    logBuffer = lRes.events;
    renderLogs();
  }
}

async function refreshAll() {
  if (!token) return;
  await Promise.allSettled([refreshLiveChat(), loadAgentsAndPool(), loadSchedulesAndReports(), loadConnectors(), loadReposAndCompute(), loadDrive(), loadClusterAndLogs()]);
}

// EVENT WIRING
$('loginBtn').onclick = () => unlockApp($('tokenInput').value);
$('tokenInput').onkeydown = (e) => { if (e.key === 'Enter') unlockApp($('tokenInput').value); };
$('menuBtn').onclick = openDrawer;
$('drawerCloseBtn').onclick = closeDrawer;
$('drawerBackdrop').onclick = closeDrawer;
$('lockBtn').onclick = () => { closeDrawer(); lockApp('Locked.'); };
$('newChatBtn').onclick = () => { activeThreadId = null; closeDrawer(); renderChatStream(); renderDrawerThreads(); $('chatInput').focus(); };
$('quickNewBtn').onclick = () => { activeThreadId = null; renderChatStream(); renderDrawerThreads(); $('chatInput').focus(); };
$('backBossBtn').onclick = () => { activeThreadId = null; renderChatStream(); renderDrawerThreads(); };
$('headerTitleBtn').onclick = () => openSheet('agents');
$('openReportsBtn').onclick = () => openSheet('schedules');
$('closeSheetBtn').onclick = closeSheet;
$('refreshSheetBtn').onclick = refreshAll;
$('threadSearch').oninput = renderDrawerThreads;
$('logFilter').oninput = renderLogs;
$('quickTimeBtn').onclick = () => openSheet('schedules');
document.querySelectorAll('.nav-item').forEach((n) => { n.onclick = () => openSheet(n.dataset.sheet); });

$('sendBtn').onclick = sendChatMessage;
$('chatInput').oninput = () => { $('chatInput').style.height = 'auto'; $('chatInput').style.height = Math.min($('chatInput').scrollHeight, 130) + 'px'; };
$('chatInput').onkeydown = (e) => { if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); sendChatMessage(); } };

$('saveBossBtn').onclick = async () => {
  const res = await api('/api/demon/boss', { method: 'POST', body: JSON.stringify({
    boss_agent: $('bossAgent').value,
    worker_agent: $('workerAgent') ? $('workerAgent').value : 'auto',
    max_parallel: parseInt($('bossMaxParallel').value || '3', 10),
    boss_model: $('bossModel').value,
    worker_model: $('workerModel') ? $('workerModel').value : '',
    autonomous_mission: $('bossMission').value,
    auto_failover: $('bossAutoFailover').checked
  }) });
  $('bossMsg').textContent = res.success
    ? `Saved! Big Boss: ${res.resolved_boss || res.boss.boss_agent} | Small Worker: ${res.resolved_worker || res.boss.worker_agent}`
    : (res.error || 'Failed');
  await loadAgentsAndPool();
  refreshLiveChat();
};

$('agyStartLoginBtn').onclick = async () => {
  $('agyLoginMsg').textContent = 'Requesting OAuth URL...';
  const r = await api('/api/auth/start-login', { method: 'POST' });
  const url = r.url || r.authUrl || '';
  if (url) {
    $('agyAuthUrl').href = url;
    $('agyAuthUrl').textContent = url;
    $('agyLoginBox').classList.remove('hidden');
    $('agyLoginMsg').textContent = 'Sign in and paste localhost redirect URL.';
  } else {
    $('agyLoginMsg').textContent = r.error || 'Install agy on VM first.';
  }
};

$('agySubmitCallbackBtn').onclick = async () => {
  const r = await api('/api/auth/forward-callback', { method: 'POST', body: JSON.stringify({ callbackUrl: $('agyCallbackUrl').value.trim() }) });
  $('agyLoginMsg').textContent = r.success ? 'OAuth Login Complete!' : (r.error || 'Failed');
  loadAgentsAndPool();
};

$('capturePoolBtn').onclick = async () => {
  const r = await api('/api/demon/pool/capture', { method: 'POST', body: '{}' });
  $('agyLoginMsg').textContent = `Captured ${r.captured || 0} local login(s) into Pool.`;
  loadAgentsAndPool();
};

$('poolSaveBtn').onclick = async () => {
  const r = await api('/api/demon/pool/upsert', { method: 'POST', body: JSON.stringify({
    provider: $('poolProv').value, label: $('poolLabel').value, env_var: $('poolEnvVar').value,
    priority: parseInt($('poolPriority').value || '1', 10), secret: $('poolSecret').value, enabled: true
  }) });
  $('poolMsg').textContent = r.success ? 'Account saved to Quota Pool.' : (r.error || 'Failed');
  $('poolSecret').value = '';
  loadAgentsAndPool();
};

$('poolResetBtn').onclick = async () => { await api('/api/demon/pool/reset-cooldown', { method: 'POST', body: '{}' }); loadAgentsAndPool(); };

$('saveSchedBtn').onclick = async () => {
  const res = await api('/api/demon/schedules/upsert', { method: 'POST', body: JSON.stringify({
    name: $('schedName').value, agent: $('schedAgent').value,
    at_time: $('schedAtTime').value.trim(), timezone: 'Asia/Kolkata',
    interval_minutes: parseInt($('schedMins').value || '0', 10),
    prompt: $('schedPrompt').value, enabled: true
  }) });
  $('schedMsg').textContent = res.success ? `Saved! Next run: ${res.schedule?.next_run_at || ''}` : (res.error || 'Failed');
  loadSchedulesAndReports();
};

$('connSaveBtn').onclick = async () => {
  const res = await api('/api/demon/connectors/upsert', { method: 'POST', body: JSON.stringify({
    name: $('connName').value, kind: $('connKind').value, endpoint: $('connEndpoint').value,
    secret: $('connSecret').value, secret_env: $('connSecretEnv').value, enabled: true
  }) });
  $('connMsg').textContent = res.success ? `Saved bridge (${res.connector.id})` : (res.error || 'Failed');
  $('connSecret').value = '';
  loadConnectors();
};

$('dispatchBtn').onclick = async () => {
  const r = await api('/api/demon/compute/dispatch', { method: 'POST', body: JSON.stringify({
    repo: $('computeRepo').value, task: $('computeTask').value, source_url: $('computeSrc').value,
    drive_dest: $('computeDest').value, command: $('computeCmd').value, chunk_size_mb: $('computeChunk').value || '0'
  }) });
  $('computeMsg').textContent = r.success ? `Dispatched to ${r.repo}` : (r.error || 'Failed');
  loadReposAndCompute();
};

$('syncSecretsBtn').onclick = async () => {
  const r = await api('/api/demon/compute/sync-secrets', { method: 'POST', body: '{}' });
  $('computeMsg').textContent = `Secrets synced=${r.synced || 0}, errors=${(r.errors || []).length}`;
};

$('addRepoBtn').onclick = async () => {
  await api('/api/demon/repos/upsert', { method: 'POST', body: JSON.stringify({ id: $('repoId').value, url: $('repoUrl').value, account: $('repoAccount').value, purpose: $('repoPurpose').value, branch: 'main', enabled: true }) });
  loadReposAndCompute();
};

$('driveGoBtn').onclick = () => { drivePath = $('drivePathInput').value.trim(); loadDrive(); };
$('driveUpBtn').onclick = () => { drivePath = drivePath.split('/').slice(0, -1).join('/'); $('drivePathInput').value = drivePath; loadDrive(); };
$('driveBackupBtn').onclick = async () => { const r = await api('/api/demon/storage/backup', { method: 'POST', body: '{}' }); $('driveMsg').textContent = r.success ? 'Backed up to 5TB Drive' : (r.error || 'Failed'); };
$('ctxBtn').onclick = async () => { const r = await api('/api/demon/context'); $('blueprintBox').textContent = r.markdown || ''; $('blueprintBox').classList.toggle('hidden'); };
$('upgradeBtn').onclick = async () => { const r = await api('/api/demon/cluster/upgrade', { method: 'POST', body: '{}' }); $('clusterMsg').textContent = r.message || r.error || 'Done'; };
$('rollbackBtn').onclick = async () => { const r = await api('/api/demon/cluster/rollback', { method: 'POST', body: '{}' }); $('clusterMsg').textContent = r.message || r.error || 'Done'; };

if (token) unlockApp(token);

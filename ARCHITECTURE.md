# DEAMON (Demon Agent) Architecture

Author & Operator: **X**
Primary Target Runtime: **Google Cloud Always Free (`e2-micro`, 1 GB RAM + 4 GB swap, 30 GB `pd-standard`, `us-central1`/`us-west1`/`us-east1`)** (`DEMON_DRIVE_MODE=api`)
Secondary / Optional Runtime: **2x Oracle Cloud Always Free AMD Micro VMs (`VM.Standard.E2.1.Micro`, 1 GB RAM each)**

---

## 1. System Topology (Super-Agent Boss + Pooled Failover + Cloud Workers)

```text
  [X's Phone: <200 KB Mobile PWA (6 Tabs + Live SSE Stream)]
         │  HTTPS via Cloudflare Tunnel (No public port 1234 exposed)
         ▼
┌──────────────────────────────────────────────────────────────────────┐
│ GCP e2-micro / VM-1: demon-prod (24/7 Control Brain — 1 GB + 4 GB Sw)│
│ • systemd: demon.service (Restart=always, RestartSec=4s)             │
│ • Selectable Main Boss (opencode | agy | claude | codex | dsh)       │
│ • Parallel Subagents w/ Isolated $HOME Sandboxes & Auto-Failover     │
│ • Unified Quota Pool (5–10+ accounts across all providers)           │
│ • 24/7 Autonomous Scheduler (~/.demon/schedules.json)                │
│ • Real-Time SSE Log Console (/api/demon/logs/stream + journald)      │
│ • $DEMON_BIN --ctl CLI + Full Local API Control for DEAMON itself    │
└──────────────────────────┬───────────────────────────────────────────┘
                           │ Dispatches general or Direct-to-Drive jobs
                           ▼
┌──────────────────────────────────────────────────────────────────────┐
│ Cloud Compute Layer (GitHub Actions: 2–3 Accounts, 20 Repositories) │
│ • `demon-compute-worker.yml` runs off-VM with 16 GB RAM runners      │
│ • Default chunk_size_mb=0 (no artificial limit; optional split >0)   │
│ • Uploads outputs straight to `gdrive:DEAMON` via `RCLONE_CONF_B64`  │
└──────────────────────────┬───────────────────────────────────────────┘
                           │ 0 bytes bulk traffic through GCP VM!
                           ▼
┌──────────────────────────────────────────────────────────────────────┐
│ Storage Layer: 5 TB Google Drive (`gdrive:DEAMON`)                   │
│ • Custom Google Cloud OAuth Client ID (`In Production` = non-expiring│
│ • Stores outputs, backups (including account_pool & schedules), logs │
└──────────────────────────────────────────────────────────────────────┘
```

## 2. Directory Layout

| Path | Purpose |
|---|---|
| `demon-core/` | Rebranded Go daemon, Super-Agent Boss orchestrator, `pkg/pool` (5–10+ account failover & `$HOME` sandboxes), `pkg/logs` (live SSE bus), `pkg/demonctl` (`--ctl` CLI), 20-repo compute dispatcher, cluster controller, 5 TB Drive storage manager, and `< 200 KB` Mobile PWA |
| `mobile-pwa/` | Documentation & live hot-override guide for the Mobile PWA (`demon-core/pkg/pwa/web/`) |
| `repos/` | 20-repository & 2–3 GitHub-account registry (`repos.yaml`, `accounts.example.yaml`, `secrets.example.env`) |
| `scripts/` | Multi-repo fleet automation (`sync_workers.sh`) to push `RCLONE_CONF_B64` & worker workflows |
| `infra/` | GCP Always Free (`GCP_E2_GUIDE.md`), Oracle 2-VM (`ORACLE_2VM_GUIDE.md`), `setup-vm.sh`, `systemd` units, and Cloudflare Tunnel config |
| `.github/workflows/` | Cloud compilation & tests (`build-demon.yml`) and general/Direct-to-Drive worker (`demon-compute-worker.yml`) |
| `LICENSE` | Combined license: exclusive ownership & private-use declaration by X + upstream GPL-3.0 compliance |

## 3. Core API Surface (Protected by `X-Demon-Token` / `Bearer` / Framed Header)

| Endpoint | Function |
|---|---|
| `GET /app/` | Serves the `< 200 KB` installable Mobile PWA (6 tabs: Boss, Logs, Repos, Pool, Drive, VM) |
| `GET/POST /api/demon/boss` | Gets or persists Main Boss choice (`opencode`/`agy`/`claude`/`codex`/`dsh`/`auto`), model, parallel limit, & auto-failover |
| `GET /api/demon/agents` | Lists Main Boss and all subagents with pooled account readiness counters |
| `GET/POST /api/demon/tasks` · `POST /api/demon/tasks/batch` · `POST /api/demon/tasks/abort` | Launches single or parallel multi-subagent batch tasks with automatic 429 quota failover & task persistence |
| `GET/POST /api/demon/pool/*` | Lists, upserts, captures local logins, imports AGY logins, resets cooldowns, and removes pooled accounts |
| `GET/POST /api/demon/schedules/*` | Lists, creates, runs now, or removes 24/7 recurring scheduled tasks |
| `GET /api/demon/logs/recent` · `GET /api/demon/logs/stream` | Recent logs (+ optional `systemd=1`) and live SSE event stream (`X-Demon-Token` header auth) |
| `GET/POST /api/demon/repos/*` | Lists, edits, and syncs all 20 repositories (`acct1`..`acct3`) via ephemeral `GIT_ASKPASS` |
| `POST /api/demon/compute/dispatch` · `sync-secrets` · `runs` · `collect` | Triggers cloud workers (`chunk_size_mb=0` default = no split limit), pushes `RCLONE_CONF_B64`, and polls runs |
| `GET/POST /api/demon/cluster/*` | Live VM RAM/Swap, VM-2 clone sync, binary self-upgrade (`--mode-json` + `.prev`), and rollback |
| `GET/POST /api/demon/storage/*` | 5 TB Drive status (`DEMON_DRIVE_MODE=api`), browser (`rclone lsjson`), and encrypted state backup |
| `GET/POST /api/demon/context` | Returns or syncs `~/.demon/DEMON_SYSTEM.md` live self-awareness snapshot |
| `POST /api/agy/accounts/import` · `/api/auth/*` | Instant `jetski-standalone-oauth-token` JSON import and headless OAuth callback relay (auto-synced to pool) |

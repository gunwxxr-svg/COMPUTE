# DEAMON (Demon Agent) Architecture

Author & Operator: **X**
Primary Target Runtime: **Google Cloud Always Free (`e2-micro`, 1 GB RAM + 4 GB swap, 30 GB `pd-standard`, `us-central1`/`us-west1`/`us-east1`)** (`DEMON_DRIVE_MODE=api`)
Secondary / Optional Runtime: **2x Oracle Cloud Always Free AMD Micro VMs (`VM.Standard.E2.1.Micro`, 1 GB RAM each)**

---

## 1. System Topology (Zero-VM-Egress Direct-to-Drive)

```text
  [X's Phone: <200 KB Mobile PWA]
         │  HTTPS via Cloudflare Tunnel (No public port 1234 exposed)
         ▼
┌──────────────────────────────────────────────────────────────────────┐
│ GCP e2-micro / VM-1: demon-prod (24/7 Control Brain — 1 GB + 4 GB Sw)│
│ • systemd: demon.service (DEMON_NODE_ROLE=gcp-e2-brain, auto-restart)│
│ • Mobile PWA server (/app/) — < 35 KB embedded + hot override        │
│ • Main Agent & Subagent Orchestrator (agy, claude, codex, opencode)  │
│ • 20-Repo + 3-Account Registry (repos/repos.yaml, acct1..acct3)      │
│ • Atomic Round-Robin Compute Dispatcher (/api/demon/compute/*)       │
│ • Storage API Mode (DEMON_DRIVE_MODE=api — 0 bytes FUSE traffic)     │
└──────────────────────────┬───────────────────────────────────────────┘
                           │ Dispatches tiny workflow_dispatch JSON (~1 KB)
                           ▼
┌──────────────────────────────────────────────────────────────────────┐
│ Cloud Compute Layer (GitHub Actions: 2–3 Accounts, 20 Repositories) │
│ • `demon-compute-worker.yml` runs off-VM with 16 GB RAM runners      │
│ • Downloads/builds output -> splits into 20–30 MB chunks (`split`)   │
│ • Uploads each chunk directly via `rclone move` (RCLONE_CONF_B64)    │
│ • Deletes each chunk immediately (stays well inside 14 GB runner disk│
└──────────────────────────┬───────────────────────────────────────────┘
                           │ 0 bytes through GCP VM! (saves 1 GB egress)
                           ▼
┌──────────────────────────────────────────────────────────────────────┐
│ Storage Layer: 5 TB Google Drive (`gdrive:DEAMON`)                   │
│ • Custom Google Cloud OAuth Client ID (`In Production` = non-expiring│
│ • Receives chunked outputs, tiny agent logs, and state backups       │
└──────────────────────────────────────────────────────────────────────┘

  [Optional Oracle / Secondary VM-2: demon-clone (when VM2_HOST is set)]
   └─ Stages branch `Deamon` upgrades & `/api/health` canary checks
      before atomically swapping VM-1 `/opt/demon/demon` (with `.prev`).
```

## 2. Directory Layout

| Path | Purpose |
|---|---|
| `demon-core/` | Rebranded Go daemon, agent supervisors, 20-repo registry, round-robin compute dispatcher, optional 2-VM cluster controller, API-mode & FUSE 5 TB Drive storage manager, orchestrator, and embedded PWA |
| `mobile-pwa/` | Documentation & live hot-override guide for the `< 200 KB` Mobile PWA (`demon-core/pkg/pwa/web/`) |
| `repos/` | 20-repository & 2–3 GitHub-account registry (`repos.yaml`, `accounts.example.yaml`, `secrets.example.env`) |
| `scripts/` | Multi-repo fleet automation (`sync_workers.sh`) to push `RCLONE_CONF_B64` & worker workflows |
| `infra/` | GCP Always Free (`GCP_E2_GUIDE.md`), Oracle 2-VM (`ORACLE_2VM_GUIDE.md`), `setup-vm.sh`, `systemd` units, and Cloudflare Tunnel config |
| `.github/workflows/` | Cloud compilation (`build-demon.yml`) and Direct-to-Drive chunked worker (`demon-compute-worker.yml`) |
| `LICENSE` | Combined license: exclusive ownership & private-use declaration by X + upstream GPL-3.0 compliance |

## 3. Core API Surface (Protected by `X-Demon-Token` / `Bearer` / Framed Header)

| Endpoint | Function |
|---|---|
| `GET /app/` | Serves the `< 200 KB` installable Mobile PWA (public GET shell; API calls require token) |
| `GET /api/demon/agents` | Lists Main Agent and all subagents (`agy`, `claude`, `codex`, `opencode`, `dsh`, `shell`) |
| `GET/POST /api/demon/tasks` | Lists or launches tasks on Main Agent or any specific Subagent |
| `POST /api/demon/tasks/abort` | Aborts a running task |
| `GET /api/demon/repos` | Lists all 20 repositories, account mapping (`acct1`..`acct3`), token presence, and missions |
| `POST /api/demon/repos/upsert` | Adds or updates a repository entry in `repos/repos.yaml` |
| `POST /api/demon/repos/sync` | Clones or pulls a repo via ephemeral `GIT_ASKPASS` |
| `POST /api/demon/compute/dispatch` | Triggers `workflow_dispatch` (`source_url`, `drive_dest`, `chunk_size_mb`, `command`, `account`/`auto` round-robin) |
| `POST /api/demon/compute/sync-secrets` | Pushes base64 `RCLONE_CONF_B64` secret to all enabled worker repositories via GitHub API |
| `GET /api/demon/compute/runs` | Polls recent GitHub Actions runs across configured repos |
| `POST /api/demon/compute/collect` | Downloads tiny logs/artifacts when explicitly needed (avoid bulk downloads on GCP `e2-micro`) |
| `GET /api/demon/cluster/status` | Live VM-1 (+ optional VM-2) RAM/Swap, version, uptime, and health |
| `POST /api/demon/cluster/clone-sync` | Syncs branch `Deamon` to VM-2 over SSH (if VM-2 configured) |
| `POST /api/demon/cluster/upgrade` | Downloads latest GitHub Actions build, tests on VM-2 canary (or direct atomic swap in single-VM mode), with `.prev` backup |
| `POST /api/demon/cluster/rollback` | Restores VM-1 `/opt/demon/demon.prev` and restarts |
| `GET /api/demon/storage/status` | Checks local VM disk + 5 TB Google Drive (`rclone about` in API mode or FUSE mount) |
| `GET /api/demon/storage/files` | Browses `gdrive:DEAMON` via `rclone lsf` (`DEMON_DRIVE_MODE=api`) or `/mnt/demon-drive` |
| `POST /api/demon/storage/backup` | Backs up AGY tokens, `.demon/`, and `repos.yaml` via `rclone copyto` (or FUSE mount) |
| `GET /api/demon/context` | Returns live self-awareness markdown snapshot |
| `POST /api/agy/accounts/import` | Imports `jetski-standalone-oauth-token` JSON directly for instant headless AGY sign-in |
| `POST /api/auth/start-login` | Starts AGY Google OAuth and captures login URL |
| `POST /api/auth/forward-callback` | Replays `http://localhost:<port>/...` redirect callback onto VM-1 |

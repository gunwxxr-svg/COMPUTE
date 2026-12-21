# DEAMON (Demon Agent) Architecture

Author & Operator: **X**
Target Runtime: **2x Oracle Cloud Always Free AMD Micro VMs (`VM.Standard.E2.1.Micro`, 1 GB RAM each)**

---

## 1. System Topology

```text
  [X's Phone: <200 KB Mobile PWA]
         │  HTTPS via Cloudflare Tunnel (No public port 1234 exposed)
         ▼
┌──────────────────────────────────────────────────────────────────────┐
│ VM-1: demon-prod (24/7 Primary Brain — 1 GB RAM + 4 GB Swap)         │
│ • systemd: demon.service (auto-restart, memory-capped)               │
│ • Mobile PWA server (/app/) — ~28 KB embedded + hot override         │
│ • Main Agent & Subagent Orchestrator (agy, claude, codex, opencode)  │
│ • 20-Repo + 2-Account Registry (repos/repos.yaml + /etc/demon/)      │
│ • GitHub Actions Compute Dispatcher (/api/demon/compute/*)           │
│ • 5 TB Google Drive mount (/mnt/demon-drive via rclone)              │
└──────────────────────────┬───────────────────────────────────────────┘
                           │ Private SSH / Tailscale (VM2_HOST)
                           ▼
┌──────────────────────────────────────────────────────────────────────┐
│ VM-2: demon-clone (Clone / Canary / Self-Upgrade Sandbox — 1 GB RAM) │
│ • Clones/syncs branch `Deamon` from main COMPUTE repository          │
│ • Receives newly compiled `demon-linux-amd64` from GitHub Actions    │
│ • Runs `--mode-json`, systemd restart & `/api/health` verification   │
│ • Only after VM-2 passes does VM-1 swap `/opt/demon/demon` (.prev)   │
└──────────────────────────────────────────────────────────────────────┘
                           │
                           ▼
┌──────────────────────────────────────────────────────────────────────┐
│ Cloud Compute Layer (GitHub Actions: 4 vCPU, 16 GB RAM workers)      │
│ • Account 1 + Account 2 across 20 repositories                       │
│ • Compiles `demon` binary + runs heavy CI/compute tasks off-VM       │
│ • Artifacts downloaded to `/mnt/demon-drive/artifacts/` (5 TB Drive) │
└──────────────────────────────────────────────────────────────────────┘
```

## 2. Directory Layout

| Path | Purpose |
|---|---|
| `demon-core/` | Rebranded Go daemon, agent supervisors, 20-repo registry, compute dispatcher, 2-VM cluster controller, 5 TB Drive storage manager, orchestrator, and embedded PWA |
| `mobile-pwa/` | Documentation & live hot-override guide for the `< 200 KB` Mobile PWA (`demon-core/pkg/pwa/web/`) |
| `repos/` | 20-repository & 2-GitHub-account registry (`repos.yaml`, `accounts.example.yaml`, `secrets.example.env`) |
| `infra/` | Oracle Cloud 2-VM setup scripts, `systemd` unit, Cloudflare Tunnel config, and full operator guide |
| `.github/workflows/` | Cloud compilation (`build-demon.yml`) and reusable worker template (`demon-compute-worker.yml`) |
| `LICENSE` | Combined license: exclusive ownership & private-use declaration by X + upstream GPL-3.0 compliance |

## 3. Core API Surface (Protected by `X-Demon-Token` / `Bearer` / Framed Header)

| Endpoint | Function |
|---|---|
| `GET /app/` | Serves the `< 200 KB` installable Mobile PWA (public GET shell; API calls require token) |
| `GET /api/demon/agents` | Lists Main Agent and all subagents (`agy`, `claude`, `codex`, `opencode`, `dsh`, `shell`) |
| `GET/POST /api/demon/tasks` | Lists or launches tasks on Main Agent or any specific Subagent |
| `POST /api/demon/tasks/abort` | Aborts a running task |
| `GET /api/demon/repos` | Lists all 20 repositories, account mapping, token presence, and missions |
| `POST /api/demon/repos/upsert` | Adds or updates a repository entry in `repos/repos.yaml` |
| `POST /api/demon/repos/sync` | Clones or pulls a repo via ephemeral `GIT_ASKPASS` |
| `POST /api/demon/compute/dispatch` | Triggers GitHub Actions `workflow_dispatch` on any/auto worker repo |
| `GET /api/demon/compute/runs` | Polls recent GitHub Actions runs across configured repos |
| `POST /api/demon/compute/collect` | Downloads run artifacts straight into `/mnt/demon-drive/artifacts/` |
| `GET /api/demon/cluster/status` | Live VM-1 + VM-2 RAM/Swap, version, uptime, and health |
| `POST /api/demon/cluster/clone-sync` | Syncs branch `Deamon` to VM-2 over SSH |
| `POST /api/demon/cluster/upgrade` | Downloads latest GitHub Actions build, tests on VM-2 canary, promotes VM-1 with `.prev` backup |
| `POST /api/demon/cluster/rollback` | Restores VM-1 `/opt/demon/demon.prev` and restarts |
| `GET /api/demon/storage/status` | Checks local VM disk + 5 TB Google Drive `rclone` mount |
| `GET /api/demon/storage/files` | Browses `/mnt/demon-drive` |
| `POST /api/demon/storage/backup` | Backs up AGY tokens, `.demon/`, and `repos.yaml` to `/mnt/demon-drive/backups/` |
| `GET /api/demon/context` | Returns live self-awareness markdown snapshot |
| `POST /api/agy/accounts/import` | Imports `jetski-standalone-oauth-token` JSON directly for instant headless AGY sign-in |
| `POST /api/auth/start-login` | Starts AGY Google OAuth and captures login URL |
| `POST /api/auth/forward-callback` | Replays `http://localhost:<port>/...` redirect callback onto VM-1 |

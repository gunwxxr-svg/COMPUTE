# DEAMON (Demon Agent)

**Autonomous 24/7 Super-Agent by X** — built for **Google Cloud Always Free (`e2-micro` 1 GB RAM VM)** (or Oracle Always Free VMs), **5–10+ Pooled Agent Accounts with Auto-Failover**, **20 GitHub repositories across 2–3 accounts (`acct1`, `acct2`, `acct3`)**, **5 TB Google Drive** storage via `rclone`, and an embedded **< 200 KB Mobile PWA** with real-time streaming logs.

## Highlights
- **Selectable Main Boss (`opencode`, `agy`, `claude`, `codex`, `dsh`, `shell`):** Choose your Super-Agent Boss directly from Mobile PWA or `demon --ctl boss <agent>`. Main Boss orchestrates parallel subagents (`POST /api/demon/tasks/batch`), manages cloud compute, schedules 24/7 jobs, and self-upgrades.
- **Unified Multi-Account Quota Pool & Auto-Failover:** Pool **5–10+ accounts** across `opencode`, `agy` (Google), `claude`, `codex`, `dsh`, and `github`. Each account runs in an isolated sandbox `$HOME` (`~/.demon/sandboxes/`) so parallel subagents never collide; on any `429` / quota limit, DEAMON cools down the exhausted account, switches to the next healthy one, and retries automatically.
- **Live Streaming Logs & 24/7 Scheduler:** Real-time SSE log console (`/api/demon/logs/stream` + `journalctl`) and persistent recurring scheduler (`~/.demon/schedules.json`) running continuously under `systemd`.
- **GCP `e2-micro` Zero-Egress Brain + Unrestricted Cloud Workers:** Compiles in GitHub Actions, keeps **0 bytes** of bulk traffic on VM-1 (`DEMON_DRIVE_MODE=api`), and runs any general cloud automation/download (`chunk_size_mb=0` = no split/limit by default; optional splitting when desired) straight to `gdrive:DEAMON` via `RCLONE_CONF_B64`.
- **Full Self-Control (`$DEMON_BIN --ctl`):** Every spawned agent inherits `$DEMON_BIN`, `$DEMON_API_URL`, and `$DEMON_TOKEN` plus `~/.demon/DEMON_SYSTEM.md` so DEAMON has full control over its architecture, pool, repos, workers, Drive, schedules, and self-upgrades.

## Quick Start
- **Google Cloud Always Free (`e2-micro` Zero-Billing-Trap + Direct-to-Drive Setup):** [`infra/GCP_E2_GUIDE.md`](infra/GCP_E2_GUIDE.md)
- **Oracle Cloud 2-VM Always Free Setup:** [`infra/ORACLE_2VM_GUIDE.md`](infra/ORACLE_2VM_GUIDE.md)
- **Architecture & Local Control API:** [`ARCHITECTURE.md`](ARCHITECTURE.md)

# DEAMON (Demon Agent)

**Autonomous 24/7 Super-Agent by X** — built for **Google Cloud Always Free (`e2-micro` 1 GB RAM VM)** (or Oracle Always Free VMs), **20 GitHub repositories across 2–3 accounts (`acct1`, `acct2`, `acct3`)** for cloud compute, **5 TB Google Drive** Direct-to-Drive chunked storage via `rclone`, and an embedded **< 200 KB Mobile PWA** for direct control of the Main Agent and every Subagent (`agy`, `claude`, `codex`, `opencode`, `dsh`, `shell`).

## Highlights
- **Zero Android / Termux Bloat:** Stripped down strictly to a high-efficiency Linux `amd64` server + embedded PWA (< 35 KB).
- **GCP `e2-micro` Zero-Egress Control Brain (`DEMON_DRIVE_MODE=api`):** Compiles in GitHub Actions, runs 24/7 on **1x GCP Always Free `e2-micro`** (`4 GB` swap + `30 GB pd-standard`, Cloudflare Tunnel HTTPS), and keeps **0 bytes** of bulk downloads/uploads flowing through the VM (preserving GCP's 1 GB/month free egress limit).
- **20-Repo Direct-to-Drive Chunked Workers:** Dispatches round-robin across `acct1`–`acct3`, splits large outputs/videos into **20–30 MB chunks** inside GitHub Actions runners, and uploads directly into `gdrive:DEAMON` using encrypted `RCLONE_CONF_B64` pushed via [`scripts/sync_workers.sh`](scripts/sync_workers.sh) or the PWA button.
- **Seamless Headless AGY Login:** Supports direct `~/.gemini/jetski-standalone-oauth-token` JSON import (`POST /api/agy/accounts/import`), multi-account switching, and Mobile PWA Google OAuth callback forwarding.
- **5 TB Google Drive Layer:** On GCP `e2-micro`, DEAMON queries and backs up tiny state via `rclone` API/CLI on demand; optional `/mnt/demon-drive` VFS FUSE mounting and VM-2 (`demon-clone`) self-upgrade staging remain supported for Oracle 2-VM deployments.

## Quick Start
- **Google Cloud Always Free (`e2-micro` Zero-Billing-Trap + Direct-to-Drive Setup):** [`infra/GCP_E2_GUIDE.md`](infra/GCP_E2_GUIDE.md)
- **Oracle Cloud 2-VM Always Free Setup:** [`infra/ORACLE_2VM_GUIDE.md`](infra/ORACLE_2VM_GUIDE.md)
- **Architecture & Local Control API:** [`ARCHITECTURE.md`](ARCHITECTURE.md)

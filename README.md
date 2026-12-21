# DEAMON (Demon Agent)

**Autonomous 24/7 Super-Agent by X** — built for **2x Oracle Cloud Always Free 1 GB AMD Micro VMs**, **20 GitHub repositories across 2 accounts** for cloud compute, **5 TB Google Drive** storage via `rclone`, and an embedded **< 200 KB Mobile PWA** for direct control of the Main Agent and every Subagent (`agy`, `claude`, `codex`, `opencode`, `dsh`, `shell`).

## Highlights
- **Zero Android / Termux Bloat:** Stripped down strictly to a high-efficiency Linux `amd64` server + embedded PWA (~28 KB).
- **1 GB RAM Safe:** Compiles in GitHub Actions (`16 GB RAM`), runs natively on VM-1 with `4 GB` swap + ~35 MB idle daemon footprint, and offloads heavy work to 20 GitHub Actions worker repos.
- **2-VM Self-Upgrade Loop:** Upgrades always stage and health-check on **VM-2 (`demon-clone`)** before atomically swapping **VM-1 (`demon-prod`)** with `.prev` instant rollback.
- **Seamless Headless AGY Login:** Supports direct `~/.gemini/jetski-standalone-oauth-token` JSON import (`POST /api/agy/accounts/import`), multi-account switching, and Mobile PWA Google OAuth callback forwarding.
- **5 TB Google Drive Layer:** Mounts `/mnt/demon-drive` via `rclone` with bounded VFS cache so artifacts, backups, and long-term memory never fill the VM's boot disk.

## Quick Start
Read the complete step-by-step setup & deployment manual in [`infra/ORACLE_2VM_GUIDE.md`](infra/ORACLE_2VM_GUIDE.md).

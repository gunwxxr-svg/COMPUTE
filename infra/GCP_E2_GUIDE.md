# DEAMON — Google Cloud Always Free (`e2-micro`) + Direct-to-Drive Setup Guide

This guide configures **Google Cloud `e2-micro`** as your **$0 / month 24/7 Brain VM**, paired with **2–3 GitHub accounts (20 worker repos)** uploading **20–30 MB chunks directly to your 5 TB Google Drive** (`0 bytes` of video traffic touching the GCP VM!).

---

## ⚠️ 5 Golden Rules to Keep GCP Billing Strictly `$0.00`

1. **Always Free Region ONLY:** Select **`us-central1` (Iowa)**, **`us-west1` (Oregon)**, or **`us-east1` (South Carolina)**.
2. **Machine Type:** **`e2-micro`** (2 shared vCPU, 1 GB RAM) — **ONLY 1 instance** running 24/7 (~744 hrs/month limit).
3. **Boot Disk:** **`Standard persistent disk`** (HDD, up to **30 GB**). *NEVER pick Balanced or SSD (`pd-balanced`/`pd-ssd`), or Google bills storage!*
4. **No Reserved Static External IPv4:** Keep **Ephemeral IP** (or External IP = **None** if using Cloud NAT isn't needed — note: outbound internet to GitHub/Cloudflare needs an ephemeral IPv4 or Cloud NAT; **keep the default Ephemeral IPv4** while the VM stays running 24/7 in an Always Free US region, and **NEVER promote it to a Static Reserved IP or leave a VM stopped with a static IP**).
5. **1 GB/month Egress Cap:** Keep `DEMON_DRIVE_MODE=api` (no FUSE `rclone mount`!) and NEVER download videos/large files onto the `e2-micro` VM itself. All video/file downloads + chunked uploads run inside **GitHub Actions workers → Google Drive directly**. Set a **$1 Budget Alert** under **Billing → Budgets & alerts**.

---

## Step 1: Create the `e2-micro` VM (`console.cloud.google.com`)

1. Enable **Compute Engine API** in your GCP project.
2. Go to **Compute Engine → VM instances → Create Instance**:
   - **Name:** `demon-brain`
   - **Region:** `us-central1` *(or `us-west1` / `us-east1`)*
   - **Machine configuration:** Series **E2** → Machine type **`e2-micro`**
   - **Boot disk → Change:**
     - **OS:** **Ubuntu** → **Ubuntu 24.04 LTS Minimal (`x86_64`)**
     - **Boot disk type:** **`Standard persistent disk`** *(CRITICAL!)*
     - **Size (GB):** **`30`**
   - **Firewall:** Leave HTTP (`80`) and HTTPS (`443`) **unchecked** (Cloudflare Tunnel gives HTTPS with zero open ports!).
3. Click **Create**.

---

## Step 2: Setup Custom Google Cloud Drive API OAuth (`In Production`)

Never use `rclone`'s shared default Client ID (it gets rate-limited), and never leave your own app in **Testing** mode (tokens expire every **7 days**!):

1. In [Google Cloud Console](https://console.cloud.google.com/) → **APIs & Services → Library** → enable **Google Drive API**.
2. Go to **APIs & Services → OAuth consent screen**:
   - Choose **External** → fill App Name (`DEAMON Drive`) and your email → Save.
   - Click **Audience / OAuth consent screen** → **`Publish App` → `In Production`**. *(For personal use under 100 users, you do NOT need to submit for Google Verification — this single click stops the 7-day token expiry!)*
3. Go to **APIs & Services → Credentials → Create Credentials → OAuth client ID**:
   - Application type: **Desktop app** → copy **Client ID** and **Client Secret**.

---

## Step 3: Bootstrap GCP VM & Configure `rclone`

Open SSH in browser (or `gcloud compute ssh demon-brain`) and run:

```bash
git clone -b Deamon https://github.com/gunwxxr-svg/COMPUTE.git ~/COMPUTE
cd ~/COMPUTE
bash infra/setup-vm.sh gcp
```

Configure `rclone` (enter your custom Google Cloud **Client ID** & **Client Secret** when asked):
```bash
rclone config
# n -> Name: gdrive -> Storage: drive -> paste client_id & client_secret
# scope: 1 (Full access) -> auto config: n (use `rclone authorize "drive" "<id>" "<secret>"` on phone/PC)
rclone mkdir gdrive:DEAMON/daily
rclone about gdrive:
```

---

## Step 4: Deploy Cloud-Built `demon` Binary & Multi-Account Secrets

1. Download the `demon-linux-amd64` binary built by GitHub Actions (`.github/workflows/build-demon.yml`):
   ```bash
   gh auth login
   gh run download --repo gunwxxr-svg/COMPUTE -n demon-linux-amd64 -D /tmp
   sudo mv /tmp/demon-linux-amd64 /opt/demon/demon
   sudo chmod 755 /opt/demon/demon
   /opt/demon/demon --mode-json
   ```
2. Edit `/etc/demon/secrets.env` (`nano /etc/demon/secrets.env`):
   - Note your 12-char `DEMON_TOKEN` (used to unlock Mobile PWA)
   - Fill **`GH_TOKEN_ACCT1`**, **`GH_TOKEN_ACCT2`**, **`GH_TOKEN_ACCT3`**
   - Verify `DEMON_DRIVE_MODE=api` and `DEMON_RCLONE_REMOTE=gdrive:DEAMON`
3. Start DEAMON 24/7:
   ```bash
   sudo systemctl restart demon
   curl -s http://127.0.0.1:1234/api/health
   ```

---

## Step 5: Sync `RCLONE_CONF_B64` & Worker Workflow to All 20 Repos (Across 2–3 Accounts)

1. Fill in `~/COMPUTE/repos/repos.yaml` with your real GitHub repo URLs (`acct1`, `acct2`, `acct3`).
2. Push your `rclone.conf` as an encrypted GitHub Actions secret (`RCLONE_CONF_B64`) AND deploy `.github/workflows/demon-compute-worker.yml` into all configured worker repos in **one command**:
   ```bash
   bash ~/COMPUTE/scripts/sync_workers.sh --workflows
   ```
   *(You can also re-push `RCLONE_CONF_B64` anytime from Mobile PWA → **20 Repos → Push Rclone Secret to All Repos**.)*

---

## Step 6: Launch Mobile PWA (`< 200 KB`), Select Main Boss & Pool Your Accounts

1. **Permanent 24/7 Tunnel (Recommended) or Quick Tunnel:**
   - **24/7 Auto-Restart Named Tunnel:** Configure `infra/cloudflared-config.example.yml` -> `/etc/cloudflared/config.yml` and run `sudo cloudflared service install` so your HTTPS domain never changes even after VM maintenance reboots.
   - **Quick test tunnel:** `tmux new -s tunnel 'cloudflared tunnel --url http://127.0.0.1:1234'`
2. Open `https://<tunnel-url>/app/` on your phone → unlock with `DEMON_TOKEN` → **Install App / Add to Home Screen**.
3. **Select Main Boss & Pool 5–10+ Accounts:**
   - In **Boss** tab: pick your Main Boss (`opencode`, `agy`, `claude`, `codex`, `dsh`, or `auto`), check **Auto-Failover**, set **Parallel** limit, and optionally add a standing **24/7 Scheduler** mission.
   - In **Pool** tab: add 5–10+ keys/tokens across providers (`opencode`, `agy`, `claude`, `codex`, `dsh`) — AGY logins auto-sync into the failover pool, and quota hits rotate automatically across healthy accounts.
4. **Repos / Cloud Compute (`Split MB = 0` = No Forced Limit):**
   - Keep **Split MB = `0`** for normal full uploads/automation; only set a split size (e.g. `25`) if you explicitly want huge media files chunked before `rclone move`.

> **Self-Upgrade Note:** DEAMON Boss (`$DEMON_BIN --ctl upgrade`) or the **VM** tab downloads verified GitHub Actions builds, checks `--mode-json`, backs up `/opt/demon/demon.prev`, swaps atomically, and restarts cleanly via `systemd`!

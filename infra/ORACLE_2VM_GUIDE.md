# DEAMON — Complete Oracle Cloud 2-VM (1GB AMD Micro) & Deployment Guide

This guide walks you step by step through creating **2 free 1 GB Oracle AMD Micro VMs**, linking them together, mounting your **5 TB Google Drive**, signing into **AGY / Claude / Codex / OpenCode** headlessly, and installing the **< 200 KB Mobile PWA**.

---

## Step 1: Create 2x Free Oracle AMD Micro VMs (`cloud.oracle.com`)

Log into your Oracle Cloud Console → **☰ Menu → Compute → Instances → Create Instance**. Repeat this **twice** (`demon-prod` for VM-1, and `demon-clone` for VM-2):

| Setting in Oracle Console | Exact Selection (Must Keep Always Free) |
|---|---|
| **Name** | Instance 1: `demon-prod` · Instance 2: `demon-clone` |
| **Placement** | Keep default Availability Domain (AD-1 / AD-2 / AD-3) |
| **Image** | Click **Change Image** → **Canonical Ubuntu** → **Ubuntu 24.04 Minimal** *(uses lowest RAM on 1GB VM!)* |
| **Shape** | Click **Change Shape** → **Specialty and previous generation** → **AMD** → **`VM.Standard.E2.1.Micro`** *(1/8 OCPU, 1 GB RAM — Always Free eligible, up to 2 VMs free)* |
| **Networking** | Create or select existing VCN + Public Subnet → **Assign a public IPv4 address** (`Yes`) |
| **Add SSH keys** | Select **Generate a key pair for me** → **Download Private Key** (`.key`) AND **Download Public Key** (save safely on your phone/PC!) |
| **Boot volume** | Optional: check **Specify a custom boot volume size** → set **100 GB** per VM (total Always Free block/boot allowance is **200 GB** across your tenancy; 100 GB + 100 GB = 200 GB free!) |

Click **Create**. Once both show **Running**, note both Public IPv4 addresses:
- **VM-1 Public IP** (e.g., `140.x.x.1`)
- **VM-2 Public IP** (e.g., `140.x.x.2`)

> **Firewall note:** You do **NOT** need to open ports `1234` or `1235` in Oracle Security Lists because DEAMON uses **Cloudflare Tunnel** (`cloudflared`) for HTTPS Mobile PWA access and **Tailscale** (or SSH) for VM-1 ↔ VM-2 communication. Only port `22` (SSH) needs to remain open.

---

## Step 2: Connect via SSH & Link VM-1 ↔ VM-2 Privately

From Termux or your PC:
```bash
chmod 600 ~/Downloads/ssh-key-*.key
ssh -i ~/Downloads/ssh-key-*.key ubuntu@<VM1_PUBLIC_IP>
```

On **BOTH VM-1 and VM-2**, install Tailscale (recommended so VM-1 and VM-2 talk over private encrypted `100.x.x.x` IPs with zero open firewall ports):
```bash
curl -fsSL https://tailscale.com/install.sh | sh
sudo tailscale up
tailscale ip -4   # Note VM-2's 100.x.x.x Tailscale IP!
```

Now on **VM-1 only**, create a passwordless SSH key so VM-1 can push canary builds & clone syncs to **VM-2**:
```bash
sudo mkdir -p /etc/demon
sudo ssh-keygen -t ed25519 -N "" -f /etc/demon/vm2_ed25519
sudo chown ubuntu:ubuntu /etc/demon/vm2_ed25519*
cat /etc/demon/vm2_ed25519.pub
```
Copy that single `ssh-ed25519 ...` line, SSH into **VM-2**, and paste it into `~/.ssh/authorized_keys`:
```bash
echo "PASTE_PUBLIC_KEY_HERE" >> ~/.ssh/authorized_keys
chmod 600 ~/.ssh/authorized_keys
```
Test from VM-1: `ssh -i /etc/demon/vm2_ed25519 ubuntu@<VM2_TAILSCALE_IP> hostname` → should print `demon-clone` without asking for a password!

---

## Step 3: Clone Repo & Bootstrap Both VMs

Run on **BOTH VM-1 and VM-2** (note `prod` on VM-1, `clone` on VM-2):

```bash
git clone -b Deamon https://github.com/gunwxxr-svg/COMPUTE.git ~/COMPUTE
cd ~/COMPUTE
# On VM-1:
bash infra/setup-vm.sh prod
# On VM-2:
# bash infra/setup-vm.sh clone
```

`setup-vm.sh` automatically configures:
1. **4 GB `/swapfile`** (`vm.swappiness=20`) so the 1 GB RAM VM never crashes under spikes.
2. `rclone`, `gh`, `cloudflared`, `tmux`, `git`, `jq`, `fuse3`.
3. `/etc/demon/secrets.env` (with an auto-generated 12-char `DEMON_TOKEN`) and `systemd` service `demon.service`.

---

## Step 4: Configure Secrets & Deploy the Cloud-Built `demon` Binary

Because compiling Go on a 1 GB VM causes OOM, **GitHub Actions builds `demon-linux-amd64` automatically** on every push to `Deamon` (`.github/workflows/build-demon.yml`).

On **VM-1** (and **VM-2**), download the compiled binary using GitHub CLI or PAT:
```bash
gh auth login   # Authenticate with Account 1 (or pass GH_TOKEN)
gh run download --repo gunwxxr-svg/COMPUTE -n demon-linux-amd64 -D /tmp
sudo mv /tmp/demon-linux-amd64 /opt/demon/demon
sudo chmod 755 /opt/demon/demon
/opt/demon/demon --mode-json
```

Now edit `/etc/demon/secrets.env` on **VM-1**:
```bash
nano /etc/demon/secrets.env
```
Fill in:
- `DEMON_TOKEN` — keep the generated 12-char token (or set your own 12-char alphanumeric token; **save this to unlock your Mobile PWA!**)
- `GH_TOKEN_ACCT1` — GitHub PAT (`repo` + `workflow` scopes) for Account 1
- `GH_TOKEN_ACCT2` — GitHub PAT (`repo` + `workflow` scopes) for Account 2
- `VM2_HOST=<VM2_TAILSCALE_IP>` (or VM-2's private OCI IP)
- `VM2_PORT=1234`
- `VM2_USER=ubuntu`
- `VM2_SSH_KEY=/etc/demon/vm2_ed25519`

Also run `demon` on **VM-2** with `--bind 0.0.0.0` (only reachable inside Tailscale/private subnet, or bind specifically to VM-2's Tailscale IP!) so VM-1 can probe `http://$VM2_HOST:1234/api/health`. On VM-2 edit `/etc/systemd/system/demon.service` to use `--bind <VM2_TAILSCALE_IP>` and run `sudo systemctl daemon-reload && sudo systemctl restart demon`.

Start DEAMON 24/7 on **VM-1**:
```bash
sudo systemctl restart demon
sudo systemctl status demon
curl -s http://127.0.0.1:1234/api/health
```

---

## Step 5: Install Agent CLIs on VM-1 (`agy`, `claude`, `codex`, `opencode`)

On **VM-1** (do not install unnecessary browsers/GUIs):
```bash
# 1. Antigravity (agy)
curl -fsSL https://antigravity.google/cli/install.sh | bash

# 2. Node.js 22 LTS (needed for Claude Code / Codex / OpenCode if used)
curl -fsSL https://deb.nodesource.com/setup_22.x | sudo -E bash -
sudo apt-get install -y nodejs
npm install -g @anthropic-ai/claude-code @openai/codex
curl -fsSL https://opencode.ai/install | bash

sudo systemctl restart demon
```

---

## Step 6: Headless AGY Login ("Local jesa seedha login") — 3 Easy Methods

On headless Linux (`amd64` Ubuntu VM), `agy` stores its Google OAuth login in **one single file**:
`~/.gemini/jetski-standalone-oauth-token` (and saved multi-account copies in `~/.gemini/demon-accounts/<email>.json`).

Because there is no desktop browser on VM-1, use **any** of these 3 methods:

### Method A (Fastest — Zero Browser Login Needed on VM!)
If you are **already signed into `agy` on your phone (Termux) or PC**, simply copy the JSON from `~/.gemini/jetski-standalone-oauth-token`:
1. In Termux on your phone, print your token:
   ```bash
   cat ~/.gemini/jetski-standalone-oauth-token
   ```
2. Open the DEAMON Mobile PWA → **AGY Auth** tab → **Method 1: Direct Token Import** → paste the JSON → tap **Import & Activate AGY**.
   *(Or from Termux directly via `curl` — `POST /api/agy/accounts/import`)*
3. Repeat for any other Google accounts you have saved in `~/.gemini/antigem-accounts/*.json` — DEAMON saves every account so you can switch with 1 tap!

### Method B (Browser OAuth Relay inside Mobile PWA)
1. Open DEAMON Mobile PWA → **AGY Auth** tab → tap **1. Start Google Login**.
2. Tap **2. Open Google Sign-In** and log into Google in your phone browser.
3. Google redirects to `http://localhost:<PORT>/oauth-callback?...` (the page shows connection refused — that's expected).
4. **Copy the full URL** from the browser address bar, paste it into step 3 inside the PWA, and tap **4. Complete AGY Sign-In**.

### Method C (Real Localhost Redirect via SSH Port Forward)
When starting login from a laptop/Termux SSH session, note the `<PORT>` in the `redirect_uri=http://localhost:<PORT>` parameter of the Google login link, open an SSH forward:
```bash
ssh -N -L <PORT>:127.0.0.1:<PORT> -i ~/Downloads/ssh-key-*.key ubuntu@<VM1_PUBLIC_IP>
```
Now completing Google login in your browser redirects straight to `localhost:<PORT>` and finishes automatically just like a local install!

---

## Step 7: Mount Your 5 TB Google Drive (`rclone`)

On **VM-1** (and optionally VM-2):
1. Run `rclone config` → `n` (New remote) → name it **`gdrive`** → choose **Google Drive** → follow prompts (use headless/remote auth or paste token from `rclone authorize "drive"` on your PC/phone).
2. Enable the 24/7 systemd mount (with a strict 2 GB local cache cap so VM-1's disk never fills):
   ```bash
   sudo systemctl enable --now rclone-drive
   df -h /mnt/demon-drive
   ```
3. In DEAMON Mobile PWA → **5TB Drive** tab → tap **Backup State Now** to verify `/mnt/demon-drive/backups/` works.

---

## Step 8: Open & Install the `< 200 KB` Mobile App (PWA)

Start a quick encrypted HTTPS tunnel on **VM-1**:
- **Quick temporary URL (for instant testing):**
  ```bash
  tmux new -s tunnel 'cloudflared tunnel --url http://127.0.0.1:1234'
  ```
  Copy the `https://....trycloudflare.com` URL printed in tmux.
- **Permanent custom domain URL (recommended for 24/7):**
  Create a free Cloudflare Zero Trust Tunnel (`cloudflared tunnel login` → `cloudflared tunnel create demon` → route `demon.yourdomain.com` to `http://127.0.0.1:1234`, see `infra/cloudflared-config.example.yml`).

On your phone:
1. Open `https://<your-tunnel-url>/app/` in Chrome (Android) or Safari (iOS).
2. Enter your 12-character `DEMON_TOKEN` from `/etc/demon/secrets.env` → **Unlock Console**.
3. Tap browser menu **⋮ → Install app / Add to Home Screen** — it installs a clean, fast `< 200 KB` native-feeling app icon right on your phone!

---

## Step 9: Populating Your 20 Repos & Running Self-Upgrades

1. Edit `~/COMPUTE/repos/repos.yaml` (or via PWA/API) with all **20 GitHub repository URLs**, `account: acct1` or `acct2`, and the exact `mission` for each repo.
2. Copy `.github/workflows/demon-compute-worker.yml` into your worker repos so DEAMON can trigger heavy cloud jobs via **20 Repos → Dispatch Compute** and download outputs straight into `/mnt/demon-drive/artifacts/`.
3. When DEAMON upgrades its own code and pushes to branch `Deamon`:
   - GitHub Actions compiles the new `demon-linux-amd64` artifact.
   - Tap **Canary Self-Upgrade** in the **2-VM** tab (or call `POST /api/demon/cluster/upgrade`).
   - VM-1 automatically pushes & verifies the build on **VM-2 (`demon-clone`)** first; only if VM-2 passes health checks does VM-1 swap `/opt/demon/demon` (backing up `/opt/demon/demon.prev` for instant rollback).

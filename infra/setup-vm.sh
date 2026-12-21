#!/usr/bin/env bash
# ==============================================================================
# DEAMON (Demon Agent) — Oracle Cloud 1GB AMD Micro VM Bootstrap Script
# Run on BOTH VM-1 (prod) and VM-2 (clone):
#   bash infra/setup-vm.sh prod
#   bash infra/setup-vm.sh clone
# ==============================================================================
set -euo pipefail

ROLE="${1:-prod}"
USER_NAME="${SUDO_USER:-$USER}"
HOME_DIR="$(eval echo "~$USER_NAME")"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

echo "============================================================"
echo "  DEAMON Oracle 1GB Micro VM Setup  |  Role: $ROLE ($USER_NAME)"
echo "============================================================"

# 1. Add 4GB Swap to prevent OOM crashes on 1GB RAM Oracle Micro VM
if [ ! -f /swapfile ]; then
  echo "[1/7] Creating 4GB swapfile..."
  sudo fallocate -l 4G /swapfile || sudo dd if=/dev/zero of=/swapfile bs=1M count=4096 status=progress
  sudo chmod 600 /swapfile
  sudo mkswap /swapfile
  sudo swapon /swapfile
  echo '/swapfile none swap sw 0 0' | sudo tee -a /etc/fstab >/dev/null
  echo 'vm.swappiness=20' | sudo tee /etc/sysctl.d/99-demon-swap.conf >/dev/null
  sudo sysctl -p /etc/sysctl.d/99-demon-swap.conf || true
else
  echo "[1/7] Swapfile already exists, skipping."
fi

# 2. Install base runtime tools (minimal RAM footprint)
echo "[2/7] Installing system packages..."
sudo apt-get update -y
sudo apt-get install -y curl git tmux unzip jq fuse3 ca-certificates gnupg

# Allow FUSE non-root mounts (needed for rclone /mnt/demon-drive)
if grep -q '^#user_allow_other' /etc/fuse.conf 2>/dev/null; then
  sudo sed -i 's/^#user_allow_other/user_allow_other/' /etc/fuse.conf
fi

# 3. Install rclone (for 5TB Google Drive) & GitHub CLI (gh)
echo "[3/7] Installing rclone & GitHub CLI..."
if ! command -v rclone >/dev/null 2>&1; then
  curl -fsSL https://rclone.org/install.sh | sudo bash
fi
if ! command -v gh >/dev/null 2>&1; then
  sudo mkdir -p -m 755 /etc/apt/keyrings
  curl -fsSL https://cli.github.com/packages/githubcli-archive-keyring.gpg | sudo tee /etc/apt/keyrings/githubcli-archive-keyring.gpg >/dev/null
  sudo chmod go+r /etc/apt/keyrings/githubcli-archive-keyring.gpg
  echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/githubcli-archive-keyring.gpg] https://cli.github.com/packages stable main" | sudo tee /etc/apt/sources.list.d/github-cli.list >/dev/null
  sudo apt-get update -y && sudo apt-get install -y gh
fi

# 4. Install cloudflared (HTTPS tunnel for Mobile PWA without exposing VM ports)
echo "[4/7] Installing cloudflared..."
if ! command -v cloudflared >/dev/null 2>&1; then
  curl -fsSL -o /tmp/cloudflared.deb https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-linux-amd64.deb
  sudo dpkg -i /tmp/cloudflared.deb
  rm -f /tmp/cloudflared.deb
fi

# 5. Prepare DEAMON directories & secrets template
echo "[5/7] Setting up /opt/demon, /etc/demon, /mnt/demon-drive..."
sudo mkdir -p /opt/demon /etc/demon /mnt/demon-drive
sudo chown -R "$USER_NAME:$USER_NAME" /opt/demon /mnt/demon-drive
mkdir -p "$HOME_DIR/projects" "$HOME_DIR/.demon" "$HOME_DIR/.demon_bridge" "$HOME_DIR/.gemini"

if [ ! -f /etc/demon/secrets.env ]; then
  sudo cp "$REPO_ROOT/repos/secrets.example.env" /etc/demon/secrets.env
  RAND_TOK="$(tr -dc 'a-z0-9' </dev/urandom | head -c 12 || echo 'demon1234567')"
  sudo sed -i "s/^DEMON_TOKEN=.*/DEMON_TOKEN=$RAND_TOK/" /etc/demon/secrets.env
  if [ "$ROLE" = "clone" ]; then
    echo "DEMON_NODE_ROLE=clone-vm2" | sudo tee -a /etc/demon/secrets.env >/dev/null
  else
    echo "DEMON_NODE_ROLE=prod-vm1" | sudo tee -a /etc/demon/secrets.env >/dev/null
  fi
  sudo chown "$USER_NAME:$USER_NAME" /etc/demon/secrets.env
  sudo chmod 600 /etc/demon/secrets.env
  echo "  -> Generated /etc/demon/secrets.env with DEMON_TOKEN=$RAND_TOK"
fi

# Allow DEAMON user to restart only demon.service for automated self-upgrade/rollback
echo "$USER_NAME ALL=(root) NOPASSWD: /bin/systemctl restart demon, /usr/bin/systemctl restart demon" | sudo tee /etc/sudoers.d/demon-restart >/dev/null
sudo chmod 440 /etc/sudoers.d/demon-restart

# 6. Install systemd service units
echo "[6/7] Installing systemd units..."
sed "s|__USER__|$USER_NAME|g; s|__HOME__|$HOME_DIR|g" "$REPO_ROOT/infra/systemd/demon.service" | sudo tee /etc/systemd/system/demon.service >/dev/null
sed "s|__USER__|$USER_NAME|g; s|__HOME__|$HOME_DIR|g" "$REPO_ROOT/infra/systemd/rclone-drive.service" | sudo tee /etc/systemd/system/rclone-drive.service >/dev/null
sudo systemctl daemon-reload
sudo systemctl enable demon

# 7. Place prebuilt binary if found in /tmp/demon or repo output
if [ -f /tmp/demon ]; then
  cp /tmp/demon /opt/demon/demon
  chmod 755 /opt/demon/demon
  sudo systemctl restart demon
fi

echo "[7/7] Setup complete!"
echo "Next:"
echo "  1. Edit /etc/demon/secrets.env (add GH_TOKEN_ACCT1, GH_TOKEN_ACCT2, VM2_HOST)."
echo "  2. Put compiled 'demon' binary at /opt/demon/demon (chmod +x) and run: sudo systemctl restart demon"
echo "  3. Setup 5TB Google Drive: rclone config (remote name: gdrive) -> sudo systemctl enable --now rclone-drive"
echo "  4. Start PWA Tunnel: cloudflared tunnel --url http://127.0.0.1:1234"

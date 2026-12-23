#!/usr/bin/env bash
# ==============================================================================
# DEAMON Worker Sync: Pushes `RCLONE_CONF_B64` secret AND optionally deploys
# `.github/workflows/demon-compute-worker.yml` to all configured worker repos
# across acct1, acct2, and acct3 in repos/repos.yaml.
#
# Usage:
#   bash scripts/sync_workers.sh              # Push RCLONE_CONF_B64 secret only
#   bash scripts/sync_workers.sh --workflows  # Push secret + demon-compute-worker.yml
# ==============================================================================
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
REPOS_YAML="${DEMON_REPOS_FILE:-$REPO_ROOT/repos/repos.yaml}"
RCLONE_CONF="${RCLONE_CONFIG:-$HOME/.config/rclone/rclone.conf}"
WORKFLOW_SRC="$REPO_ROOT/.github/workflows/demon-compute-worker.yml"
PUSH_WORKFLOWS=0
if [ "${1:-}" = "--workflows" ]; then
  PUSH_WORKFLOWS=1
fi

if [ -f /etc/demon/secrets.env ]; then
  set -a
  # shellcheck disable=SC1091
  . /etc/demon/secrets.env
  set +a
fi

if ! command -v gh >/dev/null 2>&1; then
  echo "Error: gh CLI not installed." >&2
  exit 1
fi
if [ ! -f "$RCLONE_CONF" ]; then
  echo "Error: rclone config not found at $RCLONE_CONF. Run 'rclone config' first." >&2
  exit 1
fi

RCLONE_B64="$(base64 -w0 "$RCLONE_CONF" 2>/dev/null || base64 "$RCLONE_CONF" | tr -d '\n')"
WF_B64=""
if [ "$PUSH_WORKFLOWS" = "1" ] && [ -f "$WORKFLOW_SRC" ]; then
  WF_B64="$(base64 -w0 "$WORKFLOW_SRC" 2>/dev/null || base64 "$WORKFLOW_SRC" | tr -d '\n')"
fi

python3 - "$REPOS_YAML" "$PUSH_WORKFLOWS" "$WORKFLOW_SRC" <<'PY' | while IFS=$'\t' read -r repo_id owner_repo acct branch token_env role; do
import os, re, sys

yaml_path = sys.argv[1]
with open(yaml_path, encoding="utf-8") as f:
    text = f.read()

entries = []
cur = {}
for raw in text.splitlines():
    line = raw.strip()
    if not line or line.startswith("#") or line == "repos:":
        continue
    if line.startswith("- "):
        if cur:
            entries.append(cur)
        cur = {}
        line = line[2:].strip()
    if ":" not in line:
        continue
    k, v = [x.strip().strip("'\"") for x in line.split(":", 1)]
    cur[k] = v
if cur:
    entries.append(cur)

for e in entries:
    url = e.get("url", "")
    if "OWNER/REPO_" in url or "github.com/" not in url:
        continue
    m = re.search(r"github\.com/([^/]+/[^/\.]+)", url)
    if not m:
        continue
    print("\t".join([
        e.get("id", ""),
        m.group(1),
        e.get("account", "acct1"),
        e.get("branch", "main"),
        e.get("token_env", ""),
        e.get("role", "compute-worker"),
    ]))
PY
  tok=""
  if [ -n "$token_env" ] && [ -n "${!token_env:-}" ]; then
    tok="${!token_env}"
  else
    case "$acct" in
      acct2|account2) tok="${GH_TOKEN_ACCT2:-}" ;;
      acct3|account3) tok="${GH_TOKEN_ACCT3:-}" ;;
      *)              tok="${GH_TOKEN_ACCT1:-}" ;;
    esac
  fi
  if [ -z "$tok" ] || [[ "$tok" == ghp_replace_* ]]; then
    echo "[$repo_id] SKIP $owner_repo ($acct): missing token"
    continue
  fi

  echo "[$repo_id] Setting RCLONE_CONF_B64 on $owner_repo ($acct)..."
  if printf '%s' "$RCLONE_B64" | GH_TOKEN="$tok" gh secret set RCLONE_CONF_B64 --repo "$owner_repo"; then
    echo "  -> Secret RCLONE_CONF_B64 synced."
  else
    echo "  -> Secret sync FAILED for $owner_repo" >&2
  fi

  if [ "$PUSH_WORKFLOWS" = "1" ] && [ "$role" != "self-brain" ] && [ -n "$WF_B64" ]; then
    echo "[$repo_id] Pushing .github/workflows/demon-compute-worker.yml to $owner_repo ($branch)..."
    SHA="$(GH_TOKEN="$tok" gh api "repos/$owner_repo/contents/.github/workflows/demon-compute-worker.yml?ref=$branch" --jq '.sha' 2>/dev/null || true)"
    if [ -n "$SHA" ]; then
      GH_TOKEN="$tok" gh api -X PUT "repos/$owner_repo/contents/.github/workflows/demon-compute-worker.yml" \
        -f message="Update DEAMON Direct-to-Drive worker workflow" \
        -f content="$WF_B64" -f branch="$branch" -f sha="$SHA" >/dev/null && echo "  -> Workflow updated."
    else
      GH_TOKEN="$tok" gh api -X PUT "repos/$owner_repo/contents/.github/workflows/demon-compute-worker.yml" \
        -f message="Add DEAMON Direct-to-Drive worker workflow" \
        -f content="$WF_B64" -f branch="$branch" >/dev/null && echo "  -> Workflow created."
    fi
  fi
done

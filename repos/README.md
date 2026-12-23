# DEAMON 20-Repo & Multi-Account (acct1 / acct2 / acct3) Registry

This directory controls all **20 GitHub repositories** across **2–3 GitHub accounts** managed by **DEAMON (Demon Agent)**.

## Files
- `repos.yaml` — List of 20 repositories (`repo-01` .. `repo-20`), which GitHub account (`acct1`, `acct2`, `acct3`) owns each repo, what workflow provides cloud compute (`demon-compute-worker.yml`), and the exact mission (`mission`) DEAMON should perform there.
- `accounts.example.yaml` — Template for up to 3+ GitHub accounts (`acct1`, `acct2`, `acct3`). Copy to `repos/accounts.yaml` (gitignored) or configure env vars directly.
- `secrets.example.env` — Template for access tokens (PATs). **NEVER commit real tokens to Git.** Copy to `/etc/demon/secrets.env` (`chmod 600`) on your VM.

## Token Resolution Priority (Per Repo)
1. Repo-specific env var (`token_env` in `repos.yaml`, e.g. `GH_TOKEN_REPO_02`)
2. Account env var (`GH_TOKEN_ACCT1`, `GH_TOKEN_ACCT2`, `GH_TOKEN_ACCT3`, etc.)
3. Fallback `GITHUB_TOKEN` / `GH_TOKEN`

## Pushing `RCLONE_CONF_B64` Secret to All 20 Repos
Run `bash scripts/sync_workers.sh` on your VM (or use the **Sync Rclone Secret** button in the Mobile PWA) to push your local `rclone.conf` safely into GitHub Encrypted Secrets (`RCLONE_CONF_B64`) across every configured repository.

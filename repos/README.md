# DEAMON 20-Repo & 2-GitHub-Account Registry

This directory controls all **20 GitHub repositories** and **2 GitHub accounts** managed by **DEAMON (Demon Agent)**.

## Files
- `repos.yaml` — List of up to 20 repositories (`repo-01` .. `repo-20`), which account owns/accesses each repo, what workflow provides cloud compute, and the exact mission (`mission`) DEAMON should perform there.
- `accounts.example.yaml` — Template for your 2 GitHub accounts (`acct1`, `acct2`). Copy to `repos/accounts.yaml` (gitignored) or configure env vars directly.
- `secrets.example.env` — Template for access tokens (PATs). **NEVER commit real tokens to Git.** Copy to `/etc/demon/secrets.env` (`chmod 600`) on VM-1 (and optionally `repos/secrets.env`, which is `.gitignore`d).

## Token Resolution Priority (Per Repo)
1. Repo-specific env var (`token_env` in `repos.yaml`, e.g. `GH_TOKEN_REPO_02`)
2. Account env var (`GH_TOKEN_ACCT1` for `acct1`, `GH_TOKEN_ACCT2` for `acct2`)
3. Fallback `GITHUB_TOKEN` / `GH_TOKEN`

# Third-Party Notices

DEAMON (`demon-core/`) uses the following third-party open-source dependencies:

1. **Upstream Go Headless Bridge Base** — Copyright (C) 2026 Santosh Kurmi (GNU General Public License v3.0). Heavily modified, stripped of Android/Termux/desktop UI subsystems, and rebranded to DEAMON by X.
2. **Go Modules (`demon-core/go.mod`)**:
   - `github.com/creack/pty` (MIT)
   - `github.com/google/uuid` (BSD-3-Clause)
   - `github.com/gorilla/websocket` (BSD-2-Clause)
   - `github.com/klauspost/compress` (BSD-3-Clause / Apache-2.0)
   - `github.com/quic-go/quic-go` (MIT)
   - `golang.org/x/*` (BSD-3-Clause)
   - `modernc.org/sqlite` (BSD-3-Clause)
3. **External Agent CLIs (installed separately on VM by user, subject to their own terms)**:
   - Antigravity (`agy`), Claude Code (`claude`), Codex (`codex`), OpenCode (`opencode`), DeepSeek Harness (`dsh`), `rclone`, `cloudflared`, `gh`.

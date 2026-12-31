// Package demonctl implements `demon --ctl ...` so the DEAMON Main Boss, subagents,
// and operator SSH sessions can control every DEAMON subsystem directly from the shell.
package demonctl

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func baseURL() string {
	if u := strings.TrimSpace(os.Getenv("DEMON_API_URL")); u != "" {
		return strings.TrimRight(u, "/")
	}
	return "http://127.0.0.1:1234"
}

func resolveToken() string {
	if t := strings.TrimSpace(os.Getenv("DEMON_TOKEN")); t != "" {
		return t
	}
	home := strings.TrimSpace(os.Getenv("DEMON_REAL_HOME"))
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home != "" {
		if b, err := os.ReadFile(filepath.Join(home, ".demon_bridge", "csrf_token.txt")); err == nil {
			if tok := strings.TrimSpace(string(b)); tok != "" {
				return tok
			}
		}
	}
	return ""
}

func doCall(method, path string, body any) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, baseURL()+path, r)
	if err != nil {
		return 0, nil, err
	}
	if tok := resolveToken(); tok != "" {
		req.Header.Set("X-Demon-Token", tok)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 45 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, data, err
}

func usage() {
	fmt.Print(`DEAMON Self-Control CLI (uses $DEMON_API_URL and $DEMON_TOKEN)
Usage: demon --ctl <command> [args...]

Agents, Profiles, Minds (.md) & Boss Control:
  agents                                       List Main Boss, backends & pool readiness
  boss [opencode|gemini|agy|codex|dsh|auto]    View or set the active Main Boss
  agent-list                                   List all live AgentProfiles & .md minds
  agent-create <name> <provider> <model> [md]  Create/update a live subagent with custom .md mind
  agent-run <profile-id> <prompt>              Delegate a tracked Boss->Subagent task
  team-create <name> <purpose>                 Create/update a purpose-driven Agent Team
  delegate <agent> <prompt>                    Launch raw backend subagent task in parallel
  tasks                                        List queued/running/recent tasks
  abort <task-id>                              Abort a task

Account Pool, Multi-Gemini & Quota Failover:
  pool                                List all pooled accounts & cooldown status
  quotas                              Unified Quota & Failover Chain snapshot
  pool-reset [id]                     Reset cooldown on one or all accounts
  capture                             Capture local CLI logins into quota pool
  kaggle-kernels                      List configured Kaggle notebooks

24/7 Autonomous Scheduler & Reports:
  schedules                                   List recurring & timed jobs
  schedule-add <name> <agent> <min> <prompt>  Schedule recurring task every N min
  schedule-at <name> <agent> <HH:MM> <prompt> Schedule daily IST clock-time job
  schedule-once <name> <agent> <RFC3339> <prompt> Schedule one-shot job
  schedule-run <id>                           Trigger scheduled job immediately
  report <summary>                            Log a persistent Boss status report
  reports                                     View recent Boss & Subagent reports

External Bridges & Connectors (YouTube / Social / REST):
  connect                                     List configured external bridges
  connect-add <name> <kind> <url> [secret_env] Add webhook/YouTube/REST connector
  connect-run <id> [json]                     Trigger external connector

Unlimited Repos, Cloud Compute & 5TB Drive:
  repos                               List configured repositories
  repo-sync <repo-id>                 Clone or pull repo
  compute <repo|auto> <task> [cmd]    Dispatch GitHub Actions worker
  runs                                Recent GitHub Actions runs
  storage                             5TB Google Drive & disk status
  backup                              Backup state & tokens to Drive

Live Logs, Context & Self-Upgrade:
  logs [limit]                        Show recent live daemon logs
  context                             Print full live architecture snapshot
  upgrade                             Download latest build, canary-check, swap & restart
  rollback                            Rollback binary to .prev
`)
}

// Run executes a CLI control subcommand and returns a POSIX exit status.
func Run(args []string) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		usage()
		return 0
	}

	var method, path string
	var payload any

	switch args[0] {
	case "agents":
		method, path = http.MethodGet, "/api/demon/agents"
	case "agent-list":
		method, path = http.MethodGet, "/api/demon/agent-profiles"
	case "agent-create":
		parentID := strings.TrimSpace(os.Getenv("DEMON_AGENT_PROFILE"))
		if strings.EqualFold(parentID, "deamon-boss") {
			parentID = ""
		}
		teamID := ""
		var pos []string
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--parent":
				if i+1 < len(args) {
					parentID = strings.TrimSpace(args[i+1])
					i++
				}
			case "--team":
				if i+1 < len(args) {
					teamID = strings.TrimSpace(args[i+1])
					i++
				}
			default:
				pos = append(pos, args[i])
			}
		}
		if len(pos) < 3 {
			fmt.Fprintln(os.Stderr, "usage: demon --ctl agent-create [--parent <id>] [--team <id>] <name> <provider> <model> [mind_markdown]")
			return 2
		}
		mind := ""
		if len(pos) > 3 {
			mind = strings.Join(pos[3:], " ")
		}
		method, path = http.MethodPost, "/api/demon/agent-profiles/upsert"
		payload = map[string]any{
			"name":          pos[0],
			"provider":      pos[1],
			"model":         pos[2],
			"mind_markdown": mind,
			"parent_id":     parentID,
			"team_id":       teamID,
			"created_by":    "boss",
		}
	case "agent-run":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: demon --ctl agent-run <profile-id> <prompt>")
			return 2
		}
		method, path = http.MethodPost, "/api/demon/agent-profiles/"+args[1]+"/run"
		payload = map[string]any{
			"prompt": strings.Join(args[2:], " "),
			"from":   "boss",
		}
	case "team-create":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: demon --ctl team-create <name> <purpose>")
			return 2
		}
		method, path = http.MethodPost, "/api/demon/teams/upsert"
		payload = map[string]any{
			"name":    args[1],
			"purpose": strings.Join(args[2:], " "),
		}
	case "quotas":
		method, path = http.MethodGet, "/api/demon/quotas"
	case "kaggle-kernels":
		method, path = http.MethodGet, "/api/demon/tools/kaggle/kernels"
	case "boss":
		if len(args) == 1 {
			method, path = http.MethodGet, "/api/demon/boss"
		} else {
			method, path = http.MethodPost, "/api/demon/boss"
			body := map[string]any{"boss_agent": args[1]}
			if len(args) >= 3 {
				body["worker_agent"] = args[2]
			}
			payload = body
		}
	case "delegate":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: demon --ctl delegate <agent> <prompt>")
			return 2
		}
		method, path = http.MethodPost, "/api/demon/tasks"
		payload = map[string]any{
			"agent":          args[1],
			"prompt":         strings.Join(args[2:], " "),
			"parent_task_id": strings.TrimSpace(os.Getenv("DEMON_TASK_ID")),
		}
	case "tasks":
		method, path = http.MethodGet, "/api/demon/tasks"
	case "abort":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: demon --ctl abort <task-id>")
			return 2
		}
		method, path = http.MethodPost, "/api/demon/tasks/abort"
		payload = map[string]any{"id": args[1]}
	case "pool":
		method, path = http.MethodGet, "/api/demon/pool"
	case "pool-reset":
		method, path = http.MethodPost, "/api/demon/pool/reset-cooldown"
		id := ""
		if len(args) > 1 {
			id = args[1]
		}
		payload = map[string]any{"id": id}
	case "capture":
		method, path = http.MethodPost, "/api/demon/pool/capture"
		payload = map[string]any{}
	case "schedules":
		method, path = http.MethodGet, "/api/demon/schedules"
	case "schedule-add":
		if len(args) < 5 {
			fmt.Fprintln(os.Stderr, "usage: demon --ctl schedule-add <name> <agent> <interval_min> <prompt>")
			return 2
		}
		mins, err := strconv.Atoi(args[3])
		if err != nil || mins < 1 {
			mins = 60
		}
		method, path = http.MethodPost, "/api/demon/schedules/upsert"
		payload = map[string]any{
			"name":             args[1],
			"agent":            args[2],
			"interval_minutes": mins,
			"prompt":           strings.Join(args[4:], " "),
			"enabled":          true,
		}
	case "schedule-at":
		if len(args) < 5 {
			fmt.Fprintln(os.Stderr, "usage: demon --ctl schedule-at <name> <agent> <HH:MM> <prompt>")
			return 2
		}
		method, path = http.MethodPost, "/api/demon/schedules/upsert"
		payload = map[string]any{
			"name":     args[1],
			"agent":    args[2],
			"at_time":  args[3],
			"timezone": "Asia/Kolkata",
			"prompt":   strings.Join(args[4:], " "),
			"enabled":  true,
		}
	case "schedule-once":
		if len(args) < 5 {
			fmt.Fprintln(os.Stderr, "usage: demon --ctl schedule-once <name> <agent> <RFC3339> <prompt>")
			return 2
		}
		method, path = http.MethodPost, "/api/demon/schedules/upsert"
		payload = map[string]any{
			"name":     args[1],
			"agent":    args[2],
			"run_at":   args[3],
			"one_shot": true,
			"prompt":   strings.Join(args[4:], " "),
			"enabled":  true,
		}
	case "schedule-run":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: demon --ctl schedule-run <id>")
			return 2
		}
		method, path = http.MethodPost, "/api/demon/schedules/run"
		payload = map[string]any{"id": args[1]}
	case "report":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: demon --ctl report <summary>")
			return 2
		}
		agent := strings.TrimSpace(os.Getenv("DEMON_AGENT_ROLE"))
		if agent == "" {
			agent = "boss"
		}
		method, path = http.MethodPost, "/api/demon/reports"
		payload = map[string]any{
			"task_id": strings.TrimSpace(os.Getenv("DEMON_TASK_ID")),
			"agent":   agent,
			"role":    agent,
			"status":  "info",
			"summary": strings.Join(args[1:], " "),
		}
	case "reports":
		method, path = http.MethodGet, "/api/demon/reports"
	case "connect":
		method, path = http.MethodGet, "/api/demon/connectors"
	case "connect-add":
		if len(args) < 4 {
			fmt.Fprintln(os.Stderr, "usage: demon --ctl connect-add <name> <kind> <url> [secret_env]")
			return 2
		}
		secEnv := ""
		if len(args) > 4 {
			secEnv = args[4]
		}
		method, path = http.MethodPost, "/api/demon/connectors/upsert"
		payload = map[string]any{
			"name":       args[1],
			"kind":       args[2],
			"endpoint":   args[3],
			"secret_env": secEnv,
			"enabled":    true,
		}
	case "connect-run":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: demon --ctl connect-run <id> [json]")
			return 2
		}
		var raw json.RawMessage = json.RawMessage("{}")
		if len(args) > 2 {
			cand := strings.Join(args[2:], " ")
			if json.Valid([]byte(cand)) {
				raw = json.RawMessage(cand)
			}
		}
		method, path = http.MethodPost, "/api/demon/connectors/dispatch"
		payload = map[string]any{"id": args[1], "payload": raw}
	case "repos":
		method, path = http.MethodGet, "/api/demon/repos"
	case "repo-sync":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: demon --ctl repo-sync <repo-id>")
			return 2
		}
		method, path = http.MethodPost, "/api/demon/repos/sync"
		payload = map[string]any{"id": args[1]}
	case "compute":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: demon --ctl compute <repo|auto> <task> [command]")
			return 2
		}
		cmdText := ""
		if len(args) > 3 {
			cmdText = strings.Join(args[3:], " ")
		}
		method, path = http.MethodPost, "/api/demon/compute/dispatch"
		payload = map[string]any{
			"repo":          args[1],
			"task":          args[2],
			"command":       cmdText,
			"chunk_size_mb": "0",
		}
	case "runs":
		method, path = http.MethodGet, "/api/demon/compute/runs"
	case "storage":
		method, path = http.MethodGet, "/api/demon/storage/status"
	case "backup":
		method, path = http.MethodPost, "/api/demon/storage/backup"
		payload = map[string]any{}
	case "logs":
		limit := "80"
		if len(args) > 1 {
			limit = args[1]
		}
		method, path = http.MethodGet, "/api/demon/logs/recent?limit="+limit
	case "context":
		method, path = http.MethodGet, "/api/demon/context"
	case "upgrade":
		method, path = http.MethodPost, "/api/demon/cluster/upgrade"
		payload = map[string]any{}
	case "rollback":
		method, path = http.MethodPost, "/api/demon/cluster/rollback"
		payload = map[string]any{}
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		usage()
		return 2
	}

	code, body, err := doCall(method, path, payload)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ctl error: %v\n", err)
		return 1
	}
	fmt.Println(strings.TrimSpace(string(body)))
	if code >= 400 {
		return 1
	}
	return 0
}

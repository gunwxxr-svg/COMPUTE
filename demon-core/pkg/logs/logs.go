// Package logs provides DEAMON's real-time ring-buffer event hub and Server-Sent Events (SSE)
// stream so the Mobile PWA and CLI tools can tail orchestrator, failover, scheduler, and VM logs live.
package logs

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Entry represents a single timestamped log line emitted by DEAMON or a running subagent.
type Entry struct {
	Seq     int64  `json:"seq"`
	Time    string `json:"time"`
	Level   string `json:"level"`            // INFO | WARN | ERROR | FAILOVER | STREAM
	Source  string `json:"source"`           // orchestrator | pool | scheduler | compute | cluster | system
	TaskID  string `json:"task_id,omitempty"`
	Message string `json:"message"`
}

// Hub maintains a bounded in-memory ring buffer and broadcasts live log entries to subscribers.
type Hub struct {
	mu      sync.Mutex
	maxSize int
	nextSeq int64
	entries []Entry
	nextSub int
	subs    map[int]chan Entry
}

// NewHub initializes a log streaming hub with a bounded ring buffer.
func NewHub(maxEntries int) *Hub {
	if maxEntries <= 0 {
		maxEntries = 400
	}
	return &Hub{
		maxSize: maxEntries,
		subs:    make(map[int]chan Entry),
	}
}

// Emit appends one log entry and broadcasts it without blocking callers.
func (h *Hub) Emit(level, source, taskID, message string) Entry {
	if h == nil {
		return Entry{}
	}
	msg := strings.TrimRight(message, "\r\n")
	if msg == "" {
		return Entry{}
	}
	if level == "" {
		level = "INFO"
	}
	if source == "" {
		source = "system"
	}

	h.mu.Lock()
	h.nextSeq++
	e := Entry{
		Seq:     h.nextSeq,
		Time:    time.Now().UTC().Format(time.RFC3339),
		Level:   strings.ToUpper(level),
		Source:  source,
		TaskID:  taskID,
		Message: msg,
	}
	h.entries = append(h.entries, e)
	if len(h.entries) > h.maxSize {
		drop := len(h.entries) - h.maxSize
		h.entries = append([]Entry(nil), h.entries[drop:]...)
	}
	for _, ch := range h.subs {
		select {
		case ch <- e:
		default:
			// Drop oldest buffered event for slow consumer instead of stalling task I/O.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- e:
			default:
			}
		}
	}
	h.mu.Unlock()
	return e
}

// EmitChunk splits a raw stdout/stderr chunk into trimmed lines and streams each line live.
func (h *Hub) EmitChunk(source, taskID, chunk string) {
	if h == nil || chunk == "" {
		return
	}
	for _, line := range strings.Split(strings.ReplaceAll(chunk, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			h.Emit("STREAM", source, taskID, line)
		}
	}
}

// Recent returns the newest up to limit entries matching optional taskID/source filters.
func (h *Hub) Recent(limit int, taskID, source string) []Entry {
	if h == nil {
		return nil
	}
	if limit <= 0 || limit > h.maxSize {
		limit = 150
	}
	h.mu.Lock()
	defer h.mu.Unlock()

	var out []Entry
	for i := len(h.entries) - 1; i >= 0 && len(out) < limit; i-- {
		e := h.entries[i]
		if taskID != "" && e.TaskID != taskID {
			continue
		}
		if source != "" && !strings.EqualFold(e.Source, source) {
			continue
		}
		out = append(out, e)
	}
	// Reverse to chronological order.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// Subscribe registers a live log channel and returns an unsubscribe cleanup callback.
func (h *Hub) Subscribe() (<-chan Entry, func()) {
	ch := make(chan Entry, 128)
	h.mu.Lock()
	h.nextSub++
	id := h.nextSub
	h.subs[id] = ch
	h.mu.Unlock()

	cancel := func() {
		h.mu.Lock()
		if _, ok := h.subs[id]; ok {
			delete(h.subs, id)
			close(ch)
		}
		h.mu.Unlock()
	}
	return ch, cancel
}

// TailSystemJournal reads recent systemd service lines for demon.service if journalctl exists.
func TailSystemJournal(ctx context.Context, lines int) []string {
	if lines <= 0 || lines > 200 {
		lines = 50
	}
	bin, err := exec.LookPath("journalctl")
	if err != nil {
		return nil
	}
	tctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(tctx, bin, "-u", "demon", "-n", strconv.Itoa(lines), "--no-pager", "-o", "short-iso").Output()
	if err != nil {
		return nil
	}
	var res []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			res = append(res, line)
		}
	}
	return res
}

// ServeHTTP exposes:
// - GET /api/demon/logs/recent
// - GET /api/demon/logs/stream (SSE)
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/demon/logs"), "/")
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"success": false, "error": "GET only"})
		return
	}

	taskID := strings.TrimSpace(r.URL.Query().Get("task_id"))
	source := strings.TrimSpace(r.URL.Query().Get("source"))

	switch rest {
	case "", "recent":
		limit := 150
		if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
			if n, err := strconv.Atoi(raw); err == nil && n > 0 {
				limit = n
			}
		}
		var sys []string
		if r.URL.Query().Get("systemd") == "1" {
			sys = TailSystemJournal(r.Context(), 60)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"success": true,
			"logs":    h.Recent(limit, taskID, source),
			"systemd": sys,
		})

	case "stream":
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"success": false, "error": "streaming unsupported"})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")

		ch, unsub := h.Subscribe()
		defer unsub()

		// Replay recent entries first so opening the Logs tab shows context right away.
		for _, e := range h.Recent(80, taskID, source) {
			if !writeSSE(w, e) {
				return
			}
		}
		flusher.Flush()

		keepalive := time.NewTicker(15 * time.Second)
		defer keepalive.Stop()

		for {
			select {
			case <-r.Context().Done():
				return
			case e, open := <-ch:
				if !open {
					return
				}
				if taskID != "" && e.TaskID != taskID {
					continue
				}
				if source != "" && !strings.EqualFold(e.Source, source) {
					continue
				}
				if !writeSSE(w, e) {
					return
				}
				flusher.Flush()
			case <-keepalive.C:
				if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
					return
				}
				flusher.Flush()
			}
		}

	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"success": false, "error": "unknown logs endpoint"})
	}
}

func writeSSE(w http.ResponseWriter, e Entry) bool {
	raw, err := json.Marshal(e)
	if err != nil {
		return true
	}
	_, err = fmt.Fprintf(w, "id: %d\ndata: %s\n\n", e.Seq, raw)
	return err == nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

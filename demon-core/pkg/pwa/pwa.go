// Package pwa embeds and serves DEAMON's ultra-lightweight (<200KB) Mobile PWA under /app/,
// supporting optional live override files in DEMON_PWA_DIR or ~/.demon/pwa-override/ for hot self-upgrades.
package pwa

import (
	"embed"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

//go:embed web
var embeddedWeb embed.FS

// Handler returns an http.Handler serving DEAMON's Mobile PWA under /app/.
func Handler(homeDir string) http.Handler {
	sub, err := fs.Sub(embeddedWeb, "web")
	if err != nil {
		panic(err)
	}
	embeddedFS := http.FileServer(http.FS(sub))

	overrideDir := strings.TrimSpace(os.Getenv("DEMON_PWA_DIR"))
	if overrideDir == "" && homeDir != "" {
		overrideDir = filepath.Join(homeDir, ".demon", "pwa-override")
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			http.Redirect(w, r, "/app/", http.StatusMovedPermanently)
			return
		}
		rel := strings.TrimPrefix(r.URL.Path, "/app/")
		overrideRel := rel
		if overrideRel == "" {
			overrideRel = "index.html"
		}
		if overrideRel == "sw.js" {
			w.Header().Set("Service-Worker-Allowed", "/app/")
		}
		w.Header().Set("Cache-Control", "no-cache")

		// Allow live hot-patch overrides if DEAMON upgrades PWA files on disk.
		if overrideDir != "" {
			clean := filepath.Clean("/" + overrideRel)
			candidate := filepath.Join(overrideDir, clean)
			if fi, err := os.Stat(candidate); err == nil && !fi.IsDir() {
				http.ServeFile(w, r, candidate)
				return
			}
		}

		fsPath := "/" + rel
		if rel == "index.html" {
			fsPath = "/"
		}
		clone := *r
		u := *r.URL
		u.Path = fsPath
		clone.URL = &u
		embeddedFS.ServeHTTP(w, &clone)
	})
}

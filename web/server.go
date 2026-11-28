// Package web serves the clocksim single-page UI and its JSON API. All static
// assets are embedded so the binary is self-contained.
package web

import (
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"

	"clocksim/clock"
	"clocksim/scenario"
)

//go:embed static/*
var staticFS embed.FS

// Serve starts the HTTP server.
func Serve(addr string, b *scenario.Builder) error {
	mux := http.NewServeMux()

	mux.HandleFunc("/api/overview", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"sources": clock.AllSourceInfo(),
			"fleet":   b.Fleet,
		})
	})
	mux.HandleFunc("/api/scenario1", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, b.Scenario1())
	})
	mux.HandleFunc("/api/scenario2", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, b.Scenario2())
	})
	mux.HandleFunc("/api/scenario3", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, b.Scenario3())
	})
	mux.HandleFunc("/api/scenario4", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, b.Scenario4())
	})

	sub, err := fs.Sub(staticFS, "static")
	if err != nil {
		return err
	}
	mux.Handle("/", http.FileServer(http.FS(sub)))

	return http.ListenAndServe(addr, mux)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

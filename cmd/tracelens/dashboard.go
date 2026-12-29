package main

import (
	"net/http"
	"path/filepath"
)

// registerDashboardRoutes mounts the static monitoring dashboard on mux.
// Serving /dashboard directly avoids redirects while /dashboard/ serves assets.
func registerDashboardRoutes(mux *http.ServeMux, dir string) {
	indexPath := filepath.Join(dir, "index.html")
	fileServer := http.StripPrefix("/dashboard/", http.FileServer(http.Dir(dir)))

	mux.HandleFunc("/dashboard", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		http.ServeFile(w, r, indexPath)
	})

	mux.Handle("/dashboard/", fileServer)
}

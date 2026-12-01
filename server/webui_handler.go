package server

import (
	"bytes"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// Documents retain the SPA fallback. Assets must match an actual file before
// receiving cache headers, so a missing chunk can never cache the HTML shell.
func newWebuiHandler(root fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			webuiError(w, r, http.StatusMethodNotAllowed, "仅支持 GET 和 HEAD")
			return
		}
		p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		asset := p == "_next" || strings.HasPrefix(p, "_next/") || strings.HasPrefix(p, "__next.") ||
			(path.Ext(p) != "" && path.Ext(p) != ".html")
		if asset {
			if !serveWebuiFile(w, r, root, p) {
				webuiError(w, r, http.StatusNotFound, "资源不存在")
			}
			return
		}
		if p == "" {
			p = "index.html"
		}
		for _, name := range []string{p, p + "/index.html", p + ".html", "index.html"} {
			if serveWebuiFile(w, r, root, name) {
				return
			}
		}
		webuiError(w, r, http.StatusNotFound, "页面不存在")
	})
}

func serveWebuiFile(w http.ResponseWriter, r *http.Request, root fs.FS, name string) bool {
	info, err := fs.Stat(root, name)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	body, err := fs.ReadFile(root, name)
	if err != nil {
		return false
	}
	if strings.HasPrefix(name, "_next/static/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	// Explicit types avoid host-specific MIME registrations (notably .js on Windows).
	if contentType := webuiContentType(path.Ext(name)); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	http.ServeContent(w, r, path.Base(name), info.ModTime(), bytes.NewReader(body))
	return true
}

func webuiContentType(ext string) string {
	switch strings.ToLower(ext) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".json", ".map":
		return "application/json; charset=utf-8"
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".ico":
		return "image/x-icon"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".woff":
		return "font/woff"
	case ".woff2":
		return "font/woff2"
	case ".wasm":
		return "application/wasm"
	}
	return ""
}

func webuiError(w http.ResponseWriter, r *http.Request, status int, message string) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(message + "\n"))
	}
}

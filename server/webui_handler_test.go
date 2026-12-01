package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestWebuiAssetAndDocumentContract(t *testing.T) {
	root := fstest.MapFS{
		"index.html":                   {Data: []byte("<html>shell</html>")},
		"tasks/index.html":             {Data: []byte("<html>tasks</html>")},
		"about.html":                   {Data: []byte("<html>about</html>")},
		"_next/static/chunks/hash.js":  {Data: []byte("export const value = 1;")},
		"_next/static/css/hash.css":    {Data: []byte("body { color: black; }")},
		"_next/data/build/tasks.json":  {Data: []byte(`{"ok":true}`)},
		"tasks/__next.data.txt":        {Data: []byte("RSC data")},
		"prefix/_next/static/plain.js": {Data: []byte("plain")},
	}
	handler := newWebuiHandler(root)
	tests := []struct {
		path, contentType, cache, body string
		status                         int
	}{
		{"/", "text/html", "no-cache", "shell", 200},
		{"/tasks", "text/html", "no-cache", "tasks", 200},
		{"/tasks/", "text/html", "no-cache", "tasks", 200},
		{"/about.html", "text/html", "no-cache", "about", 200},
		{"/unknown/deep/route", "text/html", "no-cache", "shell", 200},
		{"/_next/static/chunks/hash.js", "application/javascript", "public, max-age=31536000, immutable", "export", 200},
		{"/_next/static/css/hash.css", "text/css", "public, max-age=31536000, immutable", "color", 200},
		{"/_next/data/build/tasks.json", "application/json", "no-cache", `"ok"`, 200},
		{"/tasks/__next.data.txt", "text/plain", "no-cache", "RSC", 200},
		{"/prefix/_next/static/plain.js", "application/javascript", "no-cache", "plain", 200},
		{"/_next/static/missing.js", "text/plain", "no-store", "资源不存在", 404},
		{"/_next/static/missing.css", "text/plain", "no-store", "资源不存在", 404},
		{"/_next/missing", "text/plain", "no-store", "资源不存在", 404},
		{"/_next", "text/plain", "no-store", "资源不存在", 404},
		{"/__next.missing", "text/plain", "no-store", "资源不存在", 404},
		{"/missing.js", "text/plain", "no-store", "资源不存在", 404},
		{"/missing.css", "text/plain", "no-store", "资源不存在", 404},
	}
	for _, tc := range tests {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(method+tc.path, func(t *testing.T) {
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, httptest.NewRequest(method, tc.path, nil))
				if rec.Code != tc.status || rec.Header().Get("Cache-Control") != tc.cache ||
					!strings.HasPrefix(rec.Header().Get("Content-Type"), tc.contentType) {
					t.Fatalf("status=%d headers=%v", rec.Code, rec.Header())
				}
				if method == http.MethodHead && rec.Body.Len() != 0 {
					t.Fatal("HEAD returned a body")
				}
				if method == http.MethodGet && !strings.Contains(rec.Body.String(), tc.body) {
					t.Fatalf("unexpected body %q", rec.Body.String())
				}
			})
		}
	}
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, "/_next/static/chunks/hash.js", nil))
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: status=%d headers=%v", method, rec.Code, rec.Header())
		}
	}
}

func TestWebuiExistingAssetRange(t *testing.T) {
	handler := newWebuiHandler(fstest.MapFS{"_next/static/hash.js": {Data: []byte("0123456789")}})
	req := httptest.NewRequest(http.MethodGet, "/_next/static/hash.js", nil)
	req.Header.Set("Range", "bytes=2-4")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "234" {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
}

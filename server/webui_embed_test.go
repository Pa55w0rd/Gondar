//go:build embedui

package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestEmbeddedWebuiMissingAssetContract(t *testing.T) {
	handler := (&Server{}).webuiHandler()
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, "/_next/static/chunks/gondar-missing-contract-fixture.js", nil))
		if rec.Code != http.StatusNotFound || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s embedded asset status=%d headers=%v", method, rec.Code, rec.Header())
		}
		if method == http.MethodHead && rec.Body.Len() != 0 {
			t.Fatal("embedded HEAD returned an error body")
		}
	}
}

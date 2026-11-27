package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"gondar/db"
)

func TestMCPConfigCredentialsAreWriteOnly(t *testing.T) {
	dsn := os.Getenv("GONDAR_PG_DSN")
	if dsn == "" {
		t.Skip("MCP 配置回归需要独立的 PostgreSQL 测试库")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	s := &Server{m: &Manager{pg: pg}}
	save := func(body string, status int) string {
		t.Helper()
		w := httptest.NewRecorder()
		s.pgSaveMCP(w, httptest.NewRequest(http.MethodPost, "/api/pg/mcp", strings.NewReader(body)))
		if w.Code != status || strings.Contains(w.Body.String(), "fixture-private") {
			t.Fatalf("save status=%d, expected %d", w.Code, status)
		}
		return w.Body.String()
	}
	created := save(`{"name":"test-write-only-headers","transport":"http","url":"https://first.invalid/mcp","env":{"Authorization":"fixture-private-original"},"enabled":false}`, http.StatusOK)
	var row struct{ ID int64 }
	if err := json.Unmarshal([]byte(created), &row); err != nil || row.ID <= 0 {
		t.Fatalf("missing MCP id: %v", err)
	}
	t.Cleanup(func() { pg.DeleteMCP(row.ID) })
	check := func(configured bool, credential, endpoint string) {
		t.Helper()
		w := httptest.NewRecorder()
		s.pgListMCP(w, httptest.NewRequest(http.MethodGet, "/api/pg/mcp", nil))
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "fixture-private") {
			t.Fatal("listing leaked credentials or bypassed the cache policy")
		}
		var list struct{ Servers []map[string]any }
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, entry := range list.Servers {
			if entry["id"] == float64(row.ID) {
				_, envExposed := entry["env"]
				if envExposed || entry["env_configured"] != configured {
					t.Fatal("unexpected credential projection")
				}
				found = true
			}
		}
		if !found {
			t.Fatal("saved MCP missing from the list")
		}
		var gotCredential, gotEndpoint string
		if err := pg.QueryRow(`SELECT COALESCE(env->>'Authorization',''),url FROM mcp_servers WHERE id=$1`, row.ID).Scan(&gotCredential, &gotEndpoint); err != nil ||
			gotCredential != credential || gotEndpoint != endpoint {
			t.Fatal("saved runtime credentials or destination were changed unexpectedly")
		}
	}
	update := func(endpoint, envSuffix string, status int) {
		save(fmt.Sprintf(`{"id":%d,"name":"renamed-test-mcp","transport":"http","url":%q,"enabled":true%s}`,
			row.ID, endpoint, envSuffix), status)
	}
	const first, second = "https://first.invalid/mcp", "https://second.invalid/mcp"
	check(true, "fixture-private-original", first)
	update(first, "", http.StatusOK)
	update(second, "", http.StatusConflict)
	update(first, `,"env":null`, http.StatusBadRequest)
	update(first, `,"env":{"Authorization":12}`, http.StatusBadRequest)
	check(true, "fixture-private-original", first)
	update(second, `,"env":{"Authorization":"fixture-private-new"}`, http.StatusOK)
	check(true, "fixture-private-new", second)
	update(second, `,"env":{}`, http.StatusOK)
	check(false, "", second)
	update(first, "", http.StatusOK)
	check(false, "", first)
}

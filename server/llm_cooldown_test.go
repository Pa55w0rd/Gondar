package server

import (
	"testing"
	"time"

	"gondar/db"
)

func TestServerCooldownHealthReloadAndLegacyRows(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	ids := []int64{}
	for _, name := range []string{"finite", "blocked", "legacy"} {
		id, err := m.pg.SaveProfile(&db.LLMProfile{Name: "retry-health-" + name, Format: "openai", Model: "fixture", APIKey: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	t.Cleanup(func() {
		for _, id := range ids {
			m.pg.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id)
		}
	})
	until := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	if err := m.pg.SaveLLMHealth(db.LLMHealth{ProfileID: ids[0], Fails: 2, Trips: 1, OpenUntil: &until, LastError: "openai: status 503: fixture", RetryAfterMode: "server"}); err != nil {
		t.Fatal(err)
	}
	if err := m.pg.SaveLLMHealth(db.LLMHealth{ProfileID: ids[1], Fails: 1, LastError: "openai: status 429: fixture", RetryAfterMode: "blocked"}); err != nil {
		t.Fatal(err)
	}
	// Omit the new field just as an old row/old writer does: default stays ''.
	if _, err := m.pg.Exec(`INSERT INTO llm_profile_health(profile_id,open_until) VALUES ($1,$2)`, ids[2], until); err != nil {
		t.Fatal(err)
	}
	reg := newLLMHealthRegistry(m.pg)
	finite, blocked, legacy := reg.Get(ids[0]), reg.Get(ids[1]), reg.Get(ids[2])
	if !finite.ServerCooling() || finite.Fails != 2 || finite.Trips != 1 || !finite.OpenUntil.Equal(until) {
		t.Fatalf("finite reload=%+v", finite)
	}
	if !blocked.ServerCooling() || !blocked.OpenUntil.IsZero() || blocked.RetryAfterMode != "blocked" {
		t.Fatalf("blocked reload=%+v", blocked)
	}
	if !legacy.Open() || legacy.ServerCooling() || legacy.RetryAfterMode != "" {
		t.Fatalf("legacy behavior changed: %+v", legacy)
	}
	reg.Pass(ids[0])
	reg.Pass(ids[1])
	if !reg.Get(ids[0]).ServerCooling() || !reg.Get(ids[1]).ServerCooling() {
		t.Fatal("post-restart Pass cleared server cooldown")
	}
}

package server

import (
	"encoding/json"
	"gondar/traffic"
	"testing"
)

func TestTrafficStorageSettingsValidateAndPreserveCaptureAndModelConfig(t *testing.T) {
	s, _, request := trafficEvidenceServer(t)
	before := request("GET", "/api/settings", "")
	var initial map[string]json.RawMessage
	if e := json.Unmarshal(before.Body.Bytes(), &initial); e != nil {
		t.Fatal(e)
	}
	var policy traffic.StoragePolicy
	if e := json.Unmarshal(initial["traffic_storage"], &policy); e != nil {
		t.Fatal(e)
	}
	if policy != traffic.DefaultStoragePolicy() {
		t.Fatalf("wrong defaults: %+v", policy)
	}
	beforePolicy, hadPolicy, _ := s.m.pg.GetSetting(settingTrafficStorage)
	t.Cleanup(func() {
		if hadPolicy {
			s.m.pg.SetSetting(settingTrafficStorage, beforePolicy)
		} else {
			s.m.pg.Exec(`DELETE FROM settings WHERE key=$1`, settingTrafficStorage)
		}
	})
	var profilesBefore string
	if e := s.m.pg.QueryRow(`SELECT COALESCE(jsonb_agg(to_jsonb(p) ORDER BY id)::text,'[]') FROM llm_profiles p`).Scan(&profilesBefore); e != nil {
		t.Fatal(e)
	}
	bad := request("PUT", "/api/settings", `{"traffic_capture":true,"traffic_storage":{"retention_days":0,"max_bytes":20000000000,"compress":true,"warn_percent":80}}`)
	if bad.Code != 400 || s.m.TrafficEnabled() {
		t.Fatal("invalid policy changed existing capture configuration")
	}
	updated := request("PUT", "/api/settings", `{"traffic_storage":{"retention_days":7,"max_bytes":3000000000,"compress":false,"warn_percent":75}}`)
	if updated.Code != 200 {
		t.Fatalf("save policy: %d %s", updated.Code, updated.Body)
	}
	got := s.m.TrafficStoragePolicy()
	if got.RetentionDays != 7 || got.MaxBytes != 3000000000 || got.Compress || got.WarnPercent != 75 || s.m.TrafficEnabled() {
		t.Fatalf("policy roundtrip or capture preservation: %+v", got)
	}
	var profilesAfter string
	if e := s.m.pg.QueryRow(`SELECT COALESCE(jsonb_agg(to_jsonb(p) ORDER BY id)::text,'[]') FROM llm_profiles p`).Scan(&profilesAfter); e != nil || profilesBefore != profilesAfter {
		t.Fatal("storage policy changed model configuration")
	}
}

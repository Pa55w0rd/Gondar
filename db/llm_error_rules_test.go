package db

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"gondar/llmerrors"
)

func TestProfileHTTPErrorRulesRoundTripAndAtomicValidation(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	p := &LLMProfile{Name: "http-rules-roundtrip", Format: "openai", Model: "fixture", APIKey: "fixture-key", Retry: RetryOverride{ErrorRules: llmerrors.Rules{{Status: 503, Action: llmerrors.RetrySame}}}}
	id, err := d.SaveProfile(p)
	if err != nil {
		d.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id); d.Close() })
	p.ID = id
	for _, rules := range []llmerrors.Rules{p.Retry.ErrorRules, {}, nil} {
		p.APIKey = "" // preserve the original credential on this UPDATE path
		p.Retry.ErrorRules = rules
		if _, err := d.SaveProfile(p); err != nil {
			t.Fatal(err)
		}
		got, err := d.ProfileByID(id)
		if err != nil || got == nil || !reflect.DeepEqual(got.Retry.ErrorRules, rules) || got.APIKey != "fixture-key" {
			t.Fatalf("roundtrip=%+v err=%v", got, err)
		}
		profiles, err := d.ListProfiles()
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range profiles {
			if row.ID == id && !reflect.DeepEqual(row.Retry.ErrorRules, rules) {
				t.Fatalf("list lost rules: %+v", row.Retry)
			}
		}
	}
	p.APIKey = "invalid-write-must-not-land"
	p.Model = "invalid-write-must-not-land"
	p.Retry.ErrorRules = llmerrors.Rules{{Status: 401, Action: llmerrors.RetrySame}}
	if _, err := d.SaveProfile(p); err == nil {
		t.Fatal("accepted invalid credential retry")
	}
	got, err := d.ProfileByID(id)
	if err != nil || got.APIKey != "fixture-key" || got.Model != "fixture" {
		t.Fatalf("invalid save mutated row: %+v %v", got, err)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "fixture-key") {
		t.Fatal("profile serialization exposed credential")
	}
}

func TestGlobalHTTPErrorRulesValidateBeforeSetting(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	before, had, _ := d.GetSetting(settingLLMRetryPolicy)
	t.Cleanup(func() {
		if had {
			d.SetSetting(settingLLMRetryPolicy, before)
		} else {
			d.Exec(`DELETE FROM settings WHERE key=$1`, settingLLMRetryPolicy)
		}
		d.Close()
	})
	want := LLMRetryPolicy{ErrorRules: llmerrors.Rules{{Status: 503, Action: llmerrors.Failover}}, Connect: RetryRule{Attempts: 1}}
	if err := d.SetLLMRetryPolicy(want); err != nil {
		t.Fatal(err)
	}
	if got := d.LLMRetryPolicy(); !reflect.DeepEqual(got, want) {
		t.Fatalf("policy=%+v", got)
	}
	bad := want
	bad.Connect.Attempts = 7
	bad.ErrorRules = llmerrors.Rules{{Status: 503, Action: llmerrors.Failover}, {Status: 503, Action: llmerrors.Reject}}
	if err := d.SetLLMRetryPolicy(bad); err == nil {
		t.Fatal("accepted duplicate status")
	}
	if got := d.LLMRetryPolicy(); !reflect.DeepEqual(got, want) {
		t.Fatalf("partial policy write: %+v", got)
	}
}

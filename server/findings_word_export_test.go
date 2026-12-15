package server

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gondar/db"
	"gondar/report"
)

func TestWordBundleRendersEachFindingAndPropagatesFailure(t *testing.T) {
	longTitle := strings.Repeat("中文/../报告", 80)
	fs := []*db.DBFinding{{ID: 7, Name: longTitle, Evidence: "controlled proof"}, {ID: 8, Name: longTitle}}
	dest := filepath.Join(t.TempDir(), "reports.zip")
	err := writeWordBundle(t.Context(), dest, fs, func(f *db.DBFinding, w io.Writer) error {
		return report.BuildFindingDocx(report.FindingDocxInput{Finding: f, GeneratedAt: time.Unix(0, 0)}).Encode(w)
	})
	if err != nil {
		t.Fatal(err)
	}
	outer, err := zip.OpenReader(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer outer.Close()
	if len(outer.File) != 3 {
		t.Fatalf("entries=%d", len(outer.File))
	}
	names := map[string]bool{}
	memberBytes := map[string][]byte{}
	var manifest struct {
		SchemaVersion int `json:"schema_version"`
		Members       []struct {
			Name      string `json:"name"`
			FindingID string `json:"source_finding_id"`
			Size      int64  `json:"size"`
			SHA256    string `json:"sha256"`
		} `json:"members"`
	}
	for _, entry := range outer.File {
		if names[entry.Name] || !utf8.ValidString(entry.Name) {
			t.Fatal("duplicate or invalid UTF8 Word member name")
		}
		names[entry.Name] = true
		if filepath.Base(entry.Name) != entry.Name {
			t.Fatal("unsafe archive member")
		}
		in, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(in)
		in.Close()
		if err != nil {
			t.Fatal(err)
		}
		if entry.Name == "manifest.json" {
			if err := json.Unmarshal(data, &manifest); err != nil {
				t.Fatal(err)
			}
			continue
		}
		memberBytes[entry.Name] = data
		inner, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := inner.Open("word/document.xml"); err != nil {
			t.Fatal(err)
		}
	}
	if manifest.SchemaVersion != 1 || len(manifest.Members) != 2 {
		t.Fatal("incomplete member manifest")
	}
	for _, member := range manifest.Members {
		data, ok := memberBytes[member.Name]
		digest := sha256.Sum256(data)
		if !ok || member.Size != int64(len(data)) || member.SHA256 != hex.EncodeToString(digest[:]) || (member.FindingID != "7" && member.FindingID != "8") {
			t.Fatal("member hash/size/source mismatch")
		}
	}
	broken := filepath.Join(t.TempDir(), "failed.zip")
	sentinel := errors.New("controlled encode failure")
	err = writeWordBundle(t.Context(), broken, fs, func(f *db.DBFinding, w io.Writer) error {
		if f.ID == 8 {
			return sentinel
		}
		_, e := w.Write([]byte("prefix"))
		return e
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("lost encode error: %v", err)
	}
	if _, err := os.Stat(broken); !os.IsNotExist(err) {
		t.Fatalf("failed partial bundle remains: %v", err)
	}
}

func TestWordBundleCancellationAndSizeLimits(t *testing.T) {
	for _, tc := range []struct {
		name     string
		canceled bool
	}{{"cancel", true}, {"oversize", false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.canceled {
				cancel()
			}
			dest := filepath.Join(t.TempDir(), "rejected.zip")
			err := writeWordBundle(ctx, dest, []*db.DBFinding{{ID: 1}}, func(_ *db.DBFinding, w io.Writer) error { _, e := w.Write(make([]byte, 33<<20)); return e })
			if err == nil {
				t.Fatal("expected cancellation or member budget error")
			}
			if _, e := os.Stat(dest); !os.IsNotExist(e) {
				t.Fatalf("partial remains: %v", e)
			}
		})
	}
}

func TestWordFilteredExportIncludesTheFirstPage(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer m.Close()

	marker := fmt.Sprintf("__word_filtered_export_%d__", time.Now().UnixNano())
	var assetID int64
	if err := m.pg.QueryRow(`INSERT INTO assets(type,domain,root_domain)
VALUES ('root_domain',$1,$1) RETURNING id`, marker+".invalid").Scan(&assetID); err != nil {
		t.Fatal(err)
	}
	defer m.pg.Exec(`DELETE FROM assets WHERE id=$1`, assetID) //nolint:errcheck
	findingID, err := m.pg.AddFinding(0, 0, marker, "filtered Word export", db.SeverityHigh,
		"saved summary", "saved evidence", "test", []int64{assetID})
	if err != nil {
		t.Fatal(err)
	}
	defer m.pg.DeleteFinding(findingID) //nolint:errcheck

	s := &Server{m: m}
	request := httptest.NewRequest(http.MethodGet,
		"/api/exploration/findings/export?format=docx-zip&scope=filtered&asset_scope="+
			url.QueryEscape(fmt.Sprintf("a:%d", assetID)), nil)
	recorder := httptest.NewRecorder()
	s.findingsExport(recorder, request)
	if recorder.Code != http.StatusOK || recorder.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("filtered Word export status=%d type=%q body=%s", recorder.Code,
			recorder.Header().Get("Content-Type"), recorder.Body.String())
	}
	outer, err := zip.NewReader(bytes.NewReader(recorder.Body.Bytes()), int64(recorder.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(outer.File) != 2 {
		t.Fatalf("filtered Word export entries=%d, want report plus manifest", len(outer.File))
	}
	var manifest struct {
		Members []struct {
			FindingID string `json:"source_finding_id"`
		} `json:"members"`
	}
	for _, entry := range outer.File {
		if entry.Name != "manifest.json" {
			continue
		}
		reader, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(reader)
		reader.Close()
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(body, &manifest); err != nil {
			t.Fatal(err)
		}
	}
	if len(manifest.Members) != 1 || manifest.Members[0].FindingID != fmt.Sprint(findingID) {
		t.Fatalf("filtered Word manifest=%+v, want finding %d", manifest.Members, findingID)
	}
}

func TestWordBundleHTTPRangeAndEvidenceMetadata(t *testing.T) {
	s, finding, request := trafficEvidenceServer(t)
	base := "/api/exploration/findings/export?format=docx-zip&scope=selected&ids="
	id := fmt.Sprint(finding.FindingID)
	for _, tc := range []struct {
		ids    string
		status int
	}{{"", 400}, {id + ",9223372036854775807", 409}, {strings.TrimSuffix(strings.Repeat(id+",", 101), ","), 413}} {
		w := request("GET", base+tc.ids, "")
		if w.Code != tc.status || w.Header().Get("Content-Disposition") != "" {
			t.Fatalf("invalid range status=%d want=%d body=%s", w.Code, tc.status, w.Body)
		}
	}
	seedServerEvidenceFlow(t, s, "word-proof", []byte("controlled immutable evidence"))
	bound, err := s.evidenceStore().Bind(t.Context(), finding.FindingID, []db.TrafficRef{{TrafficID: "word-proof", Role: "proof"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.m.pg.Exec(`INSERT INTO finding_retests(finding_id, status, verdict, snapshot, summary, evidence, finished_at)
		VALUES ($1, 'completed', 'fixed', '{}', 'historical prose remains in the source', 'fixture evidence', now())`, finding.FindingID); err != nil {
		t.Fatal(err)
	}
	detail := request("GET", "/api/exploration/findings/"+id, "")
	if detail.Code != 200 || !bytes.Contains(detail.Body.Bytes(), []byte(`"verdict":"fixed"`)) ||
		!bytes.Contains(detail.Body.Bytes(), []byte(`"remediation_draft"`)) ||
		bytes.Contains(detail.Body.Bytes(), []byte("historical prose remains in the source")) {
		t.Fatalf("finding detail did not return the draft and minimal observation metadata: %d", detail.Code)
	}
	md := request("GET", "/api/exploration/findings/export?format=md-single&scope=selected&ids="+id, "")
	if md.Code != 200 || !strings.Contains(md.Body.String(), "证据与观察") || !strings.Contains(md.Body.String(), "当时判定已修复") {
		t.Fatalf("Markdown export omitted the historical observation: %d", md.Code)
	}
	w := request("GET", base+id, "")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("valid export: %d %s", w.Code, w.Body)
	}
	outer, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil || len(outer.File) != 2 {
		t.Fatalf("selected export incomplete: %v", err)
	}
	entry, err := outer.File[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(entry)
	entry.Close()
	if err != nil {
		t.Fatal(err)
	}
	doc, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	xml, err := doc.Open("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	defer xml.Close()
	data, err = io.ReadAll(xml)
	if err != nil {
		t.Fatal(err)
	}
	if len(bound.Bindings) != 1 || !bytes.Contains(data, []byte("关联流量证据")) || !bytes.Contains(data, []byte("完整请求")) || !bytes.Contains(data, []byte("完整响应")) || !bytes.Contains(data, []byte("controlled immutable evidence")) {
		t.Fatal("Word report omitted the staged traffic metadata")
	}
	if !bytes.Contains(data, []byte("证据与观察")) || !bytes.Contains(data, []byte("当时判定已修复")) ||
		bytes.Contains(data, []byte("复测记录")) || bytes.Contains(data, []byte("historical prose remains in the source")) {
		t.Fatal("Word report did not embed the observation under evidence using only the report-facing metadata")
	}
}

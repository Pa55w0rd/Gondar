package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWordExportsIncludeCompleteSavedResponse(t *testing.T) {
	s, f, request := trafficEvidenceServer(t)
	settings := request("GET", "/api/settings", "")
	var flags map[string]any
	if settings.Code != 200 || json.Unmarshal(settings.Body.Bytes(), &flags) != nil || flags["traffic_capture"] != false || flags["agent_traffic_binding"] != false {
		t.Fatal("this regression must exercise both switches off")
	}
	body := strings.Repeat("已保存正文\n", 12000) + "完整响应末尾π"
	requestBody := strings.Repeat("已保存请求\n", 6000) + "完整请求末尾Ω"
	seedServerEvidenceFlow(t, s, "full-report-packet", []byte(body))
	if _, err := s.m.traffic.DB().Exec(`UPDATE exchange_bodies SET req_head=?,req_body=? WHERE id=?`, "POST / HTTP/1.1\r\nHost: evidence.local\r\nContent-Type: text/plain\r\n", []byte(requestBody), "full-report-packet"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.m.traffic.DB().Exec(`UPDATE exchanges SET req_len=? WHERE id=?`, len([]byte(requestBody)), "full-report-packet"); err != nil {
		t.Fatal(err)
	}
	w := request("POST", fmt.Sprintf("/api/exploration/findings/%d/traffic", f.FindingID), `{"traffic_refs":[{"traffic_id":"full-report-packet","role":"supporting"}]}`)
	if w.Code != 200 {
		t.Fatalf("bind: %d", w.Code)
	}
	for _, locale := range []string{"zh-CN", "zh-TW", "en-US"} {
		w = request("GET", fmt.Sprintf("/api/findings/%d/export?locale=%s", f.FindingID, locale), "")
		if w.Code != 200 {
			t.Fatalf("%s export: %d %s", locale, w.Code, w.Body)
		}
		archive, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
		if err != nil {
			t.Fatal(err)
		}
		xml, err := archive.Open("word/document.xml")
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(xml)
		xml.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(text, []byte("完整响应末尾π")) || bytes.Count(text, []byte("已保存正文")) != 12000 {
			t.Fatalf("%s Word omitted or truncated the saved response body", locale)
		}
		if !bytes.Contains(text, []byte("完整请求末尾Ω")) || bytes.Count(text, []byte("已保存请求")) != 6000 {
			t.Fatalf("%s Word omitted or truncated the request", locale)
		}
	}
	row, err := s.m.pg.GetFinding(f.FindingID)
	if err != nil || row.TaskID == nil {
		t.Fatal(err)
	}
	w = request("GET", fmt.Sprintf("/api/report/export?task=%d", *row.TaskID), "")
	if w.Code != 200 {
		t.Fatalf("task Word: %d %s", w.Code, w.Body)
	}
	taskWord, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	taskXML, err := taskWord.Open("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	taskText, err := io.ReadAll(taskXML)
	taskXML.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(taskText, []byte("完整请求末尾Ω")) || !bytes.Contains(taskText, []byte("完整响应末尾π")) {
		t.Fatal("task Word lost complete packet bodies")
	}
	w = request("GET", fmt.Sprintf("/api/exploration/findings/export?format=md-single&scope=selected&ids=%d", f.FindingID), "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), body) || !strings.Contains(w.Body.String(), requestBody) {
		t.Fatalf("Markdown did not include the complete body: %d", w.Code)
	}
	w = request("GET", fmt.Sprintf("/api/exploration/findings/export?format=docx-zip&scope=selected&ids=%d", f.FindingID), "")
	if w.Code != 200 {
		t.Fatalf("Word bundle: %d", w.Code)
	}
	outer, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range outer.File {
		if !strings.HasSuffix(member.Name, ".docx") {
			continue
		}
		stream, err := member.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(stream)
		stream.Close()
		if err != nil {
			t.Fatal(err)
		}
		word, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		xml, err := word.Open("word/document.xml")
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(xml)
		xml.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(text, []byte("完整响应末尾π")) {
			t.Fatal("bundle member omitted original response")
		}
	}
	list, err := s.m.pg.GetFindingTraffic(t.Context(), f.FindingID)
	if err != nil {
		t.Fatal(err)
	}
	hash := list.Bindings[0].Snapshot.RespHash
	if err = os.WriteFile(filepath.Join(s.evidenceStore().Dir, "blobs", hash[:2], hash+".bin"), []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	w = request("GET", fmt.Sprintf("/api/findings/%d/export", f.FindingID), "")
	if w.Code == 200 || w.Header().Get("Content-Disposition") != "" {
		t.Fatal("corrupt packet was delivered as a successful complete report")
	}
}

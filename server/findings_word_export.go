package server

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gondar/db"
	"gondar/report"
)

const maxWordFindings = 100
const maxWordBytes int64 = 200 << 20

type exportBudget struct {
	out       io.Writer
	remaining int64
	ctx       context.Context
}

func (b *exportBudget) Write(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	if int64(len(p)) > b.remaining {
		return 0, errors.New("Word 导出超出大小限制，请减少勾选数量")
	}
	n, err := b.out.Write(p)
	b.remaining -= int64(n)
	return n, err
}

// Complete the archive before exposing a download. A failed member must never
// turn into a superficially successful but incomplete report bundle.
func writeWordBundle(ctx context.Context, dest string, fs []*db.DBFinding, render func(*db.DBFinding, io.Writer) error) (err error) {
	if len(fs) > maxWordFindings {
		return errors.New("单次最多导出100份Word报告")
	}
	file, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			file.Close()
			os.Remove(dest)
		}
	}()
	zw := zip.NewWriter(&exportBudget{out: file, remaining: maxWordBytes, ctx: ctx})
	remaining := maxWordBytes
	type memberManifest struct {
		Name                  string   `json:"name"`
		FindingID             string   `json:"source_finding_id"`
		Size                  int64    `json:"size"`
		SHA256                string   `json:"sha256"`
		EvidenceVersion       int64    `json:"evidence_version"`
		ReportEvidenceVersion int64    `json:"report_evidence_version"`
		SnapshotIDs           []string `json:"snapshot_ids"`
	}
	manifest := struct {
		SchemaVersion int              `json:"schema_version"`
		Members       []memberManifest `json:"members"`
	}{SchemaVersion: 1, Members: []memberManifest{}}
	for _, finding := range fs {
		if err = ctx.Err(); err != nil {
			return err
		}
		name := strings.TrimSuffix(report.FindingFilename(finding), ".md") + ".docx"
		var entry io.Writer
		entry, err = zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			return err
		}
		limit := min(remaining, 32<<20)
		digest := sha256.New()
		member := &exportBudget{out: io.MultiWriter(entry, digest), remaining: limit, ctx: ctx}
		if err = render(finding, member); err != nil {
			return fmt.Errorf("漏洞 #%d Word 生成失败: %w", finding.ID, err)
		}
		remaining -= limit - member.remaining
		snapshots := []string{}
		for _, binding := range finding.TrafficBindings {
			snapshots = append(snapshots, binding.SnapshotID)
		}
		manifest.Members = append(manifest.Members, memberManifest{Name: name, FindingID: strconv.FormatInt(finding.ID, 10), Size: limit - member.remaining, SHA256: hex.EncodeToString(digest.Sum(nil)), EvidenceVersion: finding.EvidenceVersion, ReportEvidenceVersion: finding.ReportEvidenceVersion, SnapshotIDs: snapshots})
	}
	entry, err := zw.Create("manifest.json")
	if err != nil {
		return err
	}
	if err = json.NewEncoder(&exportBudget{out: entry, remaining: remaining, ctx: ctx}).Encode(manifest); err != nil {
		return err
	}
	if err = zw.Close(); err != nil {
		return err
	}
	err = file.Close()
	return err
}

func (s *Server) findingsWordExport(w http.ResponseWriter, r *http.Request, filter db.FindingFilter, ids []int64, scope string) {
	locale, err := report.ParseLocale(r.URL.Query().Get("locale"))
	if err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	if len(ids) > maxWordFindings {
		writeErr(w, 413, "单次最多导出100份Word报告，请缩小筛选或勾选范围")
		return
	}
	if scope != "selected" {
		// ListFindingsPage takes page before page size.  The export needs the
		// first page with one extra slot so the 100-report limit is enforced;
		// passing these two values in the opposite order silently produced an
		// HTTP 200 archive with an empty manifest for every filtered export.
		page, total, err := s.m.pg.ListFindingsPage(filter, 1, maxWordFindings+1)
		if err != nil {
			writeErr(w, 500, "查询导出范围失败")
			return
		}
		if len(page) > maxWordFindings || total > maxWordFindings {
			writeErr(w, 413, "单次最多导出100份Word报告，请缩小筛选或勾选范围")
			return
		}
		for _, f := range page {
			ids = append(ids, f.ID)
		}
	}
	fs := []*db.DBFinding{}
	if len(ids) > 0 {
		var err error
		fs, err = s.m.pg.ListFindingsForExport(filter, ids)
		if err != nil {
			writeErr(w, 500, "读取导出报告失败")
			return
		}
		wanted := map[int64]bool{}
		for _, id := range ids {
			wanted[id] = true
		}
		if len(fs) != len(wanted) {
			writeErr(w, 409, "导出范围已变化，请刷新后重试")
			return
		}
	}
	stage, err := os.MkdirTemp("", "gondar-word-export-")
	if err != nil {
		writeErr(w, 500, "创建导出目录失败")
		return
	}
	defer os.RemoveAll(stage)
	if err = s.evidenceStore().StageFindingsExport(r.Context(), fs, stage, false); err != nil {
		evidenceError(w, err)
		return
	}
	if err = s.evidenceStore().LoadReportBodies(r.Context(), fs); err != nil {
		evidenceError(w, err)
		return
	}
	if !s.loadFindingObservations(w, r, fs) {
		return
	}
	now := time.Now()
	dest := filepath.Join(stage, "reports.zip")
	err = writeWordBundle(r.Context(), dest, fs, func(f *db.DBFinding, out io.Writer) error {
		return s.findingWordDocument(f, now, locale).Encode(out)
	})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	file, err := os.Open(dest)
	if err != nil {
		writeErr(w, 500, "读取导出文件失败")
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", attachmentDisposition("gondar-findings-"+now.Format("20060102-150405")+".zip"))
	http.ServeContent(w, r, "reports.zip", now, file)
}

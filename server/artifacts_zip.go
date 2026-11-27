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
	"strings"
	"time"

	"gondar/db"
)

func (s *Server) exportTaskArtifacts(w http.ResponseWriter, r *http.Request) {
	taskID := r.PathValue("id")
	pg := s.m.PG()
	if pg == nil {
		writeErr(w, http.StatusInternalServerError, "PG 不可用")
		return
	}
	ws, done, ok := s.openTaskFiles(w, r)
	if !ok {
		return
	}
	defer done()
	list, err := pg.ListTaskArtifacts(taskID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取附件登记失败")
		return
	}
	if len(list) == 0 {
		writeErr(w, http.StatusNotFound, "该任务没有证据附件")
		return
	}

	var dir *os.Root
	info, err := ws.root.Lstat("artifacts")
	if err == nil {
		dir, err = taskFileOpenDir(ws.root, "artifacts", info)
		if err == nil {
			defer dir.Close()
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		workspaceError(w, err)
		return
	}

	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", attachmentDisposition(fmt.Sprintf("task-%s-artifacts.zip", taskID)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if err := writeTaskArtifactsZIP(r.Context(), w, dir, taskID, list); err != nil {
		// HTTP headers may already be sent. Abort the stream as with a task directory ZIP.
		panic(http.ErrAbortHandler)
	}
}

func writeTaskArtifactsZIP(ctx context.Context, out io.Writer, dir *os.Root, taskID string, list []db.TaskArtifact) error {
	zw := zip.NewWriter(out)
	exported := make([]map[string]any, 0, len(list))
	omitted := make([]map[string]any, 0)
	usedNames := make(map[string]bool)
	var total int64
	for _, artifact := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		data, digest, reason := readArtifactForExport(dir, taskID, artifact)
		if reason == "" && (len(exported) >= maxTaskArtifactCount || total+int64(len(data)) > maxTaskArtifactBytes) {
			reason = "archive_limit"
		}
		if reason != "" {
			omitted = append(omitted, map[string]any{"id": artifact.ID, "name": artifact.Name, "reason": reason})
			continue
		}
		base := sanitizeArtifactName(artifact.Name)
		ext := filepath.Ext(base)
		name := base
		for n := 2; usedNames[strings.ToLower(name)]; n++ {
			name = fmt.Sprintf("%s-%d%s", strings.TrimSuffix(base, ext), n, ext)
		}
		usedNames[strings.ToLower(name)] = true
		member := "artifacts/" + name
		entry, err := zw.Create(member)
		if err != nil {
			return err
		}
		if _, err := entry.Write(data); err != nil {
			return err
		}
		total += int64(len(data))
		exported = append(exported, map[string]any{
			"id": artifact.ID, "finding_id": artifact.FindingID, "file": member, "name": artifact.Name, "kind": artifact.Kind,
			"mime": artifact.Mime, "size_bytes": len(data), "sha256": digest,
			"source_url": artifact.SourceURL, "note": artifact.Note, "created_at": artifact.CreatedAt.Format(time.RFC3339),
		})
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	manifest, err := zw.Create("manifest.json")
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(manifest)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(map[string]any{
		"task_id":           taskID,
		"exported_at":       time.Now().UTC().Format(time.RFC3339),
		"policy":            "导出原件逐项校验长度及 SHA-256，未能核验的项目列入 omitted_artifacts。附件内容保持登记时的原件，分享前请检查敏感信息。",
		"complete":          len(omitted) == 0,
		"artifacts":         exported,
		"omitted_artifacts": omitted,
	}); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return zw.Close()
}

// Read once and package the same bytes used to verify the recorded fingerprint.
// Storage in a registration must name a direct child of this task's artifact directory.
func readArtifactForExport(dir *os.Root, taskID string, artifact db.TaskArtifact) (data []byte, digest, reason string) {
	storage, err := taskFilePath(artifact.Storage)
	subdir := filepath.Join("tasks", taskID, "artifacts")
	if err != nil || artifact.TaskID != taskID || filepath.Dir(storage) != subdir {
		return nil, "", "outside_task_artifacts"
	}
	want := strings.ToLower(strings.TrimSpace(artifact.SHA256))
	if len(want) != sha256.Size*2 {
		return nil, "", "digest_unavailable"
	}
	if _, err := hex.DecodeString(want); err != nil {
		return nil, "", "digest_unavailable"
	}
	if dir == nil {
		return nil, "", "missing_or_unreadable"
	}
	name := filepath.Base(storage)
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, "", "missing_or_unreadable"
	}
	if !info.Mode().IsRegular() {
		return nil, "", "not_regular_file"
	}
	if info.Size() != artifact.SizeBytes || info.Size() > maxArtifactFileBytes {
		return nil, "", "invalid_size"
	}
	file, err := (&workspaceTarget{parent: dir, name: name, info: info}).open(false)
	if err != nil {
		return nil, "", "missing_or_unreadable"
	}
	defer file.Close()
	data, err = io.ReadAll(io.LimitReader(file, maxArtifactFileBytes+1))
	if err != nil {
		return nil, "", "missing_or_unreadable"
	}
	if int64(len(data)) != artifact.SizeBytes {
		return nil, "", "invalid_size"
	}
	sum := sha256.Sum256(data)
	digest = hex.EncodeToString(sum[:])
	if digest != want {
		return nil, "", "digest_mismatch"
	}
	return data, digest, ""
}

package server

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gondar/db"
)

// Resolve only an image still owned by this finding and task. Read bounded
// original bytes and verify registered content metadata before presentation.
func (s *Server) deliveryImage(taskID string, findingID, artifactID int64) ([]byte, string, bool) {
	a, err := s.m.pg.GetTaskArtifact(artifactID)
	if err != nil || a == nil || a.Kind != "image" || a.TaskID != taskID || a.FindingID != findingID {
		return nil, "", false
	}
	root, err := filepath.EvalSymlinks(s.m.dir)
	if err != nil {
		return nil, "", false
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(s.m.dir, a.Storage))
	if err != nil {
		return nil, "", false
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, "", false
	}
	file, err := os.Open(resolved)
	if err != nil {
		return nil, "", false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > db.MaxArtifactFileBytes {
		return nil, "", false
	}
	data, err := io.ReadAll(io.LimitReader(file, db.MaxArtifactFileBytes+1))
	if err != nil || len(data) == 0 || len(data) > db.MaxArtifactFileBytes || (a.SizeBytes > 0 && a.SizeBytes != int64(len(data))) {
		return nil, "", false
	}
	if a.SHA256 != "" {
		digest := sha256.Sum256(data)
		if !strings.EqualFold(a.SHA256, hex.EncodeToString(digest[:])) {
			return nil, "", false
		}
	}
	caption := a.Note
	if caption == "" {
		caption = a.Name
	}
	if a.SHA256 == "" {
		caption += "（旧截图未登记内容摘要）"
	}
	return data, caption, true
}

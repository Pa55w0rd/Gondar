package db

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// RefreshFindingDeliveryTx projects already owned records into delivery steps.
// It performs no model/tool/target call and creates no graph node or progress.
// The source evidence already owns its version; this deterministic projection
// does not increment it again. Manual edits retain their separate CAS/version.
func RefreshFindingDeliveryTx(tx *sql.Tx, id int64) error {
	f, err := GetFindingForExportTx(tx, id)
	if err != nil {
		return err
	}
	if f.DeliveryDetails != nil && f.DeliveryDetails.Source != "recorded_evidence" {
		return nil
	}
	if err = LockFindingEvidenceTx(tx, id, nil); err != nil {
		if errors.Is(err, ErrTaskArchiveState) {
			return nil
		} // exports remain read-only for archives
		return err
	}
	before := string(deliveryJSON(f.DeliveryDetails))
	if err = ProjectFindingDeliveryTx(tx, f); err != nil {
		return err
	}
	if before == string(deliveryJSON(f.DeliveryDetails)) {
		return nil
	}
	_, err = tx.Exec(`UPDATE findings SET delivery_details=$2::jsonb WHERE id=$1`, id, deliveryJSON(f.DeliveryDetails))
	return err
}

// ProjectFindingDeliveryTx is the read-only path for legacy records, exports
// and inherited evidence. Saving is confined to existing source-write paths.
func ProjectFindingDeliveryTx(tx *sql.Tx, f *DBFinding) error {
	if f.DeliveryDetails != nil && f.DeliveryDetails.Source != "recorded_evidence" {
		return nil
	}
	id := f.ID
	traffic, err := FindingTrafficTx(tx, id)
	if err != nil {
		return err
	}
	if f.DeliveryDetails != nil {
		// A removed original is a visible historical gap, never a reason to
		// silently erase the step which used to cite it.
		missingArtifacts, err := deliveryMissingArtifacts(tx, id, f.DeliveryDetails)
		if err != nil {
			return err
		}
		if len(deliveryMissing(f.DeliveryDetails, traffic.Bindings)) > 0 || len(missingArtifacts) > 0 {
			return nil
		}
	}
	details := &FindingDeliveryDetails{SchemaVersion: 1, Source: "recorded_evidence", Prerequisites: []string{}, Steps: []FindingDeliveryStep{},
		Provenance: fmt.Sprintf("自动整理本发现 #%d 的已保存材料和明确绑定的原件；不新增请求、不推定执行顺序或漏洞结论。报文完整正文在原件及报告流量章节。", id)}
	appendStep := func(step FindingDeliveryStep) {
		if len(details.Steps) < 64 {
			details.Steps = append(details.Steps, step)
		}
	}
	if strings.TrimSpace(f.Evidence) != "" {
		appendStep(FindingDeliveryStep{Title: "已有登记材料", Description: deliveryRecordedText(f.Evidence, 8192),
			Proves: "沿用原登记内容；自动整理不新增验证结论。"})
	}
	if f.TaskID != nil && f.NodeID != nil {
		var raw []byte
		var expID int64
		err = tx.QueryRow(`SELECT n.payload->'finding_provenance',n.exploration_id FROM exploration_nodes n JOIN tasks t ON t.exploration_id=n.exploration_id WHERE n.id=$1 AND t.id=$2`, *f.NodeID, *f.TaskID).Scan(&raw, &expID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var provenance FindingProvenance
		if len(raw) > 0 && json.Unmarshal(raw, &provenance) == nil {
			for _, source := range provenance.Sources {
				if source.ActivityID <= 0 || len(details.Steps) >= 64 {
					continue
				}
				var text string
				err = tx.QueryRow(`SELECT COALESCE(detail,summary,'') FROM activity WHERE id=$1 AND exploration_id=$2 AND kind IN ('tool_result','tool_late_result') AND NOT is_error`, source.ActivityID, expID).Scan(&text)
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				if err != nil {
					return err
				}
				sum := sha256.Sum256([]byte(text))
				if hex.EncodeToString(sum[:]) != source.Digest {
					continue
				}
				appendStep(FindingDeliveryStep{Title: fmt.Sprintf("已保存执行回执 #%d", source.ActivityID),
					Observation: deliveryRecordedText(text, 8192), Description: "来自本发现已登记且摘要校验一致的回执。", Proves: "登记用途：" + source.Role})
			}
			if ref := provenance.Verification; ref != nil {
				var payload []byte
				var nodeID int64
				var state string
				err = tx.QueryRow(`SELECT id,payload,state FROM exploration_nodes WHERE exploration_id=$1 AND kind='fact' AND payload->'verification'->>'id'=$2 ORDER BY id DESC LIMIT 1`, expID, ref.ID).Scan(&nodeID, &payload, &state)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				var value struct {
					Verification *VerificationRecord `json:"verification"`
				}
				if err == nil && json.Unmarshal(payload, &value) == nil && value.Verification != nil {
					v := value.Verification
					if v.Revision == ref.ExpectedRevision && v.Target == ref.Target && state != "dismissed" {
						details.EntryPoint = deliveryRecordedText(v.Target.Method+" "+v.Target.Endpoint, 2048)
						details.Prerequisites = []string{"已登记身份：" + v.Target.Identity, "已登记输入：" + v.Target.Input, "已登记验证类型：" + v.Target.Technique, "已登记条件变体：" + v.Target.Variant}
						for _, missing := range v.MissingPrerequisites {
							if len(details.Prerequisites) < 32 {
								details.Prerequisites = append(details.Prerequisites, deliveryRecordedText("未满足："+missing, 2048))
							}
						}
						appendStep(FindingDeliveryStep{Title: fmt.Sprintf("验证记录 #%d · 修订 %d", nodeID, v.Revision), Description: v.Summary, Observation: v.Observation,
							Proves: "沿用原验证状态：" + v.State + "；完整条件及判断以原记录为准。"})
					}
				}
			}
		}
	}
	for _, b := range traffic.Bindings {
		if details.EntryPoint == "" {
			details.EntryPoint = deliveryRecordedText(b.Snapshot.Method+" "+b.Snapshot.URL, 2048)
		}
		appendStep(FindingDeliveryStep{Title: deliveryRecordedText(b.Snapshot.Method+" "+b.Snapshot.URL, 512), Description: deliveryRecordedText(b.Note, 8192),
			Observation: fmt.Sprintf("已保存 HTTP 状态码 %d；请求正文 %d 字节，响应正文 %d 字节。状态码本身不构成漏洞验证结论。", b.Snapshot.Status, b.Snapshot.ReqLen, b.Snapshot.RespLen),
			Proves:      "原件登记用途：" + b.Role, BindingIDs: []string{strconv.FormatInt(b.ID, 10)}})
	}
	// Only explicitly finding-owned images are carried; same-task or time-nearby
	// attachments do not establish a relationship to any particular step.
	var hasArtifacts bool
	if err := tx.QueryRow(`SELECT to_regclass('task_artifacts') IS NOT NULL`).Scan(&hasArtifacts); err != nil {
		return err
	}
	if hasArtifacts {
		rows, err := tx.Query(`SELECT id::text FROM task_artifacts WHERE finding_id=$1 AND task_id=$2 AND kind='image' ORDER BY id`, id, findingTaskString(f))
		if err != nil {
			return err
		}
		for rows.Next() {
			var artifactID string
			if err = rows.Scan(&artifactID); err != nil {
				rows.Close()
				return err
			}
			appendStep(FindingDeliveryStep{Title: "已归属本发现的截图 #" + artifactID, Description: "未按时间或步骤位置推定截图对应哪次操作。", ArtifactIDs: []string{artifactID}})
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	if len(details.Steps) == 0 {
		if f.DeliveryDetails == nil {
			return nil
		}
		details.Provenance += " 原引用已不存在；保留旧材料供核对。"
		return nil // never erase previously recorded steps when originals disappear
	}
	if len(details.Steps) == 64 {
		details.Provenance += " 本卡最多展示64项材料，其余原件仍保留在本发现。"
	}
	details, err = normalizeFindingDelivery(details)
	if err != nil {
		return err
	}
	f.DeliveryDetails = details
	return nil
}

func findingTaskString(f *DBFinding) string {
	if f.TaskID == nil {
		return ""
	}
	return strconv.FormatInt(*f.TaskID, 10)
}

func deliveryRecordedText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	const note = "\n[此字段为记录摘录；完整原文保留在来源记录中。]"
	end := limit - len(note)
	for end > 0 && !utf8.ValidString(text[:end]) {
		end--
	}
	return text[:end] + note
}

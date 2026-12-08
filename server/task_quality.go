package server

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"gondar/db"
)

// Quality is an optional enrichment. Its failure cannot discard a report and
// evidence review that have already been read successfully.
func reportWithTaskQuality(ctx context.Context, taskID int64, markdown string, load func(context.Context, int64) (*db.TaskQuality, error)) string {
	quality, err := load(ctx, taskID)
	if err != nil || quality == nil {
		log.Printf("[report] task=%d 覆盖与交付摘要不可用: %v", taskID, err)
		return markdown + "\n## 覆盖与交付质量\n\n附加统计暂不可用；已保存的报告和证据复核结果照常交付。未据此判定覆盖完成或目标安全。\n"
	}
	return markdown + taskQualityMarkdown(quality)
}

func (s *Server) taskQuality(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	pg := s.pg(w)
	if pg == nil {
		return
	}
	q, err := pg.TaskQuality(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "读取覆盖与交付质量失败")
		return
	}
	if q == nil {
		writeErr(w, http.StatusNotFound, "任务不存在")
		return
	}
	writeJSON(w, http.StatusOK, q)
}

func taskQualityMarkdown(q *db.TaskQuality) string {
	var b strings.Builder
	b.WriteString("\n## 覆盖与交付质量\n\n")
	b.WriteString("仅统计本任务已登记的目标与材料；未登记范围仍未知。零发现不代表低质量或已证明安全，本摘要不改变任务状态。\n\n")
	fmt.Fprintf(&b, "- 目标：共 %d，有有效证明引用 %d，未证明 %d。\n", q.Goals.Total, q.Goals.WithEvidence, q.Goals.Unproven)
	if c := q.VerificationCoverage; c != nil {
		if c.PlanDeclared {
			fmt.Fprintf(&b, "- 验证覆盖对账：计划修订 %d，共 %d 格，已有验证记录 %d，有效阴性或已证实 %d，剩余缺口 %d（未测 %d、受阻 %d、缺前提 %d、不确定 %d）；计划外已登记 %d。仅统计已声明计划，未规划范围仍未知。\n", c.PlanRevision, c.Planned, c.WithRecords, c.Verified, c.Gaps, c.States[db.VerificationNotTested], c.States[db.VerificationBlocked], c.States[db.VerificationMissingPrerequisite], c.States[db.VerificationInconclusive], c.UnplannedRecorded)
		} else {
			fmt.Fprintf(&b, "- 验证覆盖对账：尚未声明有效覆盖计划，已登记验证格 %d；计划及未规划范围仍未知，不能据此声称覆盖完成。\n", c.Recorded)
		}
	}
	fmt.Fprintf(&b, "- 发现：共 %d，纳入交付 %d，已排除 %d；缺少证据 %d、缺少报告 %d、报告证据版本落后 %d。\n", q.Findings.Total, q.Findings.Active, q.Findings.Excluded, q.Findings.MissingEvidence, q.Findings.MissingReport, q.Findings.StaleReport)
	fmt.Fprintf(&b, "- 当前证据复核：支持 %d、材料不足 %d、冲突 %d、错误 %d、待复核 %d、已过期 %d。\n", q.Reviews.Confirmed, q.Reviews.Insufficient, q.Reviews.Conflicting, q.Reviews.Error, q.Reviews.Pending, q.Reviews.Stale)
	fmt.Fprintf(&b, "- 资源：已创建但未清理或状态待确认 %d，待创建 %d，已清理 %d。\n", q.Resources.Uncleaned, q.Resources.Planned, q.Resources.Cleaned)
	fmt.Fprintf(&b, "- 缺口与阻塞：共 %d 项，以下展示 %d 项。\n\n", q.BlockerTotal, len(q.Blockers))
	escape := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\r", " ", "\n", " ", "\\", "\\\\", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]", "`", "\\`")
	for _, item := range q.Blockers {
		fmt.Fprintf(&b, "- %s #%s：%s\n", qualityKindLabel(item.Kind), item.ID, escape.Replace(item.Summary))
	}
	return b.String()
}

func qualityKindLabel(kind string) string {
	switch kind {
	case "goal":
		return "目标"
	case "finding":
		return "发现"
	case "resource":
		return "资源"
	case "verification":
		return "验证"
	case "wait":
		return "等待条件"
	default:
		return "意图"
	}
}

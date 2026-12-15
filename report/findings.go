package report

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"gondar/db"
)

// 发现页「导出」用的渲染:把一批 findings 表行渲染成汇总 Markdown、单条 Markdown、
// 或 CSV。JSON 由 server 层直接用 DTO 序列化,不在此处。

// sortFindingsForExport 按严重等级降序、再按时间倒序排,与汇总报告的分组一致。
func sortFindingsForExport(fs []*db.DBFinding) {
	sort.SliceStable(fs, func(i, j int) bool {
		ri, rj := sevRank[fs[i].Severity], sevRank[fs[j].Severity]
		if ri != rj {
			return ri < rj // sevRank 越小越严重
		}
		return fs[i].CreatedAt.After(fs[j].CreatedAt)
	})
}

// findingTitle 取漏洞可读标题:名称 → 类别 → 「未分类」。
func findingTitle(f *db.DBFinding) string {
	return nz(f.Name, nz(f.VulnClass, "未分类"))
}

// FindingsMarkdown 把一批 findings 整合成一份汇总报告(摘要 + 按严重等级分组,
// 每条含类别/状态/所属任务/证据/详细报告)。
func FindingsMarkdown(fs []*db.DBFinding, generatedAt time.Time, assetNames ...map[int64]string) string {
	items := append([]*db.DBFinding(nil), fs...)
	sortFindingsForExport(items)

	var b strings.Builder
	b.WriteString("# 漏洞发现汇总报告\n\n")
	fmt.Fprintf(&b, "- **生成时间**：%s\n", generatedAt.Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&b, "- **发现总数**：%d 个\n\n", len(items))

	// 摘要:各严重等级计数。
	counts := map[string]int{}
	for _, f := range items {
		counts[f.Severity]++
	}
	b.WriteString("## 摘要\n\n")
	b.WriteString("| 严重等级 | 数量 |\n| --- | --- |\n")
	for _, s := range []struct{ key, label string }{
		{"critical", "严重"}, {"high", "高危"}, {"medium", "中危"}, {"low", "低危"},
	} {
		fmt.Fprintf(&b, "| %s | %d |\n", s.label, counts[s.key])
	}
	b.WriteString("\n")

	if len(items) == 0 {
		b.WriteString("_无匹配的漏洞。_\n")
		return b.String()
	}

	b.WriteString("## 漏洞明细\n\n")
	for i, f := range items {
		fmt.Fprintf(&b, "### %d. [%s] %s\n\n", i+1, strings.ToUpper(nz(f.Severity, "info")), findingTitle(f))
		writeFindingDeliveryMetadata(&b, f, markdownAssetNames(assetNames))
		if f.VulnClass != "" {
			fmt.Fprintf(&b, "- **类别**：%s\n", f.VulnClass)
		}
		fmt.Fprintf(&b, "- **状态**：%s\n", nz(f.Status, "pending"))
		if desc := strings.TrimSpace(f.TaskDescription); desc != "" {
			fmt.Fprintf(&b, "- **所属任务**：%s\n", desc)
		}
		fmt.Fprintf(&b, "- **发现时间**：%s\n", f.CreatedAt.Format("2006-01-02 15:04:05"))
		if worker := strings.TrimSpace(f.Worker); worker != "" {
			fmt.Fprintf(&b, "- **发现者**：%s\n", worker)
		}
		b.WriteString("\n")
		if s := strings.TrimSpace(f.Summary); s != "" {
			fmt.Fprintf(&b, "%s\n\n", s)
		}
		if draft := RemediationDraft(f, LocaleZhCN); draft != "" {
			b.WriteString(draft + "\n\n")
		} else {
			b.WriteString("**详细报告：**\n\n")
			b.WriteString(f.Report)
			b.WriteString("\n\n")
		}
		b.WriteString("**证据与观察**\n\n")
		if e := strings.TrimSpace(f.Evidence); e != "" {
			b.WriteString(evidenceMarkdownBlock(e))
		}
		writeFindingObservationsMarkdown(&b, f)
		writeFindingReviewMarkdown(&b, f)
		writeDeliveryDetailsMarkdown(&b, f)
		b.WriteString(findingTrafficMarkdown(f, false))
		b.WriteString("---\n\n")
	}
	return b.String()
}

// SingleFindingMarkdown 渲染单条漏洞为一份独立 Markdown(用于「一漏洞一文件」打包)。
func SingleFindingMarkdown(f *db.DBFinding, generatedAt time.Time, assetNames ...map[int64]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# [%s] %s\n\n", strings.ToUpper(nz(f.Severity, "info")), findingTitle(f))
	writeFindingDeliveryMetadata(&b, f, markdownAssetNames(assetNames))
	if f.VulnClass != "" {
		fmt.Fprintf(&b, "- **类别**：%s\n", f.VulnClass)
	}
	fmt.Fprintf(&b, "- **严重等级**：%s\n", nz(f.Severity, "info"))
	fmt.Fprintf(&b, "- **状态**：%s\n", nz(f.Status, "pending"))
	if desc := strings.TrimSpace(f.TaskDescription); desc != "" {
		fmt.Fprintf(&b, "- **所属任务**：%s\n", desc)
	}
	fmt.Fprintf(&b, "- **发现时间**：%s\n", f.CreatedAt.Format("2006-01-02 15:04:05"))
	if worker := strings.TrimSpace(f.Worker); worker != "" {
		fmt.Fprintf(&b, "- **发现者**：%s\n", worker)
	}
	fmt.Fprintf(&b, "- **生成时间**：%s\n\n", generatedAt.Format("2006-01-02 15:04:05"))
	if s := strings.TrimSpace(f.Summary); s != "" {
		fmt.Fprintf(&b, "## 概述\n\n%s\n\n", s)
	}
	if draft := RemediationDraft(f, LocaleZhCN); draft != "" {
		b.WriteString("## 整改报告草稿\n\n" + draft + "\n\n")
	} else {
		b.WriteString("## 详细报告\n\n")
		b.WriteString(f.Report + "\n\n")
	}
	b.WriteString("## 证据与观察\n\n")
	if e := strings.TrimSpace(f.Evidence); e != "" {
		b.WriteString(evidenceMarkdownBlock(e))
	}
	writeFindingObservationsMarkdown(&b, f)
	writeFindingReviewMarkdown(&b, f)
	writeDeliveryDetailsMarkdown(&b, f)
	b.WriteString(findingTrafficMarkdown(f, true))
	return b.String()
}

func findingDeliveryLines(f *db.DBFinding) []string {
	reportVersion := "未绑定"
	if !db.FindingNeedsReportDraft(f) && f.ReportEvidenceVersion >= 0 {
		reportVersion = fmt.Sprint(f.ReportEvidenceVersion)
	}
	lines := []string{
		fmt.Sprintf("原报告编号:#%d", f.ID),
		fmt.Sprintf("当前证据版本:%d · 报告依据版本:%s", f.EvidenceVersion, reportVersion),
	}
	if f.TaskID != nil {
		lines = append(lines, fmt.Sprintf("原任务编号:#%d", *f.TaskID))
	}
	if len(f.AssetIDs) == 0 {
		lines = append(lines, "影响范围:尚未关联影响资产。")
	}
	switch {
	case db.FindingNeedsReportDraft(f):
		lines = append(lines, "报告状态:已有整改草稿，详细报告待审阅补全。")
	case f.ReportEvidenceVersion < 0:
		lines = append(lines, "报告状态:未绑定证据版本，报告依据待核对。")
	case findingReportStale(f):
		lines = append(lines, "报告状态:证据已更新，详细报告待核对。")
	default:
		lines = append(lines, "报告状态:详细报告已交付")
	}
	return lines
}

func findingReportStale(f *db.DBFinding) bool {
	return !db.FindingNeedsReportDraft(f) && f.ReportEvidenceVersion >= 0 && f.EvidenceVersion != f.ReportEvidenceVersion
}

func markdownAssetNames(maps []map[int64]string) map[int64]string {
	if len(maps) == 0 {
		return nil
	}
	return maps[0]
}

var markdownAssetText = strings.NewReplacer(`\`, `\\`, "\r", " ", "\n", " ", "`", "\\`", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]", "<", "\\<", ">", "\\>")

func writeFindingDeliveryMetadata(b *strings.Builder, f *db.DBFinding, assetNames map[int64]string) {
	for _, line := range findingDeliveryLines(f) {
		fmt.Fprintf(b, "- %s\n", line)
	}
	if len(f.AssetIDs) > 0 {
		labels := make([]string, 0, len(f.AssetIDs))
		for _, id := range f.AssetIDs {
			label := fmt.Sprintf("资产 #%d", id)
			if name := strings.TrimSpace(assetNames[id]); name != "" {
				label = markdownAssetText.Replace(name) + "（" + label + "）"
			}
			labels = append(labels, label)
		}
		fmt.Fprintf(b, "- 影响资产:%s\n", strings.Join(labels, "、"))
	}
}

func findingReviewLines(f *db.DBFinding) []string {
	if f.ReportReviewStale {
		return []string{"材料或原报告已更新，此版本尚无复核结果。"}
	}
	if f.ReportReview == nil {
		return nil
	}
	review := f.ReportReview
	labels := map[string]string{
		db.ReportReviewSupported:    "有证据支持",
		db.ReportReviewInsufficient: "材料不足",
		db.ReportReviewConflicting:  "证据冲突",
		db.ReportReviewUnavailable:  "复核未完成，已交付现有材料",
	}
	lines := []string{labels[review.State], review.Reason}
	if len(review.References) > 0 {
		lines = append(lines, "已存响应编号 "+strings.Join(review.References, "、"))
	}
	return lines
}

func writeFindingReviewMarkdown(b *strings.Builder, f *db.DBFinding) {
	if lines := findingReviewLines(f); len(lines) > 0 {
		b.WriteString("\n**已有证据复核**\n\n")
		b.WriteString(evidenceMarkdownBlock(strings.Join(lines, "\n")))
	}
}

var unsafeFilenameChars = regexp.MustCompile(`[^\p{Han}\p{L}\p{N}._-]+`)

// FindingFilename 为「一漏洞一文件」生成安全的 .md 文件名,形如
// `critical_SQL注入__123.md`。编号后缀不参与标题截断，避免长同标题在 ZIP 内重名。
func FindingFilename(f *db.DBFinding) string {
	sev := nz(f.Severity, "info")
	title := findingTitle(f)
	name := fmt.Sprintf("%s_%s", sev, title)
	name = unsafeFilenameChars.ReplaceAllString(name, "_")
	name = strings.Trim(name, "._")
	if name == "" {
		name = "finding"
	}
	// 防御性:再剥一层路径,杜绝 zip slip。
	name = path.Base(name)
	suffix := fmt.Sprintf("__%d", f.ID)
	budget := 120 - len(suffix)
	if len(name) > budget {
		name = name[:budget]
		for !utf8.ValidString(name) {
			name = name[:len(name)-1]
		}
	}
	return name + suffix + ".md"
}

func evidenceMarkdownBlock(text string) string {
	longest, run := 0, 0
	for _, r := range text {
		if r == '`' {
			run++
			if run > longest {
				longest = run
			}
		} else {
			run = 0
		}
	}
	fence := strings.Repeat("`", max(3, longest+1))
	return fence + "\n" + text + "\n" + fence + "\n\n"
}

// FindingsCSV 把一批 findings 渲染成 CSV(带 UTF-8 BOM,便于 Excel 正确识别中文)。
// 不含大段 report/evidence 全文,只放摘要类字段;需要全文用 Markdown/JSON 导出。
func FindingsCSV(fs []*db.DBFinding) []byte {
	items := append([]*db.DBFinding(nil), fs...)
	sortFindingsForExport(items)

	var buf bytes.Buffer
	buf.WriteString("\xEF\xBB\xBF") // UTF-8 BOM
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"ID", "名称", "类别", "严重等级", "状态", "所属任务", "发现时间", "概述", "流量证据数量", "流量证据ID"})
	for _, f := range items {
		_ = w.Write([]string{
			fmt.Sprintf("%d", f.ID),
			findingTitle(f),
			f.VulnClass,
			nz(f.Severity, "info"),
			nz(f.Status, "pending"),
			f.TaskDescription,
			f.CreatedAt.Format("2006-01-02 15:04:05"),
			strings.TrimSpace(f.Summary),
			fmt.Sprint(len(f.TrafficBindings)), findingTrafficIDs(f),
		})
	}
	w.Flush()
	return buf.Bytes()
}

func findingTrafficIDs(f *db.DBFinding) string {
	ids := make([]string, 0, len(f.TrafficBindings))
	for _, b := range f.TrafficBindings {
		ids = append(ids, fmt.Sprint(b.ID))
	}
	return strings.Join(ids, ",")
}

func findingTrafficMarkdown(f *db.DBFinding, attachments bool) string {
	stale := findingReportStale(f)
	if len(f.TrafficBindings) == 0 && !stale {
		return ""
	}
	var out strings.Builder
	out.WriteString("\n## 关联流量证据\n\n")
	fmt.Fprintf(&out, "证据版本：%d；绑定数量：%d。\n\n", f.EvidenceVersion, len(f.TrafficBindings))
	if stale {
		out.WriteString("证据已变更，详细报告待更新。\n\n")
	}
	for i, b := range f.TrafficBindings {
		fmt.Fprintf(&out, "%d. **证据 #%d · %s** — `%s %s`，状态码 %d\n", i+1, b.ID, b.Role, b.Snapshot.Method, strings.ReplaceAll(b.Snapshot.URL, "`", "%60"), b.Snapshot.Status)
		if b.Note != "" {
			fmt.Fprintf(&out, "   %s\n", strings.ReplaceAll(b.Note, "\n", "\n   "))
		}
		if attachments {
			fmt.Fprintf(&out, "   [请求报文](evidence/%d/%d/request.http) · [响应报文](evidence/%d/%d/response.http)\n", f.ID, b.ID, f.ID, b.ID)
		}
		writeCompleteTrafficMarkdown(&out, f, b)
	}
	out.WriteString("\n")
	return out.String()
}

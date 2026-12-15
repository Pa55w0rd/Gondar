package report

// Deterministic report layouts. Saved narratives and evidence remain original
// text; switching layout language never invokes a model or drops that text.
import (
	"fmt"
	"sort"
	"strings"
	"time"

	"gondar/db"
)

func localizedDocx(locale Locale, image func(int64) ([]byte, string, bool)) *Docx {
	d := NewDocx()
	d.locale = locale
	embedGongwenFonts(d)
	d.SetArtifactImageResolver(image)
	return d
}

func localizedCover(d *Docx, title, customer, classification string, generated time.Time) {
	l := d.locale.text
	for range 6 {
		d.CoverLine("", 0, false)
	}
	d.CoverLine(title, 44, true)
	if customer != "" {
		d.CoverLine(l("委托方: ", "委託方: ", "Client: ")+customer, 28, false)
	}
	if classification == "" || classification == "内部资料 · 仅限授权方" {
		classification = l("内部资料 · 仅限授权方", "內部資料 · 僅限授權方", "Internal material · Authorized recipients only")
	}
	d.CoverLine(classification, 24, false)
	d.CoverLine(l("报告生成时间: ", "報告產生時間: ", "Generated: ")+FormatTimeUTC(generated), 24, false)
	d.P(l("版式语言与正文语言分别处理：原报告、观察与报文沿用原文，未作全文翻译。", "版式語言與正文語言分別處理：原報告、觀察與報文沿用原文，未作全文翻譯。", "Layout language only: saved reports, observations and packets retain their original language; no full-text translation is performed."))
	d.PageBreak()
	d.TOC()
	d.PageBreak()
}

func severityLabel(locale Locale, severity string) string {
	switch strings.ToLower(severity) {
	case "critical":
		return locale.text("严重", "嚴重", "Critical")
	case "high":
		return locale.text("高危", "高風險", "High")
	case "medium":
		return locale.text("中危", "中風險", "Medium")
	case "low":
		return locale.text("低危", "低風險", "Low")
	default:
		return severity
	}
}

func writeLocalizedFinding(d *Docx, f *db.DBFinding, names map[int64]string) {
	l := d.locale.text
	d.P(fmt.Sprintf("%s #%d", l("原报告编号", "原報告編號", "Original finding"), f.ID))
	if f.TaskID != nil {
		d.P(fmt.Sprintf("%s #%d", l("原任务编号", "原任務編號", "Source task"), *f.TaskID))
	}
	d.P(l("类别 / 严重度 / 状态: ", "類別 / 嚴重度 / 狀態: ", "Category / severity / status: ") + f.VulnClass + " / " + severityLabel(d.locale, f.Severity) + " / " + f.Status)
	reportVersion := l("未绑定", "未綁定", "Unbound")
	if !db.FindingNeedsReportDraft(f) && f.ReportEvidenceVersion >= 0 {
		reportVersion = fmt.Sprint(f.ReportEvidenceVersion)
	}
	d.P(fmt.Sprintf("%s %d · %s %s", l("当前证据版本", "目前證據版本", "Current evidence version"), f.EvidenceVersion, l("报告依据版本", "報告依據版本", "Report evidence version"), reportVersion))
	switch {
	case db.FindingNeedsReportDraft(f):
		d.P(l("已有整改草稿，详细报告待审阅补全。", "已有整改草稿，詳細報告待審閱補全。", "Remediation draft available. Detailed report pending review."))
	case f.ReportEvidenceVersion < 0:
		d.P(l("报告未绑定证据版本，依据待核对。", "報告未綁定證據版本，依據待核對。", "The report is not tied to an evidence version; its basis needs review."))
	case findingReportStale(f):
		d.P(l("证据已更新，原报告待核对。", "證據已更新，原報告待核對。", "Evidence has changed; the saved report needs review."))
	}
	if len(f.AssetIDs) > 0 {
		d.P(l("影响资产: ", "影響資產: ", "Affected assets: ") + assetNames(f.AssetIDs, names))
	} else {
		d.P(l("尚未关联影响资产。", "尚未關聯影響資產。", "No affected assets are linked."))
	}
	d.P(l("发现时间 / 发现者: ", "發現時間 / 發現者: ", "Recorded at / author: ") + FormatTimeUTC(f.CreatedAt) + " / " + f.Worker)
	if f.Summary != "" {
		d.H4(l("摘要（原文）", "摘要（原文）", "Summary (original text)"))
		d.P(f.Summary)
	}
	if draft := RemediationDraft(f, d.locale); draft != "" {
		d.H4(l("整改报告草稿", "整改報告草稿", "Remediation draft"))
		writeMarkdownish(d, draft)
	} else {
		d.H4(l("详细报告（原文）", "詳細報告（原文）", "Detailed report (original text)"))
		writeMarkdownish(d, f.Report)
	}
	d.H4(l("证据与观察", "證據與觀察", "Evidence and observations"))
	if f.Evidence != "" {
		d.Code(f.Evidence)
	}
	writeFindingObservationsDocx(d, f)
	writeDeliveryDetailsDocx(d, f, d.locale)
	d.H4(l("已有证据复核", "已有證據覆核", "Review of saved evidence"))
	if f.ReportReviewStale {
		d.P(l("材料已更新，当前版本待复核。", "材料已更新，目前版本待覆核。", "Material has changed; the current version has not been reviewed."))
	} else if review := f.ReportReview; review != nil {
		d.P(l("登记状态: ", "登記狀態: ", "Recorded state: ") + review.State)
		d.P(review.Reason)
		for _, reference := range review.References {
			d.P(l("原记录引用: ", "原紀錄引用: ", "Saved reference: ") + reference)
		}
	} else {
		d.P(l("尚无复核记录。", "尚無覆核紀錄。", "No review has been recorded."))
	}
	if len(f.TrafficBindings) > 0 {
		d.H4(l("关联流量证据", "關聯流量證據", "Linked traffic evidence"))
		d.P(l("以下按已保存原件列出请求和响应；鉴权遮盖或二进制编码会明确标注。", "以下依已儲存原件列出請求與回應；鑑權遮蓋或二進位編碼會明確標註。", "Requests and responses follow from saved originals; credential masking or binary encoding is explicitly marked."))
		for _, binding := range f.TrafficBindings {
			d.P(fmt.Sprintf("#%d · %s · %s %s · %d", binding.ID, binding.Role, binding.Snapshot.Method, binding.Snapshot.URL, binding.Snapshot.Status))
			d.P(binding.Note)
			d.P(l("快照: ", "快照: ", "Snapshot: ") + binding.Snapshot.ID)
			d.Code(fmt.Sprintf("SHA-256\nrequest: %s\nrequest bytes: %d\nresponse: %s\nresponse bytes: %d", nz(binding.Snapshot.ReqHash, "(not recorded)"), binding.Snapshot.ReqLen, nz(binding.Snapshot.RespHash, "(not recorded)"), binding.Snapshot.RespLen))
			if writeCompleteTrafficDocx(d, f, binding, d.locale) {
				continue
			}
			d.P(l("当前材料未载入完整正文，以下仅列报文头。", "目前材料未載入完整正文，以下僅列報文標頭。", "Full bodies were not loaded; only headers follow."))
			d.Code(binding.Snapshot.ReqHead)
			d.Code(binding.Snapshot.RespHead)
		}
	}
}

func buildLocalizedFindingDocx(in FindingDocxInput) *Docx {
	d := localizedDocx(in.Locale, in.ArtifactImage)
	d.deliveryImage = in.DeliveryImage
	title := "[" + severityLabel(in.Locale, in.Finding.Severity) + "] " + findingTitle(in.Finding)
	d.SetHeaderText(title)
	localizedCover(d, title, in.Customer, in.Classification, in.GeneratedAt)
	d.H1(in.Locale.text("发现与交付材料", "發現與交付材料", "Finding and delivery material"))
	writeLocalizedFinding(d, in.Finding, in.AssetNameMap)
	return d
}

func buildLocalizedTaskDocx(in TaskDocxInput) *Docx {
	d := localizedDocx(in.Locale, in.ArtifactImage)
	d.deliveryImage = in.DeliveryImage
	l := in.Locale.text
	d.SetHeaderText(in.PageHeader)
	localizedCover(d, in.Title, in.Customer, in.Classification, in.GeneratedAt)
	d.H1(l("一、评估概览", "一、評估概覽", "1. Assessment overview"))
	d.P(fmt.Sprintf("%s #%d · %s %d", l("任务", "任務", "Task"), in.TaskID, l("发现总数", "發現總數", "Findings"), len(in.Findings)))
	rows := [][]string{}
	for _, severity := range []string{"critical", "high", "medium", "low"} {
		rows = append(rows, []string{severityLabel(in.Locale, severity), fmt.Sprint(countSev(in.Findings, severity))})
	}
	d.Table([]string{l("严重度", "嚴重度", "Severity"), l("数量", "數量", "Count")}, rows)
	d.H1(l("二、范围与方法", "二、範圍與方法", "2. Scope and method"))
	d.P(in.Goal)
	d.P(in.TestWindow)
	d.P(l("本报告汇编已登记材料；测试范围、实际观察与缺口以原记录为准。", "本報告彙編已登記材料；測試範圍、實際觀察與缺口以原紀錄為準。", "This report compiles saved material. Scope, observations and evidence gaps follow the original records."))
	types := make([]string, 0, len(in.AssetCounts))
	for kind := range in.AssetCounts {
		types = append(types, kind)
	}
	sort.Strings(types)
	rows = nil
	for _, kind := range types {
		rows = append(rows, []string{kind, fmt.Sprint(in.AssetCounts[kind])})
	}
	if len(rows) > 0 {
		d.Table([]string{l("资产类型", "資產類型", "Asset type"), l("数量", "數量", "Count")}, rows)
	}
	d.H1(l("三、发现明细", "三、發現明細", "3. Findings"))
	items := append([]*db.DBFinding{}, in.Findings...)
	sortFindingsForExport(items)
	for i, finding := range items {
		d.H2(fmt.Sprintf("3.%d [%s] %s", i+1, severityLabel(in.Locale, finding.Severity), findingTitle(finding)))
		writeLocalizedFinding(d, finding, in.AssetNames)
	}
	d.H1(l("四、整改材料", "四、整改材料", "4. Remediation material"))
	d.P(l("具体修复建议沿用各发现原报告；优先级参考已登记严重度。未提供的建议保持缺省。", "具體修復建議沿用各發現原報告；優先級參考已登記嚴重度。未提供的建議保持缺省。", "Remediation advice remains in each original report. Recorded severity informs priority; missing advice is left unspecified."))
	if len(in.AppendixAssets) > 0 {
		d.H1(l("附录 A：资产清单", "附錄 A：資產清單", "Appendix A: Asset inventory"))
		types = types[:0]
		for kind := range in.AppendixAssets {
			types = append(types, kind)
		}
		sort.Strings(types)
		for _, kind := range types {
			d.H2(kind)
			assets := in.AppendixAssets[kind]
			for _, asset := range assets[:min(len(assets), TaskAssetAppendixLimit)] {
				d.Bullet(asset)
			}
			if len(assets) > TaskAssetAppendixLimit {
				d.P(fmt.Sprintf("%s %d / %d", l("当前列出", "目前列出", "Listed"), TaskAssetAppendixLimit, len(assets)))
			}
		}
	}
	return d
}

package report

import (
	"fmt"
	"strings"

	"gondar/db"
)

// RemediationDraft assembles a report from recorded facts. The surrounding
// report renders the original summary, assets and observations separately.
func RemediationDraft(f *db.DBFinding, locale Locale) string {
	if !db.FindingNeedsReportDraft(f) {
		return ""
	}
	l := locale.text
	var b strings.Builder
	section := func(title, content string) {
		fmt.Fprintf(&b, "### %s\n\n%s\n\n", title, content)
	}
	section(l("报告依据", "報告依據", "Report basis"),
		fmt.Sprintf(l("发现 #%d，当前证据版本 %d。根据已有材料整理的整改草稿，待资产负责人审阅。",
			"發現 #%d，目前證據版本 %d。根據既有材料整理的整改草稿，待資產負責人審閱。",
			"Finding #%d, evidence version %d. Remediation draft from saved materials, pending owner review."), f.ID, f.EvidenceVersion))
	if len(f.AssetIDs) > 0 {
		section(l("影响范围", "影響範圍", "Scope"),
			fmt.Sprintf(l("已关联 %d 个资产，详见资产清单。逐项确认影响范围及受影响版本。",
				"已關聯 %d 個資產，詳見資產清單。逐項確認影響範圍及受影響版本。",
				"%d linked assets. Check the asset list and confirm impact and affected versions for each asset."), len(f.AssetIDs)))
	} else {
		section(l("影响范围", "影響範圍", "Scope"),
			l("影响资产、受影响版本和业务范围待确认。",
				"影響資產、受影響版本與業務範圍待確認。",
				"Affected assets, versions and business scope require confirmation."))
	}
	section(l("根因与风险", "根因與風險", "Cause and risk"),
		l("对照登记摘要、证据和原件确认根因。补充受影响的数据或业务，以及已验证的影响边界。",
			"對照登記摘要、證據和原件確認根因。補充受影響的資料或業務，以及已驗證的影響邊界。",
			"Review the recorded summary and evidence with the owner. Document the verified cause, affected data or services, and limits of the observed impact."))
	section(l("整改与验收", "整改與驗收", "Remediation and acceptance"),
		l("按登记等级安排整改，明确负责人和完成时间。记录修复措施、部署版本、验收依据及剩余风险。",
			"按登記等級安排整改，明確負責人與完成時間。記錄修復措施、部署版本、驗收依據與剩餘風險。",
			"Prioritize using the recorded severity and assign an owner and due date. Record the fix, deployed version, acceptance evidence and remaining risk."))
	return strings.TrimSpace(b.String())
}

func findingObservationLines(f *db.DBFinding, locale Locale) []string {
	l := locale.text
	lines := make([]string, 0, len(f.Observations))
	for _, item := range f.Observations {
		var verdict string
		switch item.Verdict {
		case "reproduced":
			verdict = l("当时仍可复现", "當時仍可重現", "Reproduced at the time")
		case "fixed":
			verdict = l("当时判定已修复", "當時判定已修復", "Assessed as fixed at the time")
		case "inconclusive":
			verdict = l("当时无法确认", "當時無法確認", "Inconclusive at the time")
		default:
			continue
		}
		evidence := l("原记录无证据正文", "原記錄無證據正文", "No evidence body in the source record")
		if item.HasEvidence {
			evidence = l("证据详见原记录", "證據詳見原記錄", "Evidence in the source record")
		}
		lines = append(lines, fmt.Sprintf("%s #%d · %s · %s · %s", l("历史复测", "歷史複測", "Historical retest"),
			item.ID, FormatTimeUTC(item.RecordedAt), verdict, evidence))
	}
	if len(lines) == 0 {
		lines = append(lines, l("尚无登记复测结论。", "尚無登記複測結論。", "No completed retest outcome has been recorded."))
	}
	return lines
}

func writeFindingObservationsMarkdown(b *strings.Builder, f *db.DBFinding) {
	for _, line := range findingObservationLines(f, LocaleZhCN) {
		fmt.Fprintf(b, "- %s\n", line)
	}
	b.WriteString("\n")
}

func writeFindingObservationsDocx(d *Docx, f *db.DBFinding) {
	for _, line := range findingObservationLines(f, d.locale) {
		d.P(line)
	}
}

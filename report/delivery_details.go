package report

import (
	"fmt"
	"strconv"
	"strings"

	"gondar/db"
)

type Locale string

const (
	LocaleZhCN Locale = "zh-CN"
	LocaleZhTW Locale = "zh-TW"
	LocaleEnUS Locale = "en-US"
)

func ParseLocale(value string) (Locale, error) {
	switch Locale(value) {
	case "", LocaleZhCN:
		return LocaleZhCN, nil
	case LocaleZhTW, LocaleEnUS:
		return Locale(value), nil
	default:
		return "", fmt.Errorf("报告版式语言仅支持zh-CN、zh-TW、en-US")
	}
}

// Only static presentation labels are translated. Saved descriptions, reports,
// observations and original packets are never translated or synthesized.
func (l Locale) text(cn, tw, en string) string {
	if l == LocaleZhTW {
		return tw
	}
	if l == LocaleEnUS {
		return en
	}
	return cn
}

func deliveryBindingExists(f *db.DBFinding, id string) bool {
	for _, binding := range f.TrafficBindings {
		if strconv.FormatInt(binding.ID, 10) == id {
			return true
		}
	}
	return false
}

// Keep a field label beside its first paragraph or image across page breaks.
func (d *Docx) deliveryLabel(text string) {
	for _, line := range strings.Split(text, "\n") {
		fmt.Fprintf(&d.buf, `<w:p><w:pPr><w:keepNext/><w:keepLines/></w:pPr><w:r><w:t xml:space="preserve">%s</w:t></w:r></w:p>`, esc(line))
	}
}

func writeDeliveryDetailsMarkdown(b *strings.Builder, f *db.DBFinding) {
	details := f.DeliveryDetails
	if details == nil {
		return
	}
	b.WriteString("\n**结构化交付材料**\n\n")
	write := func(label, value string) {
		if value != "" {
			fmt.Fprintf(b, "**%s**\n\n%s", label, evidenceMarkdownBlock(value))
		}
	}
	write("验证入口", details.EntryPoint)
	for i, condition := range details.Prerequisites {
		write(fmt.Sprintf("验证前提 %d", i+1), condition)
	}
	for i, step := range details.Steps {
		write(fmt.Sprintf("步骤 %d", i+1), nz(step.Title, "已有材料"))
		for _, field := range [][2]string{{"已有过程说明", step.Description}, {"验证条件与预期", step.Expected}, {"实际观察", step.Observation}, {"支持的结论与局限", step.Proves}, {"请求片段（人工整理）", step.Request}, {"响应片段（人工整理）", step.Response}} {
			write(field[0], field[1])
		}
		if len(step.BindingIDs) == 0 {
			b.WriteString("本步尚未引用报文原件。\n\n")
		}
		for _, id := range step.BindingIDs {
			if deliveryBindingExists(f, id) {
				fmt.Fprintf(b, "- 原件引用：证据 #%s（快照与正文见流量证据或Markdown证据包）。\n", id)
			} else {
				fmt.Fprintf(b, "- 缺口：证据 #%s 已无法取得原件，保留历史说明。\n", id)
			}
		}
		for _, id := range step.ArtifactIDs {
			fmt.Fprintf(b, "- 截图引用：附件 #%s（以本发现归属及原件可用性为准）。\n", id)
		}
		b.WriteString("\n")
	}
	write("材料来源与局限", details.Provenance)
}

func writeDeliveryDetailsDocx(d *Docx, f *db.DBFinding, locale Locale) {
	details := f.DeliveryDetails
	if details == nil {
		return
	}
	l := locale.text
	d.H4(l("结构化交付材料", "結構化交付材料", "Structured delivery material"))
	write := func(label, value string, code bool) {
		if value == "" {
			return
		}
		d.deliveryLabel(label)
		if code {
			d.Code(value)
		} else {
			d.P(value)
		}
	}
	write(l("验证入口", "驗證入口", "Entry point"), details.EntryPoint, false)
	for i, condition := range details.Prerequisites {
		write(fmt.Sprintf("%s %d", l("验证前提", "驗證前提", "Prerequisite"), i+1), condition, false)
	}
	for i, step := range details.Steps {
		d.deliveryLabel(fmt.Sprintf("%s %d: %s", l("步骤", "步驟", "Step"), i+1, step.Title))
		for _, field := range []struct {
			label, value string
			code         bool
		}{
			{l("已有过程说明", "已有過程說明", "Recorded process"), step.Description, false},
			{l("验证条件与预期", "驗證條件與預期", "Conditions and expected result"), step.Expected, false},
			{l("实际观察", "實際觀察", "Recorded observation"), step.Observation, false},
			{l("支持的结论与局限", "支持的結論與局限", "Supported conclusion and limitations"), step.Proves, false},
			{l("请求片段（人工整理）", "請求片段（人工整理）", "Request excerpt (manually recorded)"), step.Request, true},
			{l("响应片段（人工整理）", "回應片段（人工整理）", "Response excerpt (manually recorded)"), step.Response, true},
		} {
			write(field.label, field.value, field.code)
		}
		if len(step.BindingIDs) == 0 {
			d.P(l("本步尚未引用报文原件。", "本步尚未引用報文原件。", "No original packet is referenced by this step."))
		}
		for _, id := range step.BindingIDs {
			if deliveryBindingExists(f, id) {
				d.P(l("原件引用：证据 #", "原件引用：證據 #", "Original evidence #") + id)
			} else {
				d.P(l("缺口：已无法取得原件，保留历史说明；证据 #", "缺口：已無法取得原件，保留歷史說明；證據 #", "Gap: original unavailable; historical description retained; evidence #") + id)
			}
		}
		for _, rawID := range step.ArtifactIDs {
			d.deliveryLabel(l("截图引用：附件 #", "截圖引用：附件 #", "Screenshot artifact #") + rawID)
			id, _ := strconv.ParseInt(rawID, 10, 64)
			inserted := false
			limited := false
			if d.deliveryImage != nil {
				if data, caption, ok := d.deliveryImage(f.ID, id); ok {
					if len(d.images) >= 64 || d.deliveryImageBytes+int64(len(data)) > 24<<20 {
						limited = true
					} else {
						inserted = d.Image(data, caption)
						if inserted {
							d.deliveryImageBytes += int64(len(data))
						}
					}
				}
			}
			if limited {
				d.P(l("已达到本份报告截图展示上限（64张或24MiB）；请查看原始附件。", "已達到本份報告截圖展示上限（64張或24MiB）；請查看原始附件。", "Screenshot display limit reached (64 images or 24 MiB); consult the original attachment."))
			} else if !inserted {
				d.P(l("截图原件不可用或归属已变化；附件 #", "截圖原件不可用或歸屬已變化；附件 #", "Screenshot unavailable or ownership changed; artifact #") + rawID)
			}
		}
	}
	write(l("材料来源与局限", "材料來源與局限", "Material provenance and limitations"), details.Provenance, false)
}

import type { Finding } from "./types";

const REVIEW_LABELS = {
  supported: "有证据支持",
  insufficient: "材料不足",
  conflicting: "证据冲突",
  unavailable: "复核未完成，已交付现有材料",
} as const;

export function findingReviewLabel(finding: Finding): string {
  if (finding.report_review_stale) return "材料已更新，当前版本待复核";
  return finding.report_review ? REVIEW_LABELS[finding.report_review.state] : "尚无 AI 复核记录";
}

export function findingVersionLabel(version: number | undefined): string {
  return version == null || version < 0 ? "未绑定" : String(version);
}

export function findingReportVersionLabel(finding: Finding): string {
  return !finding.remediation_draft && finding.report?.trim() ? findingVersionLabel(finding.report_evidence_version) : "未绑定";
}

export function findingHasStaleReport(finding: Finding): boolean {
  return !!finding.report_stale && findingReportVersionLabel(finding) !== "未绑定";
}

export function findingDeliveryTitle(finding: Finding): string {
  return [finding.name, finding.vulnclass].find((value) => value?.trim()) ?? "未分类";
}

export function findingDeliveryGaps(finding: Finding): string[] {
  const gaps: string[] = [];
  if (!finding.assets?.length) gaps.push("尚未关联影响资产，影响范围待补充。");
  if (finding.remediation_draft) gaps.push("已有整改草稿，详细结论与整改措施待审阅补全。");
  else if (!finding.report?.trim()) gaps.push("尚无详细报告，测试前提、过程和整改建议待补充。");
  else if (finding.report_evidence_version == null || finding.report_evidence_version < 0)
    gaps.push("报告尚未绑定证据版本，报告依据待核对。");
  if (!finding.evidence.trim() && !finding.traffic_count) gaps.push("尚无登记证据或关联流量，结论依据待补充。");
  if (findingHasStaleReport(finding)) gaps.push("证据已更新，原报告的依据版本需要重新核对。");
  if (finding.report_review_stale) gaps.push("材料或原报告已更新，本次复核结果尚未覆盖当前版本。");
  else if (!finding.report_review) gaps.push("尚无 AI 复核记录。");
  else if (finding.report_review.state !== "supported")
    gaps.push(finding.report_review.reason || findingReviewLabel(finding));
  return gaps;
}

const OBSERVATION_VERDICTS = {
  reproduced: "当时仍可复现",
  fixed: "当时判定已修复",
  inconclusive: "当时无法确认",
};

export function findingObservationLine(item: NonNullable<Finding["observations"]>[number]): string {
  const at = new Date(item.recorded_at).toLocaleString("zh-CN");
  const evidence = item.has_evidence ? "证据详见原记录" : "原记录无证据正文";
  return ["历史复测 #" + item.id, at, OBSERVATION_VERDICTS[item.verdict], evidence].join(" · ");
}

function evidenceBlock(text: string): string {
  let length = 3;
  for (const run of text.matchAll(/`+/g)) length = Math.max(length, run[0].length + 1);
  const fence = "`".repeat(length);
  return fence + "\n" + text + "\n" + fence;
}

function inlineText(text: string): string {
  return redactFindingReportText(text)
    .replace(/[\r\n]+/g, " ")
    .replace(/[\\`*_[\]<>|]/g, "\\$&");
}

const masked = "[已隐藏鉴权字段]";
const credentialHeader = "(?:Authorization|Proxy-Authorization|Cookie|Set-Cookie)";
// Only deeper indentation within the same quote belongs to a folded header.
const httpHeaders = new RegExp(
  "^([\\t ]*(?:>[\\t ]*)*)((?:[-*+][\\t ]+)?(?:\\*{1,2}|\\x60)?" +
    credentialHeader +
    "(?:\\*{1,2}|\\x60)?[\\t ]*:(?:\\*{1,2}|\\x60)?)[^\\r\\n]*" +
    "(?:(?:\\r\\n|[\\r\\n])\\1[\\t ]+(?![\\t ]*(?:\\x60{3}|~{3}))[^\\t \\r\\n][^\\r\\n]*)*",
  "gim",
);
// Keep the option, header name, and outer quotes around a redacted argument.
const commandHeaders = new RegExp(
  "((?:^|[\\t ])(?:-H[\\t ]*|--(?:proxy-)?header(?:[\\t ]+|=))(?:\\\\(?:\\r\\n|[\\r\\n])[\\t ]*)?)" +
    "(?:(\\$?)([\"'])([\\t ]*" +
    credentialHeader +
    "[\\t ]*:)" +
    "(?:\\\\(?:\\r\\n|[\\s\\S])|(?!\\3)[^\\\\\\r\\n])*(?:\\3|(?=[\\r\\n]|$))" +
    "|([\\t ]*" +
    credentialHeader +
    "[\\t ]*:)[^\\r\\n]*)",
  "gim",
);
const jsonHeaders = new RegExp('"' + credentialHeader + '"[\\t \\r\\n]*:[\\t \\r\\n]*', "gi");
const jsonScalar = /"(?:\\[^\r\n]|[^"\\\r\n])*"|-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[Ee][+-]?\d+)?|true|false|null/y;

function jsonHeaderValueEnd(text: string, start: number): number {
  if (text[start] !== "[" && text[start] !== "{") {
    jsonScalar.lastIndex = start;
    if (!jsonScalar.test(text)) return start;
    const end = jsonScalar.lastIndex;
    return end === text.length || /[\t \r\n,}\]]/.test(text[end]) ? end : start;
  }
  const closes: string[] = [];
  for (let i = start; i < text.length; i++) {
    switch (text[i]) {
      case '"':
        jsonScalar.lastIndex = i;
        if (!jsonScalar.test(text)) return start;
        i = jsonScalar.lastIndex - 1;
        break;
      case "[":
      case "{":
        closes.push(text[i] === "[" ? "]" : "}");
        break;
      case "]":
      case "}":
        if (text[i] !== closes.pop()) return start;
        if (!closes.length) return i + 1;
        break;
    }
  }
  return start;
}

function lineEnd(text: string, start: number): number {
  const lineBreak = /[\r\n]/g;
  lineBreak.lastIndex = start;
  return lineBreak.exec(text)?.index ?? text.length;
}

// Mask the four named HTTP headers in common evidence formats. Clipboard
// redaction never changes the saved evidence or report.
export function redactFindingReportText(text: string): string {
  const output: string[] = [];
  let kept = 0;
  for (const match of text.matchAll(jsonHeaders)) {
    const index = match.index ?? 0;
    if (index < kept) continue;
    const start = index + match[0].length;
    const valueEnd = jsonHeaderValueEnd(text, start);
    // Evidence excerpts can end inside a header value. The rest of its line
    // belongs to the unparsed value, while the next line stays available.
    const end = valueEnd === start ? lineEnd(text, start) : valueEnd;
    output.push(text.slice(kept, start), JSON.stringify(masked));
    kept = end;
  }
  output.push(text.slice(kept));
  return output
    .join("")
    .replace(commandHeaders, (_match, option, dollar, quote, quotedHeader, bareHeader) =>
      quote ? option + dollar + quote + quotedHeader + " " + masked + quote : option + bareHeader + " " + masked,
    )
    .replace(httpHeaders, (_match, prefix, header) => prefix + header + " " + masked);
}

export function findingDeliveryMarkdown(finding: Finding): string {
  const report = finding.report?.trim();
  const lines = [
    "# " + inlineText(findingDeliveryTitle(finding)),
    "",
    "- 原报告编号 #" + inlineText(finding.id),
    ...(finding.task_id ? ["- 原任务编号 #" + inlineText(finding.task_id)] : []),
    "- 严重等级 " + inlineText(finding.severity),
    "- 处理状态 " + inlineText(finding.status),
    "- 当前证据版本 " + findingVersionLabel(finding.evidence_version),
    "- 报告依据版本 " + findingReportVersionLabel(finding),
    "- AI 复核 " + findingReviewLabel(finding),
    "",
    "## 影响范围",
    "",
    ...(finding.assets?.length
      ? finding.assets.map((asset) => "- " + inlineText(asset.label) + "（资产 #" + inlineText(asset.id) + "）")
      : ["尚未关联影响资产。"]),
    "",
    "## 摘要",
    "",
    finding.summary ? redactFindingReportText(finding.summary) : "尚无摘要。",
    "",
    finding.remediation_draft ? "## 整改报告草稿" : "## 已有详细报告",
    "",
    finding.remediation_draft || (report ? redactFindingReportText(report) : "尚无详细报告。"),
    "",
    "## 证据与观察",
    "",
    finding.evidence.trim() ? evidenceBlock(redactFindingReportText(finding.evidence)) : "尚无登记证据正文。",
    "",
    ...(finding.observations ?? []).map((item) => "- " + inlineText(findingObservationLine(item))),
    "",
    "## 已有证据复核",
    "",
    findingReviewLabel(finding),
  ];
  if (finding.report_review) {
    lines.push("", evidenceBlock(redactFindingReportText(finding.report_review.reason)));
    if (finding.report_review.references?.length) {
      lines.push("", "已存响应编号 " + finding.report_review.references.map(inlineText).join("、"));
    }
  }
  const details = finding.delivery_details;
  if (details) {
    const field = (label: string, value: string) => { if (value) lines.push("", "**" + label + "**", "", evidenceBlock(redactFindingReportText(value))); };
    lines.push("", "## 结构化交付材料");
    field("验证入口", details.entry_point);
    details.prerequisites.forEach((condition, i) => field(`验证前提 ${i + 1}`, condition));
    details.steps.forEach((step, i) => {
      field(`步骤 ${i + 1}`, step.title || "已有材料");
      field("已有过程说明", step.description); field("验证条件与预期", step.expected);
      field("实际观察", step.observation); field("支持的结论与局限", step.proves);
      field("请求片段（人工整理）", step.request); field("响应片段（人工整理）", step.response);
      lines.push("", step.binding_ids.length ? "证据引用编号 " + step.binding_ids.map(inlineText).join("、") : "本步尚未引用报文原件。");
      if (step.artifact_ids?.length) lines.push("", "截图附件编号 " + step.artifact_ids.map(inlineText).join("、"));
    });
    field("材料来源与局限", details.provenance);
  }
  const gaps = findingDeliveryGaps(finding);
  if (gaps.length) lines.push("", "## 交付缺口", "", ...gaps.map((gap) => "- " + inlineText(gap)));
  return lines.join("\n");
}

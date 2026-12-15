import { createElement } from "react";

import { renderToStaticMarkup } from "react-dom/server";
import ts from "typescript";

import { findingDeliveryGaps, findingDeliveryMarkdown, findingReviewLabel } from "./finding-delivery.ts";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

function finding(overrides = {}) {
  return {
    id: "14",
    name: "合成整改验收",
    vulnclass: "fixture",
    severity: "low",
    status: "pending",
    summary: "仅合成材料",
    evidence: "",
    ts: "2026-12-08T00:00:00Z",
    ...overrides,
  };
}

test("remediation draft shows historical verdicts with evidence and leaves the report gap open", () => {
  const f = finding({
    report: "仅用于测试的历史占位",
    report_evidence_version: 2,
    remediation_draft: "根据已有材料整理的整改草稿",
    observations: [{ id: "52", verdict: "reproduced", recorded_at: "2026-12-08T03:00:00Z", has_evidence: true }],
  });
  const text = findingDeliveryMarkdown(f);
  assert.match(text, /## 证据与观察[\s\S]*历史复测 #52.*当时仍可复现.*证据详见原记录/);
  assert.match(text, /报告依据版本 未绑定/);
  assert.match(text, /详细结论与整改措施待审阅补全/);
  assert.doesNotMatch(text, /历史占位|## 复测记录/);
});

test("structured delivery copy retains complete conditions and masks only the copied excerpts", () => {
  const material = { schema_version:1, entry_point:"既有入口", prerequisites:["原身份与环境", "完整输入与判断条件"], provenance:"人工核对；未新增测试", steps:[{title:"原步骤", description:"原过程", expected:"完整预期条件", observation:"已有实际观察", proves:"已存支持范围", request:"Authorization: Bearer fixture-private-step\r\n\r\n````", response:"原响应", binding_ids:["42"],artifact_ids:["7"]}] };
  const copied = findingDeliveryMarkdown(finding({ delivery_details:material }));
  for (const text of ["完整输入与判断条件", "完整预期条件", "已有实际观察", "已存支持范围", "证据引用编号 42", "截图附件编号 7"]) assert.ok(copied.includes(text));
  assert.doesNotMatch(copied,/fixture-private-step/);
  assert.ok(material.steps[0].request.includes("fixture-private-step"));
  assert.ok(copied.includes("`````\nAuthorization:"));
});

test("empty and legacy findings expose concrete gaps instead of inventing conclusions", () => {
  const f = finding();
  const gaps = findingDeliveryGaps(f);
  assert.equal(gaps.length, 4);
  assert.match(gaps.join("\n"), /尚无登记证据/);
  const md = findingDeliveryMarkdown(f);
  assert.match(md, /原报告编号 #14/);
  assert.match(md, /报告依据版本 未绑定/);
  assert.match(md, /尚无 AI 复核记录/);
  assert.doesNotMatch(md, /CVSS|Burp|已验证/);
  assert.match(findingDeliveryGaps(finding({ report: "旧报告" })).join("\n"), /尚未绑定证据版本/);
});

test("report, asset identity and literal evidence survive copy while explicit credential headers are masked", () => {
  const evidence = "HTTP/1.1 200 OK\nSet-Cookie: synthetic-private\n\n```\n# evidence heading\n````";
  const f = finding({
    report: "## 原报告\n已存内容\nAuthorization: Bearer synthetic-private",
    evidence,
    evidence_version: 3,
    report_evidence_version: 2,
    report_stale: true,
    assets: [{ id: "8", label: "fixture.example.test", type: "endpoint" }],
    report_review: { state: "supported", reason: "旧材料解释", references: ["926"] },
    report_review_stale: true,
  });
  const md = findingDeliveryMarkdown(f);
  assert.match(md, /fixture.example.test（资产 #8）/);
  assert.ok(md.includes("`````\nHTTP/1.1 200 OK"));
  assert.match(md, /# evidence heading/);
  assert.match(md, /报告依据版本 2/);
  assert.match(md, /当前版本待复核/);
  assert.match(md, /已存响应编号 926/);
  assert.doesNotMatch(md, /synthetic-private/);
  assert.ok(f.report.includes("synthetic-private"));
  assert.ok(f.evidence.includes("synthetic-private"));
});

test("AI failure and evidence conflict keep their own reasons in the delivery", () => {
  for (const state of ["insufficient", "conflicting", "unavailable"]) {
    const f = finding({ report_review: { state, reason: "缺少当前原件", references: [] } });
    assert.match(findingDeliveryGaps(f).join("\n"), /缺少当前原件/);
    assert.match(findingDeliveryMarkdown(f), /缺少当前原件/);
  }
  assert.match(findingReviewLabel(finding({ report_review: { state: "unavailable", reason: "" } })), /复核未完成/);
});

test("default report version only appears with a saved report and unbound history is not described as updated", () => {
  const versions = { task_id: "91", evidence_version: 0, report_evidence_version: 0 };
  const empty = findingDeliveryMarkdown(finding(versions));
  assert.match(empty, /原任务编号 #91/);
  assert.match(empty, /报告依据版本 未绑定/);
  assert.match(findingDeliveryMarkdown(finding({ ...versions, report: "已保存报告" })), /报告依据版本 0/);
  const unbound = findingDeliveryGaps(
    finding({
      ...versions,
      report: "存档报告",
      report_evidence_version: -1,
      report_stale: true,
    }),
  ).join("\n");
  assert.match(unbound, /尚未绑定证据版本/);
  assert.doesNotMatch(unbound, /证据已更新/);
});

test("clipboard masks credentials in folded headers, commands and JSON while preserving adjacent evidence", () => {
  const report = [
    "```http",
    "HTTP/1.1 200 OK",
    "Authorization: Bearer fixture-report-header",
    "\tfixture-report-folded:part",
    "Location: /kept",
    "```",
    "> Proxy-Authorization: Basic fixture-quoted-line",
    ">  fixture-quoted-folded",
    'curl -H \'Cookie: sid=fixture-command-cookie\' --header="Authorization: Bearer fixture-command-auth" --proxy-header "Proxy-Authorization: Basic fixture-command-proxy" https://example.test/kept',
    `curl --header \\`,
    '  "Set-Cookie: sid=fixture-command-folded" -H "X-Marker: kept"',
    '{"authorization":"Bearer fixture-json-auth","headers":{"Cookie":["fixture-json-value1","fixture-json-value2"],"Set-Cookie":["a=fixture-json-cookie\\"escaped"],"X-Kept":"yes"}}',
  ].join("\r\n");
  const original = finding({
    report,
    evidence: "Cookie: sid=fixture-evidence\n  fixture-evidence-folded\nContent-Type: text/plain",
    report_review: { state: "conflicting", reason: "复核记录\nCookie: fixture-review-cookie\n fixture-review-folded" },
  });
  const copied = findingDeliveryMarkdown(original);
  assert.doesNotMatch(copied, /fixture-(?:report|quoted|command|json|evidence|review)/);
  assert.match(copied, /Location: \/kept/);
  assert.match(copied, /https:\/\/example\.test\/kept/);
  assert.match(copied, /X-Marker: kept/);
  assert.match(copied, /"X-Kept":"yes"/);
  assert.match(copied, /Content-Type: text\/plain/);
  assert.equal(original.report, report);
  assert.match(original.evidence, /fixture-evidence-folded/);
});

test("safe report Markdown renders image descriptions without image tags or preloads", async () => {
  const source = readFileSync(new URL("../components/markdown.tsx", import.meta.url), "utf8");
  const { outputText } = ts.transpileModule(source, {
    compilerOptions: { jsx: ts.JsxEmit.ReactJSX, module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
  });
  const moduleText = outputText.replace(/from ("[^"]+")/g, (_, specifier) => {
    return "from " + JSON.stringify(import.meta.resolve(JSON.parse(specifier)));
  });
  const { Markdown } = await import("data:text/javascript;base64," + Buffer.from(moduleText).toString("base64"));
  const text = "说明\n\n![外部图片](https://example.test/report-image.png)\n\n![本地附件](/api/tasks/1/artifacts/2)";
  const report = renderToStaticMarkup(createElement(Markdown, { text, suppressImages: true }));
  assert.match(report, /外部图片/);
  assert.match(report, /本地附件/);
  assert.doesNotMatch(report, /report-image\.png|\/api\/tasks\/1\/artifacts\/2|<img|rel="preload"/);
  const usual = renderToStaticMarkup(createElement(Markdown, { text }));
  assert.match(usual, /<img[^>]*src="https:\/\/example\.test\/report-image\.png"/);
});

test("truncated JSON header values are masked without consuming the next line or section", () => {
  const findingWithTruncatedHeaders = finding({
    report: [
      '{"headers":{"Authorization":"Bearer fixture-truncated-auth',
      "保留后续说明",
      '{"Set-Cookie":["sid=fixture-truncated-cookie',
    ].join("\r\n"),
    evidence: '{"Proxy-Authorization":\n  "Basic fixture-truncated-proxy',
    report_review: { state: "conflicting", reason: '{"Cookie": fixture-truncated-unquoted' },
  });
  const copy = findingDeliveryMarkdown(findingWithTruncatedHeaders);
  assert.doesNotMatch(copy, /fixture-truncated/);
  assert.match(copy, /保留后续说明/);
  assert.match(copy, /## 证据与观察/);
  assert.match(copy, /## 已有证据复核/);
  assert.match(findingWithTruncatedHeaders.report, /fixture-truncated-auth/);
});

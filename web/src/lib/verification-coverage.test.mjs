import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import ts from "typescript";

const source = readFileSync(new URL("../components/verification-coverage-summary.tsx", import.meta.url), "utf8");
const { outputText } = ts.transpileModule(source, {
  compilerOptions: { jsx: ts.JsxEmit.ReactJSX, module: ts.ModuleKind.ESNext, target: ts.ScriptTarget.ES2022 },
});
const moduleText = outputText.replace(/from ("[^"]+")/g, (_, specifier) => {
  return "from " + JSON.stringify(import.meta.resolve(JSON.parse(specifier)));
});
const { VerificationCoverageSummary } = await import("data:text/javascript;base64," + Buffer.from(moduleText).toString("base64"));
const render = (coverage) => renderToStaticMarkup(createElement(VerificationCoverageSummary, { coverage }));

test("declared coverage renders untested, blocked, prerequisites and uncertainty as gaps", () => {
  const html = render({ plan_declared: true, plan_revision: 3, planned: 6, with_records: 5, verified: 2, gaps: 4,
    unplanned_recorded: 7, states: { not_tested: 1, blocked: 1, missing_prerequisite: 1, inconclusive: 1 } });
  for (const text of ["计划修订 3", "共 6 格", "已有记录 5", "已证实 2", "剩余缺口 4", "未测 1", "受阻 1", "缺前提 1", "不确定 1", "计划外已登记 7", "未规划范围仍未知"]) {
    assert.ok(html.includes(text), text);
  }
  assert.doesNotMatch(html, /100%|全部安全|全覆盖/);
});

test("old task without a plan shows an unknown denominator", () => {
  const html = render({ plan_declared: false, recorded: 12 });
  assert.match(html, /尚未声明有效覆盖计划，已登记验证格 12/);
  assert.match(html, /未规划范围仍未知/);
  assert.doesNotMatch(html, /剩余缺口 0|100%/);
});

test("zero gaps in a declared plan keep unknown conditions visible", () => {
  const html = render({ plan_declared: true, plan_revision: 1, planned: 1, with_records: 1, verified: 1, gaps: 0,
    unplanned_recorded: 0, states: { negative: 1 } });
  assert.match(html, /剩余缺口 0/);
  assert.match(html, /仅统计已声明计划，未规划范围仍未知/);
});

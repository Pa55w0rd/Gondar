import assert from "node:assert/strict";
import test from "node:test";
import { instantiateTaskScene, normalizeSceneTargets, taskTemplateFormDefaults, taskTemplateNeedsTarget } from "./task-scene-templates.ts";

const scene = (kind) => ({
  input_kind: kind,
  max_targets: 100,
  timeout_seconds: 1800,
  seed_first_intent: false,
  coverage_enabled: true,
});

test("batch domains canonicalize, deduplicate and retain exact hosts", () => {
  assert.deepEqual(
    normalizeSceneTargets(scene("domains"), "Console.Example.test.\nconsole.example.test\napi.example.test"),
    ["console.example.test", "api.example.test"],
  );
  for (const target of [
    "*.example.test",
    "https://example.test/a",
    "user@example.test",
    "192.0.2.1",
    "example.test:443",
  ]) {
    assert.throws(() => normalizeSceneTargets(scene("domains"), target));
  }
  assert.throws(
    () =>
      normalizeSceneTargets(scene("domains"), Array.from({ length: 101 }, (_, i) => `h${i}.example.test`).join("\n")),
    /100/,
  );
});

test("batch IP supports canonical IPv6 but refuses CIDR and ambiguous IPv4", () => {
  assert.deepEqual(normalizeSceneTargets(scene("ips"), "192.0.2.1\n192.0.2.1\n2001:0db8::1\n[2001:db8::1]"), [
    "192.0.2.1",
    "2001:db8::1",
  ]);
  for (const target of ["192.0.2.0/24", "127.1", "0x7f000001", "192.000.2.1", "256.2.3.4", "https://example.test"]) {
    assert.throws(() => normalizeSceneTargets(scene("ips"), target));
  }
});

test("single-host URL preserves entry path/port, refuses credentials and wildcards", () => {
  assert.deepEqual(normalizeSceneTargets(scene("host"), "https://Console.Example.test:8443/api#fragment"), [
    "https://console.example.test:8443/api",
  ]);
  for (const target of ["https://user:secret@example.test", "ftp://example.test", "*.example.test", "a.test\nb.test"]) {
    assert.throws(() => normalizeSceneTargets(scene("host"), target));
  }
});

test("scene application renders both fields literally without changing defaults or original", () => {
  const template = {
    id: 7,
    builtin_key: "batch_domains",
    name: "batch",
    description: "list\n{{target}}",
    goal: "check\n{{target}}",
    scene: scene("domains"),
  };
  const rendered = instantiateTaskScene(template, "A.Example.test\na.example.test");
  assert.equal(rendered.description, "list\na.example.test");
  assert.equal(rendered.goal, "check\na.example.test");
  assert.equal(rendered.scene.timeout_seconds, 1800);
  assert.equal(template.description, "list\n{{target}}");
  assert.throws(() => instantiateTaskScene(template, "{{target}}"));
});

test("copied custom templates keep target substitution without inheriting builtin task defaults", () => {
  const custom = { id: 9, name: "copy", description: "scope {{target}}", goal: "verify {{target}}" };
  assert.equal(taskTemplateNeedsTarget(custom), true);
  const rendered = instantiateTaskScene(custom, "literal $& target");
  assert.equal(rendered.goal, "verify literal $& target");
  assert.equal(rendered.scene, undefined);
  assert.equal(taskTemplateNeedsTarget({ description: "ordinary", goal: "task" }), false);
});

test("continuous scene keeps configured timeout, including unlimited, while selecting continuous coverage", () => {
  const preset = { ...scene("text"), inherit_timeout: true, completion_mode: "continuous" };
  for (const timeoutMin of ["0", "240", "1.5"]) {
    const current = { timeoutMin, completionMode: "objective", seedFirstIntent: true, coverageEnabled: false };
    const applied = taskTemplateFormDefaults({ builtin_key: "api_security", scene: preset }, current);
    assert.equal(applied.timeoutMin, timeoutMin);
    assert.equal(applied.completionMode, "continuous");
    assert.equal(applied.seedFirstIntent, false);
    assert.equal(applied.coverageEnabled, true);
    assert.equal(current.completionMode, "objective");
    assert.equal(preset.timeout_seconds, 1800);
  }
});

test("objective scene still applies its explicit suggestion instead of inheriting timeout", () => {
  const applied = taskTemplateFormDefaults(
    { builtin_key: "ctf", scene: { ...scene("text"), seed_first_intent: true, completion_mode: "objective" } },
    { timeoutMin: "240", completionMode: "continuous", seedFirstIntent: false, coverageEnabled: false },
  );
  assert.equal(applied.timeoutMin, "30");
  assert.equal(applied.completionMode, "objective");
  assert.equal(applied.seedFirstIntent, true);
});

test("builtin scene retains task category and scope rules, custom template explicitly supplies its own", () => {
  const rules = [{ action: "block", kind: "domain", pattern: "excluded.example.test", note: "keep boundary", enabled: true }];
  const current = {
    timeoutMin: "240", completionMode: "continuous", seedFirstIntent: false,
    coverageEnabled: true, categoryID: 12, interceptRules: rules,
  };
  const builtin = taskTemplateFormDefaults({ builtin_key: "api_security", category_id: null, intercept_rules: [] }, current);
  assert.equal(builtin.categoryID, 12);
  assert.equal(builtin.interceptRules, rules);
  const custom = taskTemplateFormDefaults({ category_id: 23, intercept_rules: [] }, current);
  assert.equal(custom.categoryID, 23);
  assert.deepEqual(custom.interceptRules, []);
  assert.equal(custom.timeoutMin, "240");
  assert.equal(custom.completionMode, "continuous");
  assert.equal(current.interceptRules, rules);
});

test("specialist scene preserves structured scope literally and does not mutate its source", () => {
  const target = "包：test.apk；后端：https://api.example.test；角色A/角色B；范围说明 $&";
  const template = {
    id: 20, name: "APP", builtin_key: "mobile_app",
    description: "对象 {{target}}", goal: "交付 {{target}}",
    scene: { ...scene("text"), inherit_timeout: true, completion_mode: "continuous" },
  };
  const rendered = instantiateTaskScene(template, target);
  assert.equal(rendered.description, `对象 ${target}`);
  assert.equal(rendered.goal, `交付 ${target}`);
  assert.equal(rendered.scene.inherit_timeout, true);
  assert.equal(template.description, "对象 {{target}}");
});

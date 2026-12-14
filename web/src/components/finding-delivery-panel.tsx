"use client";

import * as React from "react";
import { toast } from "sonner";
import { TrafficEvidenceViewer } from "@/components/traffic-evidence-viewer";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type {
  FindingDelivery,
  FindingDeliveryDetails,
  FindingDeliveryStep,
  FindingTrafficBinding,
  FindingDeliveryArtifact,
} from "@/lib/types";

const emptyDetails = (): FindingDeliveryDetails => ({
  schema_version: 1,
  entry_point: "",
  prerequisites: [],
  steps: [],
  provenance: "",
});
const emptyStep = (): FindingDeliveryStep => ({
  title: "",
  description: "",
  request: "",
  response: "",
  expected: "",
  observation: "",
  proves: "",
  binding_ids: [],
  artifact_ids: [],
});
const stepFields = [
  ["description", "已有过程说明"],
  ["expected", "验证条件与预期"],
  ["observation", "实际观察"],
  ["proves", "这一步支持的结论与局限"],
  ["request", "请求片段（人工整理）"],
  ["response", "响应片段（人工整理）"],
] as const;

export function FindingDeliveryPanel({
  findingId,
  contextTask,
  readOnly,
  onChanged,
}: {
  findingId: string;
  contextTask?: string;
  readOnly?: boolean;
  onChanged: () => void;
}) {
  const [open, setOpen] = React.useState(false);
  const [data, setData] = React.useState<FindingDelivery | null>(null);
  const [bindings, setBindings] = React.useState<FindingTrafficBinding[]>([]);
  const [artifacts, setArtifacts] = React.useState<FindingDeliveryArtifact[]>([]);
  const [draft, setDraft] = React.useState<FindingDeliveryDetails | null>(null);
  const [prerequisites, setPrerequisites] = React.useState("");
  const [error, setError] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const [preview, setPreview] = React.useState<string | null>(null);
  const identity = React.useRef("");
  identity.current = `${findingId}/${contextTask ?? ""}`;

  async function refresh(edit = false) {
    const key = identity.current;
    setBusy(true);
    setError("");
    try {
      const [delivery, traffic] = await Promise.all([
        api.findingDelivery(findingId, contextTask),
        api.findingTraffic(findingId, contextTask),
      ]);
      if (identity.current !== key) return;
      if (delivery.version !== traffic.version) throw new Error("材料刚刚更新，请重新加载后整理。");
      setData(delivery);
      setBindings(traffic.bindings);
      setArtifacts(delivery.artifacts ?? []);
      if (edit) {
        const next = delivery.details ?? emptyDetails();
        setDraft(structuredClone(next));
        setPrerequisites(next.prerequisites.join("\n"));
      }
    } catch (e) {
      if (identity.current === key) setError((e as Error).message);
    } finally {
      if (identity.current === key) setBusy(false);
    }
  }
  // An unopened card does not fetch details for every row in the task list.
  function toggle() {
    const next = !open;
    setOpen(next);
    if (next) void refresh();
  }
  function patchStep(index: number, fields: Partial<FindingDeliveryStep>) {
    setDraft((current) =>
      current
        ? { ...current, steps: current.steps.map((step, i) => (i === index ? { ...step, ...fields } : step)) }
        : current,
    );
  }
  function move(index: number, delta: number) {
    setDraft((current) => {
      if (!current) return current;
      const steps = [...current.steps];
      [steps[index], steps[index + delta]] = [steps[index + delta], steps[index]];
      return { ...current, steps };
    });
  }
  async function save() {
    if (!data || !draft || readOnly) return;
    const key = identity.current;
    setBusy(true);
    setError("");
    try {
      const result = await api.saveFindingDelivery(
        findingId,
        data.version,
        {
          ...draft,
          prerequisites: prerequisites
            .split(/\r?\n/)
            .map((line) => line.trim())
            .filter(Boolean),
        },
        contextTask,
      );
      if (identity.current !== key) return;
      setData(result);
      setDraft(null);
      onChanged();
      toast.success("交付材料已保存");
    } catch (e) {
      if (identity.current === key) setError(`${(e as Error).message}。草稿已保留；材料冲突时请取消编辑并重新加载。`);
    } finally {
      if (identity.current === key) setBusy(false);
    }
  }
  const details = data?.details;
  return (
    <Card>
      <CardHeader className="flex flex-row items-start justify-between gap-2">
        <div>
          <CardTitle>证据驱动的交付</CardTitle>
          <CardDescription>登记发现、绑定证据时自动保存步骤；历史材料可自动整理查看，人工版本保留，报告按已绑定原件读取完整报文。</CardDescription>
        </div>
        <Button size="sm" variant="outline" onClick={toggle} disabled={!!draft}>
          {open ? "收起" : "查看材料"}
        </Button>
      </CardHeader>
      {open && (
        <CardContent className="space-y-4">
          {error && (
            <Alert variant="destructive">
              <AlertDescription>{error}</AlertDescription>
            </Alert>
          )}
          {busy && !data ? (
            <Skeleton className="h-24" />
          ) : !data ? (
            <Button variant="outline" onClick={() => void refresh()}>
              重新加载
            </Button>
          ) : (
            <>
              <div className="flex flex-wrap items-center justify-between gap-2 text-sm">
                <span className="text-muted-foreground">
                  依据当前证据版本 {data.version}
                  {details?.source === "recorded_evidence" ? " · 已从保存记录自动整理" : ""}
                  {readOnly ? " · 来源任务材料，只读" : ""}
                </span>
                {!draft && (
                  <div className="flex gap-2">
                    <Button size="sm" variant="outline" disabled={busy} onClick={() => void refresh()}>
                      刷新
                    </Button>
                    {!readOnly && (
                      <Button size="sm" disabled={busy} onClick={() => void refresh(true)}>
                        整理材料
                      </Button>
                    )}
                  </div>
                )}
              </div>
              {!!data.missing_binding_ids.length && (
                <Alert variant="destructive">
                  <AlertDescription>
                    以下引用已无法取得原件：{data.missing_binding_ids.join("、")}。已有说明仍保留，交付时须注明缺口。
                  </AlertDescription>
                </Alert>
              )}
              {!!data.missing_artifact_ids.length && (
                <Alert variant="destructive">
                  <AlertDescription>
                    以下截图已删除或归属变化：{data.missing_artifact_ids.join("、")}。请核对原件，已有说明仍保留。
                  </AlertDescription>
                </Alert>
              )}
              {draft ? (
                <fieldset disabled={busy} className="space-y-4">
                  <Field>
                    <FieldLabel>验证入口</FieldLabel>
                    <Input
                      value={draft.entry_point}
                      maxLength={2048}
                      onChange={(e) => setDraft({ ...draft, entry_point: e.target.value })}
                    />
                  </Field>
                  <Field>
                    <FieldLabel>完整验证前提（每行一项）</FieldLabel>
                    <Textarea
                      value={prerequisites}
                      onChange={(e) => setPrerequisites(e.target.value)}
                      placeholder="保留身份、环境、输入与判断条件等已有信息"
                    />
                  </Field>
                  {draft.steps.map((step, index) => (
                    <section key={index} className="space-y-3 rounded-md border p-3">
                      <div className="flex flex-wrap items-center gap-2">
                        <strong className="mr-auto text-sm">步骤 {index + 1}</strong>
                        <Button
                          size="sm"
                          variant="outline"
                          disabled={index === 0 || busy}
                          onClick={() => move(index, -1)}
                        >
                          上移
                        </Button>
                        <Button
                          size="sm"
                          variant="outline"
                          disabled={index === draft.steps.length - 1 || busy}
                          onClick={() => move(index, 1)}
                        >
                          下移
                        </Button>
                        <Button
                          size="sm"
                          variant="outline"
                          disabled={busy}
                          onClick={() => setDraft({ ...draft, steps: draft.steps.filter((_, i) => i !== index) })}
                        >
                          移除步骤
                        </Button>
                      </div>
                      <Field>
                        <FieldLabel>步骤标题</FieldLabel>
                        <Input value={step.title} onChange={(e) => patchStep(index, { title: e.target.value })} />
                      </Field>
                      {stepFields.map(([key, label]) => (
                        <Field key={key}>
                          <FieldLabel>{label}</FieldLabel>
                          <Textarea
                            className={key === "request" || key === "response" ? "font-mono text-xs" : ""}
                            value={step[key]}
                            onChange={(e) => patchStep(index, { [key]: e.target.value })}
                          />
                        </Field>
                      ))}
                      <fieldset className="space-y-2">
                        <legend className="mb-2 text-sm font-medium">引用本发现已有的流量证据</legend>
                        {!bindings.length && (
                          <p className="text-muted-foreground text-sm">
                            尚无绑定报文；可以保存已有文字并注明原件缺口。
                          </p>
                        )}
                        {bindings.map((binding) => (
                          <label key={binding.id} className="flex items-start gap-2 break-all text-sm">
                            <input
                              type="checkbox"
                              checked={step.binding_ids.includes(binding.id)}
                              onChange={(e) =>
                                patchStep(index, {
                                  binding_ids: e.target.checked
                                    ? [...step.binding_ids, binding.id]
                                    : step.binding_ids.filter((id) => id !== binding.id),
                                })
                              }
                            />
                            #{binding.id} {binding.snapshot.method} {binding.snapshot.url}
                          </label>
                        ))}
                        {step.binding_ids
                          .filter((id) => !bindings.some((b) => b.id === id))
                          .map((id) => (
                            <Button
                              key={id}
                              size="sm"
                              variant="outline"
                              onClick={() =>
                                patchStep(index, { binding_ids: step.binding_ids.filter((v) => v !== id) })
                              }
                            >
                              移除失效引用 #{id}
                            </Button>
                          ))}
                      </fieldset>
                      <fieldset className="space-y-2">
                        <legend className="mb-2 text-sm font-medium">引用本发现已有的截图</legend>
                        {!artifacts.length && (
                          <p className="text-muted-foreground text-sm">
                            尚无归属本发现的截图；可在证据附件中先核对归属。
                          </p>
                        )}
                        {artifacts.map((a) => (
                          <label key={a.id} className="flex items-center gap-2 text-sm">
                            <input
                              type="checkbox"
                              checked={step.artifact_ids.includes(String(a.id))}
                              onChange={(e) =>
                                patchStep(index, {
                                  artifact_ids: e.target.checked
                                    ? [...step.artifact_ids, String(a.id)]
                                    : step.artifact_ids.filter((id) => id !== String(a.id)),
                                })
                              }
                            />
                            #{a.id} {a.name}
                          </label>
                        ))}
                        {step.artifact_ids
                          .filter((id) => !artifacts.some((a) => String(a.id) === id))
                          .map((id) => (
                            <Button
                              key={id}
                              size="sm"
                              variant="outline"
                              onClick={() =>
                                patchStep(index, { artifact_ids: step.artifact_ids.filter((v) => v !== id) })
                              }
                            >
                              移除失效截图引用 #{id}
                            </Button>
                          ))}
                      </fieldset>
                    </section>
                  ))}
                  <Button
                    variant="outline"
                    disabled={busy || draft.steps.length >= 64}
                    onClick={() => setDraft({ ...draft, steps: [...draft.steps, emptyStep()] })}
                  >
                    增加步骤
                  </Button>
                  <Field>
                    <FieldLabel>材料来源与局限</FieldLabel>
                    <Textarea
                      value={draft.provenance}
                      onChange={(e) => setDraft({ ...draft, provenance: e.target.value })}
                    />
                  </Field>
                  <div className="flex gap-2">
                    <Button disabled={busy} onClick={() => void save()}>
                      保存材料
                    </Button>
                    <Button
                      variant="outline"
                      disabled={busy}
                      onClick={() => {
                        setDraft(null);
                        void refresh();
                      }}
                    >
                      取消编辑
                    </Button>
                  </div>
                </fieldset>
              ) : details ? (
                <div className="space-y-4 text-sm">
                  {details.entry_point && (
                    <p className="whitespace-pre-wrap">
                      <strong>验证入口：</strong>
                      {details.entry_point}
                    </p>
                  )}
                  {!!details.prerequisites.length && (
                    <div>
                      <strong>完整验证前提</strong>
                      <ul className="mt-2 list-disc space-y-1 pl-5">
                        {details.prerequisites.map((p, i) => (
                          <li key={i} className="whitespace-pre-wrap">
                            {p}
                          </li>
                        ))}
                      </ul>
                    </div>
                  )}
                  {details.steps.map((step, i) => (
                    <section key={i} className="space-y-2 rounded-md border p-3">
                      <h4 className="font-semibold">
                        {i + 1}. {step.title || "已有材料"}
                      </h4>
                      {stepFields.map(
                        ([key, label]) =>
                          step[key] && (
                            <div key={key}>
                              <p className="text-muted-foreground">{label}</p>
                              <pre className="overflow-x-auto whitespace-pre-wrap break-words font-sans">
                                {step[key]}
                              </pre>
                            </div>
                          ),
                      )}
                      <div className="flex flex-wrap gap-2">
                        {step.binding_ids.map((id) => (
                          <Button
                            key={id}
                            size="sm"
                            variant="outline"
                            disabled={!bindings.some((b) => b.id === id)}
                            onClick={() => setPreview(id)}
                          >
                            查看原件 #{id}
                          </Button>
                        ))}
                      </div>
                      <div className="flex flex-wrap gap-2">
                        {step.artifact_ids.map((id) => {
                          const a = artifacts.find((value) => String(value.id) === id);
                          return a ? (
                            <a
                              key={id}
                              className="text-primary underline"
                              href={api.artifactUrl(a.task_id, a.id)}
                              target="_blank"
                              rel="noopener noreferrer"
                            >
                              查看截图 #{id}：{a.name}
                            </a>
                          ) : (
                            <span key={id} className="text-destructive">
                              截图 #{id} 已无法引用
                            </span>
                          );
                        })}
                      </div>
                      {!step.binding_ids.length && <p className="text-muted-foreground">本步尚未引用报文原件。</p>}
                    </section>
                  ))}
                  {details.provenance && (
                    <p className="whitespace-pre-wrap">
                      <strong>材料来源与局限：</strong>
                      {details.provenance}
                    </p>
                  )}
                </div>
              ) : (
                <p className="text-muted-foreground text-sm">
                  尚无结构化交付材料。原报告、原证据及已有成果仍可在下方查看。
                </p>
              )}
            </>
          )}
          <TrafficEvidenceViewer
            findingId={findingId}
            bindingId={preview}
            contextTask={contextTask}
            onClose={() => setPreview(null)}
          />
        </CardContent>
      )}
    </Card>
  );
}

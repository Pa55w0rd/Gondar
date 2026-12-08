"use client";

import * as React from "react";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { VerificationCoverageSummary } from "@/components/verification-coverage-summary";
import { api } from "@/lib/api";
import type { TaskQuality } from "@/lib/task-quality";

const kindLabels = {
  goal: "目标",
  intent: "意图",
  verification: "验证",
  finding: "发现",
  resource: "资源",
  wait: "等待条件",
};

export function TaskQualityCard({ taskId }: { taskId: string }) {
  const [quality, setQuality] = React.useState<TaskQuality | null>(null);
  const [error, setError] = React.useState("");
  const [loading, setLoading] = React.useState(false);
  const generation = React.useRef(0);
  const refresh = React.useCallback(async () => {
    const id = ++generation.current;
    setLoading(true);
    setError("");
    try {
      const result = await api.taskQuality(taskId);
      if (id === generation.current) setQuality(result);
    } catch (e) {
      if (id === generation.current) {
        setQuality(null);
        setError(e instanceof Error ? e.message : "读取覆盖与交付质量失败");
      }
    } finally {
      if (id === generation.current) setLoading(false);
    }
  }, [taskId]);
  React.useEffect(() => {
    setQuality(null);
    void refresh();
    return () => {
      ++generation.current;
    };
  }, [refresh]);

  return (
    <Card>
      <CardHeader>
        <div className="flex items-center justify-between gap-2">
          <CardTitle className="text-base">覆盖与交付质量</CardTitle>
          <Button size="sm" variant="outline" disabled={loading} onClick={() => void refresh()}>
            {loading ? "正在读取…" : "刷新摘要"}
          </Button>
        </div>
        <CardDescription>
          仅统计本任务已登记的目标与材料，未登记范围仍未知。零发现不代表低质量或已证明安全；此摘要不改变任务状态。
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-4 text-sm">
        {error && (
          <p role="alert" className="text-destructive">
            {error}
          </p>
        )}
        {loading && !quality && (
          <p role="status" className="text-muted-foreground">
            正在汇总已有证据和交付记录…
          </p>
        )}
        {quality && (
          <>
            <dl className="grid gap-3 sm:grid-cols-2 xl:grid-cols-4">
              <div className="rounded border p-3">
                <dt className="font-medium">目标证明</dt>
                <dd className="mt-1">
                  有有效证据引用 {quality.goals.with_evidence} / {quality.goals.total}
                </dd>
                <dd className="text-muted-foreground">未证明 {quality.goals.unproven}</dd>
              </div>
              <div className="rounded border p-3">
                <dt className="font-medium">发现材料</dt>
                <dd className="mt-1">
                  纳入交付 {quality.findings.active}，共 {quality.findings.total}
                </dd>
                <dd className="text-muted-foreground">
                  缺少证据 {quality.findings.missing_evidence}，已排除 {quality.findings.excluded}
                </dd>
              </div>
              <div className="rounded border p-3">
                <dt className="font-medium">报告缺口</dt>
                <dd className="mt-1">尚未生成 {quality.findings.missing_report}</dd>
                <dd className="text-muted-foreground">未覆盖当前证据版本 {quality.findings.stale_report}</dd>
              </div>
              <div className="rounded border p-3">
                <dt className="font-medium">资源清理</dt>
                <dd className="mt-1">已创建未清理或状态待确认 {quality.resources.uncleaned}</dd>
                <dd className="text-muted-foreground">
                  待创建 {quality.resources.planned}，已清理 {quality.resources.cleaned}
                </dd>
              </div>
            </dl>
            {quality.verification_coverage && (
              <VerificationCoverageSummary coverage={quality.verification_coverage} />
            )}
            <div className="space-y-2">
              <p className="font-medium">当前证据复核</p>
              <div className="flex flex-wrap gap-2">
                {(
                  [
                    ["证据支持", quality.reviews.confirmed],
                    ["材料不足", quality.reviews.insufficient],
                    ["证据冲突", quality.reviews.conflicting],
                    ["错误或不可用", quality.reviews.error],
                    ["待复核", quality.reviews.pending],
                    ["已过期", quality.reviews.stale],
                  ] as const
                ).map(([label, count]) => (
                  <span key={label} className="rounded bg-muted px-2 py-1 text-xs">
                    {label} {count}
                  </span>
                ))}
              </div>
              <p className="text-muted-foreground text-xs">
                复核只适用于对应版本的已存材料，独立于发现处置状态。已排除的误报、忽略、重复和风险接受记录不计入交付缺口。
              </p>
            </div>
            <details className="rounded border p-3" open={quality.blocker_total > 0}>
              <summary className="cursor-pointer font-medium">缺口与阻塞 {quality.blocker_total} 项</summary>
              {quality.blocker_total === 0 ? (
                <p className="mt-2 text-muted-foreground">当前已登记材料中暂无上述缺口；未登记范围仍未知。</p>
              ) : (
                <>
                  <ul className="mt-3 space-y-2">
                    {quality.blockers.map((item) => (
                      <li key={`${item.kind}-${item.id}`} className="whitespace-pre-wrap break-words">
                        <span className="font-medium">
                          {kindLabels[item.kind]} #{item.id}：
                        </span>
                        {item.summary}
                      </li>
                    ))}
                  </ul>
                  {quality.blocker_total > quality.blockers.length && (
                    <p className="mt-2 text-muted-foreground text-xs">
                      显示前 {quality.blockers.length} 项，总数包含未展开的记录。
                    </p>
                  )}
                </>
              )}
            </details>
            <p className="text-muted-foreground text-xs">
              快照时间：{new Date(quality.generated_at).toLocaleString("zh-CN")}
            </p>
          </>
        )}
      </CardContent>
    </Card>
  );
}

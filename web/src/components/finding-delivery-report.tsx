"use client";

import { CopyButton } from "@/components/copy-button";
import { EvidenceView } from "@/components/evidence-view";
import { FindingReportSource } from "@/components/finding-report-source";
import { Markdown } from "@/components/markdown";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import {
  findingDeliveryGaps,
  findingDeliveryMarkdown,
  findingDeliveryTitle,
  findingObservationLine,
  findingReportVersionLabel,
  findingReviewLabel,
  findingVersionLabel,
} from "@/lib/finding-delivery";
import type { Finding } from "@/lib/types";

export function FindingDeliveryReport({ finding }: { finding: Finding }) {
  const gaps = findingDeliveryGaps(finding);
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-4">
      <Card>
        <CardHeader className="gap-3">
          <div className="flex flex-wrap items-start justify-between gap-3">
            <div className="min-w-0 space-y-2">
              <CardTitle className="break-words text-lg">{findingDeliveryTitle(finding)}</CardTitle>
              <div className="flex flex-wrap gap-2">
                <Badge variant="outline">原报告 #{finding.id}</Badge>
                {finding.task_id && <Badge variant="outline">原任务 #{finding.task_id}</Badge>}
                <Badge variant="secondary">{findingReviewLabel(finding)}</Badge>
              </div>
            </div>
            <CopyButton text={findingDeliveryMarkdown(finding)} label="复制交付报告" successMessage="已复制交付报告" />
          </div>
          <p className="text-muted-foreground text-xs">
            复制时会遮盖常见报文、命令报头参数和 JSON 中的 Authorization、Proxy-Authorization、Cookie 和 Set-Cookie 值。
            外发前请核对其他敏感信息。
          </p>
        </CardHeader>
        <CardContent className="space-y-4">
          <dl className="grid gap-3 rounded-md bg-muted/40 p-3 text-sm sm:grid-cols-3">
            <div>
              <dt className="text-muted-foreground text-xs">当前证据版本</dt>
              <dd className="mt-1">{findingVersionLabel(finding.evidence_version)}</dd>
            </div>
            <div>
              <dt className="text-muted-foreground text-xs">报告依据版本</dt>
              <dd className="mt-1">{findingReportVersionLabel(finding)}</dd>
            </div>
            <div>
              <dt className="text-muted-foreground text-xs">关联流量</dt>
              <dd className="mt-1">{finding.traffic_count == null ? "未登记" : finding.traffic_count + " 条"}</dd>
            </div>
          </dl>
          <div className="space-y-2">
            <h2 className="font-medium text-sm">影响范围</h2>
            {finding.assets?.length ? (
              <ul className="space-y-1 text-sm">
                {finding.assets.map((asset) => (
                  <li className="break-all" key={asset.id}>
                    {asset.label} <span className="text-muted-foreground text-xs">资产 #{asset.id}</span>
                  </li>
                ))}
              </ul>
            ) : (
              <p className="text-muted-foreground text-sm">尚未关联影响资产。</p>
            )}
          </div>
          <div className="space-y-2">
            <h2 className="font-medium text-sm">摘要</h2>
            <p className="whitespace-pre-wrap break-words text-sm leading-relaxed">{finding.summary || "尚无摘要。"}</p>
          </div>
          {gaps.length > 0 && (
            <Alert>
              <AlertDescription>
                <p className="font-medium">交付缺口与待核实项</p>
                <ul className="mt-2 list-disc space-y-1 pl-5">
                  {gaps.map((gap) => (
                    <li className="whitespace-pre-wrap break-words" key={gap}>
                      {gap}
                    </li>
                  ))}
                </ul>
              </AlertDescription>
            </Alert>
          )}
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle className="text-sm">{finding.remediation_draft ? "整改报告草稿" : "已有详细报告"}</CardTitle>
        </CardHeader>
        <CardContent className="space-y-4">
          {!finding.remediation_draft && <FindingReportSource source={finding.report_source} />}
          {finding.remediation_draft ? (
            <Markdown text={finding.remediation_draft} suppressImages />
          ) : finding.report?.trim() ? (
            <Markdown text={finding.report} suppressImages />
          ) : (
            <p className="text-muted-foreground text-sm">尚无详细报告，测试前提、过程和整改建议待补充。</p>
          )}
        </CardContent>
      </Card>
      <Card>
        <CardHeader>
          <CardTitle className="text-sm">证据与观察</CardTitle>
        </CardHeader>
        <CardContent className="space-y-3">
          {finding.evidence.trim() ? (
            <EvidenceView text={finding.evidence} />
          ) : (
            <p className="text-muted-foreground text-sm">尚无登记证据正文。</p>
          )}
          {!!finding.observations?.length && (
            <ul className="space-y-1 text-sm">
              {finding.observations.map((item) => <li key={item.id}>{findingObservationLine(item)}</li>)}
            </ul>
          )}
        </CardContent>
      </Card>
      {finding.report_review && (
        <Card>
          <CardHeader>
            <CardTitle className="text-sm">已有证据复核 · {findingReviewLabel(finding)}</CardTitle>
          </CardHeader>
          <CardContent className="space-y-2 text-sm">
            <p className="whitespace-pre-wrap break-words">{finding.report_review.reason}</p>
            {!!finding.report_review.references?.length && (
              <p className="break-words text-muted-foreground">
                已存响应编号 {finding.report_review.references.join("、")}
              </p>
            )}
          </CardContent>
        </Card>
      )}
    </div>
  );
}

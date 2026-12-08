import type { TaskQuality } from "@/lib/task-quality";

export function VerificationCoverageSummary({
  coverage,
}: {
  coverage: NonNullable<TaskQuality["verification_coverage"]>;
}) {
  return (
    <div className="rounded border p-3">
      <p className="font-medium">验证覆盖对账</p>
      {coverage.plan_declared ? (
        <>
          <p className="mt-1">
            计划修订 {coverage.plan_revision}，共 {coverage.planned} 格；已有记录 {coverage.with_records}，
            有效阴性或已证实 {coverage.verified}，剩余缺口 {coverage.gaps}
          </p>
          <p className="text-muted-foreground">
            未测 {coverage.states.not_tested ?? 0}，受阻 {coverage.states.blocked ?? 0}，
            缺前提 {coverage.states.missing_prerequisite ?? 0}，不确定 {coverage.states.inconclusive ?? 0}；
            计划外已登记 {coverage.unplanned_recorded}
          </p>
          <p className="text-muted-foreground">仅统计已声明计划，未规划范围仍未知。</p>
        </>
      ) : (
        <p className="mt-1 text-muted-foreground">
          尚未声明有效覆盖计划，已登记验证格 {coverage.recorded}；未规划范围仍未知。
        </p>
      )}
    </div>
  );
}

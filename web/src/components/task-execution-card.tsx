"use client";

import * as React from "react";

import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { api } from "@/lib/api";
import { parseTaskMaxRounds } from "@/lib/task-rounds";
import type { Task } from "@/lib/types";

export function TaskExecutionCard({ task, onChange }: { task: Task | null; onChange: (task: Task) => void }) {
  const [mode, setMode] = React.useState<"objective" | "continuous">("objective");
  const [minutes, setMinutes] = React.useState("0");
  const [rounds, setRounds] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const fieldID = React.useId();
  const taskID = task?.id;
  React.useEffect(() => {
    if (!taskID) return;
    setMode(task?.completion_mode ?? "objective");
    setMinutes(String((task?.timeout_seconds ?? 0) / 60));
    setRounds(task?.max_rounds == null ? "" : String(task.max_rounds));
  }, [taskID, task?.completion_mode, task?.timeout_seconds, task?.max_rounds]);
  if (!task) return null;
  const editable = ["paused", "done", "failed", "timeout"].includes(task.status);
  const canContinue = editable && task.status !== "timeout" && task.completion_mode === "continuous";
  const roundValue = rounds.trim() === "" ? null : Number(rounds);
  const changed =
    mode !== (task.completion_mode ?? "objective") ||
    Number(minutes || 0) * 60 !== (task.timeout_seconds ?? 0) ||
    roundValue !== (task.max_rounds ?? null);
  async function save() {
    if (!task) return;
    const seconds = Number(minutes || 0) * 60;
    if (!Number.isSafeInteger(seconds) || seconds < 0 || seconds > 2147483647) {
      toast.error("请填写有效的非负时限，0或留空表示不限时");
      return;
    }
    let maxRounds: number | null;
    try {
      maxRounds = parseTaskMaxRounds(rounds);
    } catch (error) {
      toast.error((error as Error).message);
      return;
    }
    setBusy(true);
    try {
      const patch: {
        completion_mode?: "objective" | "continuous";
        timeout_seconds?: number;
        max_rounds?: number | null;
      } = {};
      if (mode !== (task.completion_mode ?? "objective")) patch.completion_mode = mode;
      if (seconds !== (task.timeout_seconds ?? 0)) patch.timeout_seconds = seconds;
      if (maxRounds !== (task.max_rounds ?? null)) patch.max_rounds = maxRounds;
      onChange(await api.updateTaskExecution(task.id, patch));
      toast.success("设置已保存，任务尚未启动");
    } catch (error) {
      toast.error((error as Error).message);
    } finally {
      setBusy(false);
    }
  }
  async function continueExploration() {
    if (!task) return;
    setBusy(true);
    try {
      const result = await api.continueTask(task.id);
      onChange(await api.task(task.id));
      toast.success(result.queued ? "已保留成果并加入继续队列" : "已保留成果并继续挖掘");
    } catch (error) {
      toast.error((error as Error).message);
    } finally {
      setBusy(false);
    }
  }
  return (
    <Card>
      <CardHeader>
        <CardTitle>完成策略与运行预算</CardTitle>
        <CardDescription>
          持续挖掘中的单项目标完成不会结束整个任务；无进展、预算和连续故障保护仍有效。已有成果会保留。
        </CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <label htmlFor={`${fieldID}-mode`} className="grid gap-2 text-sm">
          完成策略
          <NativeSelect
            id={`${fieldID}-mode`}
            value={mode}
            disabled={!editable || busy}
            onChange={(e) => setMode(e.target.value as "objective" | "continuous")}
          >
            <NativeSelectOption value="continuous">持续挖掘</NativeSelectOption>
            <NativeSelectOption value="objective">目标达成后结束</NativeSelectOption>
          </NativeSelect>
        </label>
        <label htmlFor={`${fieldID}-minutes`} className="grid gap-2 text-sm">
          任务时限（分钟，0或留空表示不限时）
          <Input
            id={`${fieldID}-minutes`}
            className="max-w-48"
            type="number"
            min={0}
            step="any"
            value={minutes}
            disabled={!editable || busy}
            onChange={(e) => setMinutes(e.target.value)}
          />
        </label>
        <label htmlFor={`${fieldID}-rounds`} className="grid gap-2 text-sm">
          每次运行的规划轮数上限
          <Input
            id={`${fieldID}-rounds`}
            className="max-w-48"
            type="number"
            min={0}
            max={500}
            step={1}
            placeholder="留空继承全局"
            value={rounds}
            disabled={!editable || busy}
            onChange={(e) => setRounds(e.target.value)}
          />
          <span className="text-muted-foreground text-xs">
            留空继承全局，0不限轮数，1至500指定上限；无进展与故障保护仍有效。
          </span>
        </label>
        <p className="text-muted-foreground text-xs">
          请先暂停并等待执行停止后修改。修改时限后，下次继续会重新计时。保存设置不会自动发起测试；继续不会批量重跑旧意图。
        </p>
        <div className="flex flex-wrap gap-2">
          <Button variant="outline" disabled={!editable || busy || !changed} onClick={() => void save()}>
            保存设置
          </Button>
          {canContinue && (
            <Button disabled={busy || changed} onClick={() => void continueExploration()}>
              保留成果并继续挖掘
            </Button>
          )}
        </div>
      </CardContent>
    </Card>
  );
}

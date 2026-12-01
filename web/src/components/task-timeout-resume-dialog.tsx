"use client";

import * as React from "react";

import { PlayIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { api } from "@/lib/api";
import { parseTaskMaxRounds } from "@/lib/task-rounds";
import type { Task } from "@/lib/types";

export function TaskTimeoutResumeDialog({
  task,
  onResumed,
  compact = false,
}: {
  task: Task;
  onResumed: () => void;
  compact?: boolean;
}) {
  const [open, setOpen] = React.useState(false);
  const [minutes, setMinutes] = React.useState("0");
  const [rounds, setRounds] = React.useState("");
  const [busy, setBusy] = React.useState(false);
  const fieldID = React.useId();
  if (task.status !== "timeout" || task.paused) return null;

  function changeOpen(next: boolean) {
    if (busy) return;
    if (next) {
      setMinutes(String((task.timeout_seconds ?? 0) / 60));
      setRounds(task.max_rounds == null ? "" : String(task.max_rounds));
    }
    setOpen(next);
  }

  async function resume(event: React.FormEvent) {
    event.preventDefault();
    let maxRounds: number | null;
    const seconds = Number(minutes || 0) * 60;
    if (!Number.isSafeInteger(seconds) || seconds < 0 || seconds > 2147483647) {
      toast.error("请填写有效的非负时限，0或留空表示不限时");
      return;
    }
    try {
      maxRounds = parseTaskMaxRounds(rounds);
    } catch (error) {
      toast.error((error as Error).message);
      return;
    }
    setBusy(true);
    try {
      const result = await api.resumeTimeoutTask(task.id, { timeout_seconds: seconds, max_rounds: maxRounds });
      setOpen(false);
      toast.success(result.queued ? "已保留成果并加入继续队列" : "已保留成果并继续任务");
      onResumed();
    } catch (error) {
      toast.error((error as Error).message);
      onResumed();
    } finally {
      setBusy(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={changeOpen}>
      <DialogTrigger asChild>
        <Button
          size={compact ? "icon" : "sm"}
          variant={compact ? "ghost" : "outline"}
          aria-label="继续超时任务"
          title="保留成果并继续超时任务"
        >
          <PlayIcon />
          {!compact && "继续超时任务"}
        </Button>
      </DialogTrigger>
      <DialogContent className="sm:max-w-md">
        <form onSubmit={(event) => void resume(event)} className="grid gap-5">
          <DialogHeader>
            <DialogTitle>保留成果并继续任务 #{task.id}</DialogTitle>
            <DialogDescription>
              保留已有图谱、证据、漏洞与附件，并继续未完成方向。受理成功后开始新的运行预算；排队时间不计入时限。
            </DialogDescription>
          </DialogHeader>
          <div className="grid gap-2">
            <Label htmlFor={`${fieldID}-minutes`}>本次任务时限（分钟）</Label>
            <Input
              id={`${fieldID}-minutes`}
              type="number"
              min={0}
              step="any"
              value={minutes}
              disabled={busy}
              onChange={(event) => setMinutes(event.target.value)}
            />
            <p className="text-muted-foreground text-xs">0或留空表示不限时。</p>
          </div>
          <div className="grid gap-2">
            <Label htmlFor={`${fieldID}-rounds`}>本次规划轮数上限</Label>
            <Input
              id={`${fieldID}-rounds`}
              type="number"
              min={0}
              max={500}
              step={1}
              placeholder="留空继承全局"
              value={rounds}
              disabled={busy}
              onChange={(event) => setRounds(event.target.value)}
            />
            <p className="text-muted-foreground text-xs">
              留空继承全局，0不限轮数，1至500指定本次上限。历史记录保留，无进展与故障保护仍有效。
            </p>
          </div>
          <DialogFooter>
            <Button type="button" variant="outline" disabled={busy} onClick={() => setOpen(false)}>
              取消
            </Button>
            <Button type="submit" disabled={busy}>
              {busy ? "正在受理…" : "保留成果并继续"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

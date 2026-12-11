"use client";

import * as React from "react";

import { toast } from "sonner";

import { HttpCodeBlock } from "@/components/http-code-block";
import { Alert, AlertDescription } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Skeleton } from "@/components/ui/skeleton";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { api } from "@/lib/api";
import type { EvidenceBodyPreview, EvidenceBodySearch, FindingTrafficDetail, TrafficDetail } from "@/lib/types";

function EvidenceBodyPane({ findingId, bindingId, side, contextTask, head, initial }: {
  findingId: string; bindingId: string; side: "request" | "response"; contextTask?: string; head: string; initial: EvidenceBodyPreview;
}) {
  const [body, setBody] = React.useState(initial);
  const [query, setQuery] = React.useState("");
  const [result, setResult] = React.useState<EvidenceBodySearch | null>(null);
  const [position, setPosition] = React.useState(0);
  const [busy, setBusy] = React.useState(false);
  const sequence = React.useRef(0);
  async function search() {
    const seq = ++sequence.current;
    setBusy(true); setResult(null);
    try {
      const found = await api.searchFindingTrafficBody(findingId, bindingId, side, query, contextTask);
      if (seq !== sequence.current) return;
      setResult(found); setPosition(0);
      if (found.offsets.length) {
        const page = await api.findingTrafficBody(findingId, bindingId, side, found.offsets[0], contextTask);
        if (seq === sequence.current) setBody(page);
      }
    } catch (e) { if (seq === sequence.current) toast.error((e as Error).message); }
    finally { if (seq === sequence.current) setBusy(false); }
  }
  async function navigate(next: number) {
    if (!result?.offsets.length) return;
    setBusy(true);
    try {
      const page = await api.findingTrafficBody(findingId, bindingId, side, result.offsets[next], contextTask);
      setBody(page); setPosition(next);
    } catch (e) { toast.error((e as Error).message); }
    finally { setBusy(false); }
  }
  async function more() {
    setBusy(true);
    try {
      const next = await api.findingTrafficBody(findingId, bindingId, side, body.next_offset, contextTask);
      setBody((current) => ({ ...next, offset: current.offset, content: current.content + next.content }));
    } catch (e) { toast.error((e as Error).message); }
    finally { setBusy(false); }
  }
  return <div className="space-y-2">
    <form className="flex flex-wrap items-center gap-2" onSubmit={(e) => { e.preventDefault(); void search(); }}>
      <Input className="max-w-sm" aria-label="全文查找已存正文" placeholder="全文查找已存正文（英文忽略大小写）" maxLength={512} value={query} disabled={busy} onChange={(e) => { sequence.current++; setQuery(e.target.value); setResult(null); }} />
      <Button size="sm" variant="outline" disabled={busy || !query}>查找全文</Button>
      {result && <span className="text-muted-foreground text-xs" role="status">正文共 {result.total_matches} 处 · 已检查 {result.searched_bytes.toLocaleString()} 字节{result.offsets.length ? ` · 定位 ${position + 1}/${result.offsets.length}` : ""}{result.total_matches > 100 ? "（仅列前100处）" : ""}</span>}
      {!!result?.offsets.length && <><Button type="button" size="sm" variant="outline" disabled={busy || position === 0} onClick={() => void navigate(position - 1)}>上一处</Button><Button type="button" size="sm" variant="outline" disabled={busy || position === result.offsets.length - 1} onClick={() => void navigate(position + 1)}>下一处</Button></>}
    </form>
    <div className="flex flex-wrap items-center justify-between gap-2">
      <span className="text-muted-foreground text-xs">正文 {body.total.toLocaleString()} 字节 · 当前显示 {body.offset.toLocaleString()}–{body.next_offset.toLocaleString()} 字节{body.truncated || body.offset > 0 ? "（片段）" : ""}</span>
      <Button type="button" variant="outline" size="sm" onClick={() => void api.downloadFindingTrafficBody(findingId, bindingId, side, contextTask).catch((e: Error) => toast.error(e.message))}>下载完整{side === "request" ? "请求" : "响应"}正文</Button>
    </div>
    <HttpCodeBlock raw={`${head.trimEnd()}\n\n${body.content}`} searchQuery={query} />
    {body.truncated && !body.binary && <Button type="button" variant="outline" size="sm" disabled={busy} onClick={() => void more()}>加载更多正文</Button>}
    {body.offset > 0 && <Button type="button" className="ml-2" variant="outline" size="sm" disabled={busy} onClick={() => { setBody(initial); setResult(null); }}>返回正文开头</Button>}
  </div>;
}

export function TrafficEvidenceViewer({
  findingId,
  bindingId,
  contextTask,
  onClose,
}: {
  findingId: string;
  bindingId: string | null;
  contextTask?: string;
  onClose: () => void;
}) {
  const [detail, setDetail] = React.useState<FindingTrafficDetail | null>(null);
  const [error, setError] = React.useState("");
  React.useEffect(() => {
    if (!bindingId) return;
    let active = true;
    setDetail(null);
    setError("");
    api
      .findingTrafficDetail(findingId, bindingId, contextTask)
      .then((d) => {
        if (active) setDetail(d);
      })
      .catch((e: Error) => {
        if (active) setError(e.message);
      });
    return () => {
      active = false;
    };
  }, [findingId, bindingId, contextTask]);

  return (
    <Dialog
      open={bindingId !== null}
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-4xl">
        <DialogHeader>
          <DialogTitle>流量证据 #{bindingId}</DialogTitle>
          <DialogDescription className="break-all">
            {detail?.binding.snapshot.url ?? "查看绑定时保存的请求与响应"}
          </DialogDescription>
        </DialogHeader>
        {error ? (
          <Alert variant="destructive">
            <AlertDescription>{error}</AlertDescription>
          </Alert>
        ) : detail ? (
          <Tabs defaultValue="request">
            <TabsList>
              <TabsTrigger value="request">请求 Request</TabsTrigger>
              <TabsTrigger value="response">响应 Response</TabsTrigger>
            </TabsList>
            {(["request", "response"] as const).map((side) => (
              <TabsContent key={side} value={side}>
                <EvidenceBodyPane key={`${detail.binding.id}/${side}`} findingId={findingId} bindingId={detail.binding.id} side={side} contextTask={contextTask} head={(side === "request" ? detail.binding.snapshot.req_head : detail.binding.snapshot.resp_head) ?? ""} initial={detail[side]} />
              </TabsContent>
            ))}
          </Tabs>
        ) : (
          <Skeleton className="h-56 w-full" />
        )}
      </DialogContent>
    </Dialog>
  );
}

export function CapturedTrafficViewer({ id, onClose }: { id: string | null; onClose: () => void }) {
  const [detail, setDetail] = React.useState<TrafficDetail | null>(null);
  const [error, setError] = React.useState("");
  React.useEffect(() => {
    if (!id) return;
    let active = true;
    setDetail(null);
    setError("");
    api
      .trafficExchange(id)
      .then((d) => {
        if (active) setDetail(d);
      })
      .catch((e: Error) => {
        if (active) setError(e.message);
      });
    return () => {
      active = false;
    };
  }, [id]);
  return (
    <Dialog
      open={id !== null}
      onOpenChange={(open) => {
        if (!open) onClose();
      }}
    >
      <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-4xl">
        <DialogHeader>
          <DialogTitle>预览流量</DialogTitle>
          <DialogDescription>流量 ID：{id}。绑定时会保存完整正文。</DialogDescription>
        </DialogHeader>
        {error ? (
          <Alert variant="destructive">
            <AlertDescription>{error}</AlertDescription>
          </Alert>
        ) : detail ? (
          <Tabs defaultValue="request">
            <TabsList>
              <TabsTrigger value="request">请求 Request</TabsTrigger>
              <TabsTrigger value="response">响应 Response</TabsTrigger>
            </TabsList>
            <TabsContent value="request">
              <HttpCodeBlock raw={detail.req} />
            </TabsContent>
            <TabsContent value="response">
              <HttpCodeBlock raw={detail.resp} />
            </TabsContent>
          </Tabs>
        ) : (
          <Skeleton className="h-56 w-full" />
        )}
      </DialogContent>
    </Dialog>
  );
}

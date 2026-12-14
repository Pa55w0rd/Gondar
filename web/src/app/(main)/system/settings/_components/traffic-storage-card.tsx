"use client";

import * as React from "react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Switch } from "@/components/ui/switch";
import { api } from "@/lib/api";
import type { TrafficStoragePolicy } from "@/lib/types";

export function TrafficStorageCard() {
  const [policy, setPolicy] = React.useState<TrafficStoragePolicy | null>(null);
  const [days, setDays] = React.useState("");
  const [limit, setLimit] = React.useState("");
  const [warning, setWarning] = React.useState("");
  const [error, setError] = React.useState("");
  const [saving, setSaving] = React.useState(false);
  const apply = (p: TrafficStoragePolicy) => {
    setPolicy(p); setDays(String(p.retention_days)); setLimit(String(p.max_bytes / 1_000_000_000)); setWarning(String(p.warn_percent));
  };
  React.useEffect(() => {
    let alive = true;
    api.settings().then((s) => {
      if (!alive) return;
      if (s.traffic_storage) apply(s.traffic_storage);
      else setError("当前运行版本尚未提供流量存储治理。");
    }).catch(() => { if (alive) setError("无法读取已保存策略，请刷新后重试。"); });
    return () => { alive = false; };
  }, []);
  const save = async () => {
    if (!policy) return;
    const retention = Number(days), maxBytes = Math.round(Number(limit) * 1_000_000_000), warnPercent = Number(warning);
    if (!Number.isInteger(retention) || retention < 1 || retention > 3650 || !Number.isSafeInteger(maxBytes) || maxBytes < 1048576 || maxBytes > 2 ** 50 || !Number.isInteger(warnPercent) || warnPercent < 1 || warnPercent > 99) {
      toast.error("请填写1至3650天、至少1MiB的容量，以及1至99的告警百分比。"); return;
    }
    setSaving(true);
    try {
      const result = await api.setSettings({ traffic_storage: { retention_days: retention, max_bytes: maxBytes, warn_percent: warnPercent, compress: policy.compress } });
      if (result.traffic_storage) apply(result.traffic_storage);
      toast.success("已保存存储策略，后台将重新核对容量与保护关系。");
    } catch (e) { toast.error(`保存失败：${(e as Error).message}`); }
    finally { setSaving(false); }
  };
  return <Card>
    <CardHeader>
      <CardTitle>流量存储治理</CardTitle>
      <CardDescription>普通未引用流量默认保留3天，流量、索引与证据原件合计默认上限20GB。已绑定证据、未完成及暂停任务和待核验材料受保护；无法安全清理时暂停新增录制并告警。</CardDescription>
    </CardHeader>
    <CardContent className="space-y-4">
      {error && <p role="status" className="text-amber-600 text-sm">{error}</p>}
      <div className="grid gap-4 sm:grid-cols-3">
        <div className="space-y-2"><Label htmlFor="traffic-retention">普通流量保留天数</Label><Input id="traffic-retention" type="number" min={1} max={3650} value={days} onChange={(e) => setDays(e.target.value)} disabled={!policy || saving} /></div>
        <div className="space-y-2"><Label htmlFor="traffic-limit">存储上限（GB）</Label><Input id="traffic-limit" type="number" min={0.002} step="any" value={limit} onChange={(e) => setLimit(e.target.value)} disabled={!policy || saving} /></div>
        <div className="space-y-2"><Label htmlFor="traffic-warning">容量告警阈值（%）</Label><Input id="traffic-warning" type="number" min={1} max={99} value={warning} onChange={(e) => setWarning(e.target.value)} disabled={!policy || saving} /></div>
      </div>
      <div className="flex items-center gap-3"><Switch id="traffic-compression" checked={policy?.compress ?? true} disabled={!policy || saving} onCheckedChange={(compress) => setPolicy((p) => p ? { ...p, compress } : p)} /><Label htmlFor="traffic-compression">无损压缩原件，读取时还原并校验原始摘要</Label></div>
      <p className="text-muted-foreground text-sm">1GB为10亿字节。空间不足不会自动删除受保护证据；录制缺口可在流量页查看，空间回落后自动重新检查。此策略不修改捕获开关、任务状态或模型配置。</p>
      <Button onClick={save} disabled={!policy || saving}>{saving ? "保存中…" : "保存存储策略"}</Button>
    </CardContent>
  </Card>;
}

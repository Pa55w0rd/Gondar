"use client";

// LLM 重试配置的共用件：五层重试各自的「次数 + 间隔」。
//
// 五层从内到外：建连(SDK) → 空响应(SDK) → 同 provider 安全窗口 → 轮询熔断 → 意图重跑。
// 前三层跟着端点走，所以每个模型配置都能覆盖全局默认；后两层是进程级的，只有全局一份。
//
// 所有输入都遵循同一套「留空 = 不配置」语义，与后端 db.RetryRule 一致：
//   次数   空/0 = 用内置默认 | -1 = 关闭这层重试 | >0 = 用这个次数
//   间隔   空/0 = 用这层原本的指数退避 | >0 = 改用这个固定毫秒间隔

import * as React from "react";

import { Loader2Icon, SaveIcon } from "lucide-react";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { api } from "@/lib/api";
import type { LLMHTTPErrorRule, LLMRetryOverride, LLMRetryPolicy, LLMRetryRule } from "@/lib/types";

export const ZERO_RULE: LLMRetryRule = { attempts: 0, interval_ms: 0 };
export const ZERO_OVERRIDE: LLMRetryOverride = {
  connect: ZERO_RULE,
  empty: ZERO_RULE,
  stream: ZERO_RULE,
  error_rules: null,
};
const ZERO_POLICY: LLMRetryPolicy = {
  ...ZERO_OVERRIDE,
  breaker: ZERO_RULE,
  intent: ZERO_RULE,
  error_rules: [],
};

type LayerMeta = {
  title: string;
  /** 这层重试发生在哪、由谁执行 */
  where: string;
  /** 什么样的错误会走到这层——具体到状态码，别让人猜 */
  trigger: string;
  /** 长得像但【不】走这层的错误，省得填了没反应还以为是 bug */
  skips?: string;
  desc: string;
  attemptsLabel: string;
  /** 次数留空时的默认值，用于占位符 */
  defAttempts: number;
  /** 间隔留空时的默认策略，用于占位符 */
  defInterval: string;
  /** 次数填 -1 的含义 */
  offHint: string;
};

export const RETRY_LAYERS = {
  connect: {
    title: "建连重试",
    where: "SDK · 拿到 200 之前",
    trigger:
      "连不上或还没拿到 200：连接重置 / 读写超时 / DNS 失败等网络层错误，以及 HTTP 408、429、500、502、503、504。",
    skips: "可用下方 HTTP 状态规则调整；400 / 401 / 403 / 413 始终不能原样重试当前配置。",
    desc: "原样重发同一个请求。流一旦开始（已经拿到 200），中途断开就不归这层管了。",
    attemptsLabel: "重试次数",
    defAttempts: 3,
    defInterval: "0.5s→1s→2s 指数（封顶 8s，带抖动）",
    offHint: "-1 = 一次都不重试，失败立刻上抛",
  },
  empty: {
    title: "空响应重试",
    where: "SDK · 仅 openai 格式",
    trigger:
      "HTTP 200、finish_reason 是正常 stop，但整条响应一个内容块都没有——网关空帧、思考字段丢帧、采样打嗝都会长这样。",
    skips: "因 max_tokens 截断而没有内容的不算（那要靠调高输出上限解决，重发只会再撞一次）。",
    desc: "重发整个 prompt，所以在长上下文上比较贵，次数不宜给大。",
    attemptsLabel: "重试次数",
    defAttempts: 2,
    defInterval: "0.5s→1s→2s 指数（封顶 8s）",
    offHint: "-1 = 空响应直接原样交出",
  },
  stream: {
    title: "同 provider 安全窗口重试",
    where: "本项目 · 未交付输出前",
    trigger:
      "流已经建立（拿到 200）之后才出问题：连接中途断开、供应商 overloaded、流内的 429 / 5xx 错误事件——且一个 token 都还没交给调用方。",
    skips:
      "额度耗尽（402 / insufficient_quota，交给轮询换配置）、上下文过长（413 / context length，交给压缩）、400 / 401 / 403 / 404 / 422 确定性拒绝，都不重试。",
    desc: "在同一个配置上重放同一个请求；HTTP 建连错误已由 SDK 处理，不在这里再重试一轮。",
    attemptsLabel: "重试次数",
    defAttempts: 2,
    defInterval: "0.5s→1s 指数（封顶 4s）",
    offHint: "-1 = 断流直接交给外层的意图重跑",
  },
  breaker: {
    title: "轮询熔断",
    where: "本项目 · 进程级，全局一份",
    trigger:
      "瞬时失败（429、5xx、网络错误）连续累计到阈值时熔断；余额不足（402）、密钥失效（401 / 403）、模型不存在（404）这类确定性失败不看阈值，第一次就熔断。",
    skips: "成功一次即清零，所以偶尔抽风的配置不会被慢慢攒到熔断。",
    desc: "熔断后进入冷却，冷却期内轮询直接跳过这个配置。状态落库，重启不丢。",
    attemptsLabel: "连续失败几次熔断",
    defAttempts: 3,
    defInterval: "1min→5min→30min 梯度",
    offHint: "-1 = 瞬时失败永不熔断（确定性失败仍然熔断）",
  },
  intent: {
    title: "意图重跑",
    where: "本项目 · 进程级，全局一份",
    trigger:
      "前面几层都没兜住：worker 以 model_error 收场——内层重试全部用尽，或者流已经开始交付输出后才断掉（那时重放不安全，只能整条重来）。",
    skips: "额度耗尽已经由轮询换配置处理，不在这里重跑；任务被暂停 / 终止 / 进入收尾时立即让位，不占用退避时间。",
    desc: "整条意图从头再跑一遍。它是最外层，一次重跑意味着里面几层的次数会再乘一遍。",
    attemptsLabel: "重跑次数",
    defAttempts: 2,
    defInterval: "固定 3s",
    offHint: "-1 = 不重跑，该意图直接判为 blocked",
  },
} satisfies Record<string, LayerMeta>;

type LayerKey = keyof typeof RETRY_LAYERS;

/** 毫秒的人话，只用于在输入框旁边回显，免得数零。 */
function humanMs(ms: number) {
  if (!Number.isFinite(ms) || ms <= 0) return "";
  if (ms < 1000) return `${ms}ms`;
  if (ms < 60_000) return `${Number((ms / 1000).toFixed(2))}s`;
  return `${Number((ms / 60_000).toFixed(2))}min`;
}

/** 受控数字输入：空串 ↔ 0，中间态（"-"、"1e"）原样留在本地，不打扰父级。 */
function NumField({
  id,
  value,
  onChange,
  placeholder,
  min,
}: {
  id: string;
  value: number;
  onChange: (n: number) => void;
  placeholder: string;
  min: number;
}) {
  const [text, setText] = React.useState(value === 0 ? "" : String(value));
  // 父级换了一整套值（读取到策略、切换配置）时跟上；自己敲字时不会走到这里，
  // 因为那时 value 已经等于本地文本 parse 后的结果。
  React.useEffect(() => {
    const incoming = value === 0 ? "" : String(value);
    setText((cur) => (Number(cur || 0) === value ? cur : incoming));
  }, [value]);
  return (
    <Input
      id={id}
      type="number"
      min={min}
      className="w-28 shrink-0"
      value={text}
      placeholder={placeholder}
      onChange={(e) => {
        setText(e.target.value);
        const n = Number(e.target.value);
        onChange(e.target.value.trim() === "" || !Number.isFinite(n) ? 0 : Math.trunc(n));
      }}
    />
  );
}

/** 一层重试的两个旋钮。idPrefix 用来在同一页出现多次时保住 label 的 htmlFor。 */
export function RetryRuleFields({
  layer,
  idPrefix,
  value,
  onChange,
  compact,
}: {
  layer: LayerKey;
  idPrefix: string;
  value: LLMRetryRule;
  onChange: (r: LLMRetryRule) => void;
  /** true = 配置抽屉里的紧凑版：省掉展开说明，只留「什么错误会走到这层」这一句 */
  compact?: boolean;
}) {
  const meta = RETRY_LAYERS[layer];
  const human = humanMs(value.interval_ms);
  return (
    <div className={compact ? "grid gap-2" : "grid gap-3 rounded-lg border p-3"}>
      <div className="grid gap-0.5">
        <div className="flex flex-wrap items-baseline gap-2">
          <Label className="text-sm">{meta.title}</Label>
          <span className="text-muted-foreground text-xs">{meta.where}</span>
        </div>
        {/* 哪些错误会走到这层，具体到状态码——填了旋钮却看不到效果，多半是错误压根不落在这层。 */}
        <p className="text-muted-foreground text-xs">
          <span className="font-medium text-foreground">触发</span>：{meta.trigger}
        </p>
        {!compact && meta.skips && (
          <p className="text-muted-foreground text-xs">
            <span className="font-medium text-foreground">不走这层</span>：{meta.skips}
          </p>
        )}
        {!compact && <p className="text-muted-foreground text-xs">{meta.desc}</p>}
      </div>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <div className="flex items-center gap-2">
          <Label htmlFor={`${idPrefix}-${layer}-n`} className="text-muted-foreground text-xs">
            {meta.attemptsLabel}
          </Label>
          <NumField
            id={`${idPrefix}-${layer}-n`}
            min={-1}
            value={value.attempts}
            placeholder={`默认 ${meta.defAttempts}`}
            onChange={(n) => onChange({ ...value, attempts: n })}
          />
        </div>
        <div className="flex items-center gap-2">
          <Label htmlFor={`${idPrefix}-${layer}-ms`} className="text-muted-foreground text-xs">
            间隔 ms
          </Label>
          <NumField
            id={`${idPrefix}-${layer}-ms`}
            min={0}
            value={value.interval_ms}
            placeholder="默认退避"
            onChange={(n) => onChange({ ...value, interval_ms: n })}
          />
          <span className="text-muted-foreground text-xs">{human ? `固定 ${human}` : meta.defInterval}</span>
        </div>
      </div>
      {!compact && <p className="text-muted-foreground text-xs">留空 = 用默认；{meta.offHint}。</p>}
    </div>
  );
}

/** 模型配置抽屉里的三层覆盖（跟着端点走的那三层）。 */
export function ProfileRetryFields({
  value,
  onChange,
}: {
  value: LLMRetryOverride;
  onChange: (o: LLMRetryOverride) => void;
}) {
  return (
    <div className="grid gap-3 rounded-lg border p-3">
      <div className="grid gap-0.5">
        <Label className="text-sm">重试覆盖</Label>
        <p className="text-muted-foreground text-xs">
          只对这个配置生效，覆盖「重试与退避」里的全局默认。每格留空 = 跟随全局；次数填 -1 = 关掉这层重试；
          间隔填了就用固定间隔取代指数退避。熔断与意图重跑是进程级的，只能在全局那页调。
        </p>
      </div>
      {(["connect", "empty", "stream"] as const).map((k) => (
        <div key={k} className="border-t pt-3 first:border-t-0 first:pt-0">
          <RetryRuleFields
            compact
            layer={k}
            idPrefix="pf"
            value={value[k]}
            onChange={(r) => onChange({ ...value, [k]: r })}
          />
        </div>
      ))}
      <HTTPErrorRuleFields inheritable value={value.error_rules} onChange={(error_rules) => onChange({ ...value, error_rules })} />
    </div>
  );
}

export function httpRulesError(rules: LLMHTTPErrorRule[] | null | undefined): string | undefined {
  if (!rules) return;
  if (rules.length > 200) return "HTTP 状态规则不能超过 200 条";
  const seen = new Set<number>();
  for (const rule of rules) {
    if (!Number.isInteger(rule.status) || rule.status < 400 || rule.status > 599 || seen.has(rule.status)) {
      return "HTTP 状态码须为不重复的 400–599 整数";
    }
    seen.add(rule.status);
    if (!["retry_same", "failover", "reject"].includes(rule.action)) return "HTTP 错误动作无效";
    if (rule.action === "retry_same" && [400, 401, 403, 413].includes(rule.status)) {
      return `HTTP ${rule.status} 不能原样重试当前配置`;
    }
  }
}

function HTTPErrorRuleFields({ value, onChange, inheritable = false }: {
  value: LLMHTTPErrorRule[] | null | undefined;
  onChange: (rules: LLMHTTPErrorRule[] | null) => void;
  inheritable?: boolean;
}) {
  const rules = value ?? [];
  const mode = inheritable && value == null ? "inherit" : rules.length ? "custom" : "builtin";
  const error = httpRulesError(value);
  const update = (index: number, patch: Partial<LLMHTTPErrorRule>) => onChange(rules.map((rule, i) => i === index ? { ...rule, ...patch } : rule));
  return (
    <div className="grid gap-3 rounded-lg border p-3">
      <div className="grid gap-1">
        <Label className="text-sm">HTTP 状态规则</Label>
        <p className="text-muted-foreground text-xs">按状态码决定重试当前配置、切换后备或直接返回。未列出的状态沿用内置行为；已交付内容和取消请求都不重放。</p>
      </div>
      <Select value={mode} onValueChange={(next) => onChange(next === "inherit" ? null : next === "builtin" ? [] : rules.length ? rules : [{ status: 429, action: "retry_same" }])}>
        <SelectTrigger aria-label="HTTP 状态规则来源"><SelectValue /></SelectTrigger>
        <SelectContent>
          {inheritable && <SelectItem value="inherit">继承全局规则</SelectItem>}
          <SelectItem value="builtin">使用内置默认</SelectItem>
          <SelectItem value="custom">{inheritable ? "自定义（替代全局规则）" : "自定义规则"}</SelectItem>
        </SelectContent>
      </Select>
      {mode === "custom" && rules.map((rule, index) => (
        <div key={index} className="flex flex-wrap items-center gap-2">
          <Input className="w-28" type="number" min={400} max={599} aria-label={`第 ${index + 1} 条 HTTP 状态码`} value={rule.status || ""} onChange={(event) => update(index, { status: Number(event.target.value) })} />
          <Select value={rule.action} onValueChange={(action) => update(index, { action: action as LLMHTTPErrorRule["action"] })}>
            <SelectTrigger aria-label={`HTTP ${rule.status} 的动作`}><SelectValue /></SelectTrigger>
            <SelectContent>
              <SelectItem value="retry_same" disabled={[400, 401, 403, 413].includes(rule.status)}>重试当前，用尽后切换后备</SelectItem>
              <SelectItem value="failover">直接切换后备</SelectItem>
              <SelectItem value="reject">直接返回错误</SelectItem>
            </SelectContent>
          </Select>
          <Button type="button" size="sm" variant="outline" onClick={() => onChange(rules.filter((_, i) => i !== index))}>删除</Button>
        </div>
      ))}
      {mode === "custom" && <Button type="button" size="sm" variant="outline" className="w-fit" disabled={rules.length >= 200} onClick={() => {
        const status = Array.from({ length: 200 }, (_, i) => 400 + i).find((status) => !rules.some((rule) => rule.status === status));
        if (status !== undefined) onChange([...rules, { status, action: "failover" }]);
      }}>添加状态规则</Button>}
      <p className="text-muted-foreground text-xs">重试当前沿用建连次数和间隔，并尊重服务端冷却。任务临时切换仅用于本次调用；没有可用后备时返回错误。</p>
      {error && <p className="text-destructive text-xs" role="alert">{error}</p>}
    </div>
  );
}

/** 「重试与退避」tab：五层的全局默认值。 */
export function RetryPolicyPanel() {
  const [policy, setPolicy] = React.useState<LLMRetryPolicy>(ZERO_POLICY);
  const [loading, setLoading] = React.useState(true);
  const [saving, setSaving] = React.useState(false);

  const load = React.useCallback(async () => {
    setLoading(true);
    try {
      const p = await api.llmRetryPolicy();
      setPolicy({ ...ZERO_POLICY, ...p });
    } catch (e) {
      toast.error(`读取重试策略失败：${(e as Error).message}`);
    } finally {
      setLoading(false);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  async function save() {
    const error = httpRulesError(policy.error_rules);
    if (error) { toast.error(error); return; }
    if (saving) return;
    setSaving(true);
    try {
      // 后端会把越界值夹回区间并回传，直接用回传值刷新，所见即所存。
      const saved = await api.saveLLMRetryPolicy(policy);
      setPolicy({ ...ZERO_POLICY, ...saved });
      toast.success("已保存，即时生效（正在跑的这一轮调用仍用旧参数）");
    } catch (e) {
      toast.error(`保存失败：${(e as Error).message}`);
    } finally {
      setSaving(false);
    }
  }

  const set = (k: LayerKey) => (r: LLMRetryRule) => setPolicy((p) => ({ ...p, [k]: r }));

  if (loading) {
    return (
      <div className="flex items-center gap-2 rounded-lg border border-dashed p-10 text-muted-foreground text-sm">
        <Loader2Icon className="size-4 animate-spin" /> 读取重试策略…
      </div>
    );
  }

  return (
    <div className="grid gap-4">
      <div className="rounded-lg border bg-muted/30 p-3 text-muted-foreground text-xs leading-relaxed">
        一次模型调用的失败会依次经过五层重试，由内到外：
        <span className="text-foreground"> 建连 → 空响应 → 同 provider 安全窗口 → 轮询熔断 → 意图重跑</span>
        。内层用尽才轮到外层，所以次数是
        <span className="text-foreground">相乘</span>
        的——把每层都拉满，一次抖动能烧掉几十次请求。
        全部留空即当前默认值，与没有这页时的行为完全一致。前三层可以在每个模型配置里单独覆盖。
      </div>

      <div className="grid gap-3 md:grid-cols-2 xl:grid-cols-3">
        {(Object.keys(RETRY_LAYERS) as LayerKey[]).map((k) => (
          <RetryRuleFields key={k} layer={k} idPrefix="gl" value={policy[k]} onChange={set(k)} />
        ))}
      </div>

      <HTTPErrorRuleFields value={policy.error_rules} onChange={(error_rules) => setPolicy((p) => ({ ...p, error_rules }))} />

      <div className="flex gap-2">
        <Button onClick={save} disabled={saving}>
          {saving ? <Loader2Icon className="animate-spin" /> : <SaveIcon />}
          保存
        </Button>
        <Button variant="outline" onClick={() => setPolicy(ZERO_POLICY)} disabled={saving}>
          全部恢复默认
        </Button>
      </div>
    </div>
  );
}

"use client";
import type { ReportLocale } from "@/lib/types";

export function ReportLocaleSelect({
  value,
  onChange,
  disabled,
}: {
  value: ReportLocale;
  onChange: (value: ReportLocale) => void;
  disabled?: boolean;
}) {
  return (
    <label
      className="flex items-center gap-1.5 text-muted-foreground text-xs"
      title="切换版式语言；已保存的报告正文和原始报文沿用原文，不作全文翻译。"
    >
      Word版式
      <select
        className="h-8 rounded-md border bg-background px-2 text-foreground"
        aria-label="Word版式语言（正文保持原文）"
        value={value}
        disabled={disabled}
        onChange={(e) => onChange(e.target.value as ReportLocale)}
      >
        <option value="zh-CN">简体中文</option>
        <option value="zh-TW">繁体中文</option>
        <option value="en-US">英文</option>
      </select>
    </label>
  );
}

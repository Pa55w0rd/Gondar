# 可选离线 CLI 证据复核

默认后端仍是 `native`。本功能只替换自动报告恢复中对**已保存材料**的 AI 复核，不替换探索 planner/worker，不给 CLI 目标工具、MCP、Gondar API 或 JWT，也不启动新的任务执行引擎。CLI 必须是能够离线运行并支持下述 stdin/stdout 协议的管理员适配程序；云端 Claude Code/API 等需要联网或凭据的运行方式不属于此模式。

本次没有调用真实模型、安装 CLI/模型或修改实际部署。管理员仍需准备可信 CLI、可选只读本地模型及适当资源配置。

## 启用前提

- 主服务有已启用的 reporter 角色及自动报告复核。不会自动创建角色、解除暂停或改 Agent 配置。
- 主服务与 worker 只共享一个独立队列卷，使用 Linux 文件系统的真实 UID/DAC 权限；不要把队列放在不实施 chown/chmod 的共享文件系统上。主服务的队列生产端需要 root，worker 也须 root 启动以分配身份。
- worker 必须是独立 Linux PID namespace 的 PID 1，且 `/proc` 属于该 namespace；网络接口只能有回环。启动时实际检查，并派生子进程验证 UID/GID、附加组清空、NoNewPrivs、有效/许可/ambient capabilities 全空。配置文本不能代替这些检查。
- worker 不得挂载主服务业务 data、数据库配置、JWT、模型 key、Docker socket 或宿主用户目录。根文件系统只读；CLI 程序与可选模型目录只读。CLI 必须为 root 拥有、非符号链接、不能由组或其他用户修改、无 setuid/setgid 的普通可执行文件。
- 每个队列只支持一个持锁 worker。进程/内存/CPU 配额由容器运行时配置；示例不是通用恶意代码沙箱，也不承诺防御内核漏洞或可信管理员改动。

身份分配从 UID/GID 200000 起持久递增；当前 user namespace 必须能实际映射并降到该数值身份。受限 rootless 映射或不实施 Unix 权限的卷会被拒绝，不自动降低隔离要求。

队列只接纳 root 拥有的空目录作首次初始化，写入持久 v1 格式 marker 后才收紧权限；既有目录须有匹配 marker，顶层只能包含本协议文件及 nonce job 目录。扫描最多读取 257 个条目并以 256 为上限，超限拒绝；不收编业务目录，不改变其权限或内容。现有路径前缀若为符号链接则在创建前拒绝。合法并发初始化及原子 `.tmp` 窗口有回归覆盖；首次 marker 的短暂写入只进行有界初始化等待，与调用预算无关。

可选 [compose.offline-review.example.yml](compose.offline-review.example.yml) 与 [review-worker.example.json](review-worker.example.json) 展示上述挂载和能力集合。入口直接为 `/app/gondar review-worker`，不能经过原安装助手或其他 PID 1 包装器。请使用包含本功能的同一 Gondar 镜像；示例 `latest` 只是占位，不代表本次已发布该镜像。CLI 和配置文件须由管理员管理，配置只含 JSON argv；不做 shell 拼接，不将材料插入命令参数。

主服务仅在管理员显式设置以下环境时选队列：

```text
GONDAR_REPORT_REVIEW_BACKEND=cli
GONDAR_REPORT_REVIEW_QUEUE=/queue
```

管理员需将示例的队列卷单独挂到主服务同一路径。本文没有修改主 compose 或实际部署。空值/`native` 保持原后端；未知后端、缺 worker、超时、格式错误或冲突会按已有 unavailable 交付现有材料，不静默改用外部模型，也不等待人工审核。

## CLI 协议与任务隔离

管理员配置 `argv` 的第一个元素为绝对程序路径，其余是固定参数。每个 attempt 启动新进程，CLI 不选择命令。输入是单个 JSON，含 version=1、宿主生成的 nonce/attempt/snapshot、instruction、已脱敏且有大小上限的 material、可选父 deadline 和独立 call_limit_ns。CLI 从 stdin 读取；原数据库材料及平台配置不挂载。

队列目录只由 root 读写，输入文件 root 拥有且 0400，子进程只继承其只读 FD。每个 job 使用持久分配、重启不复用的数值 UID/GID，空附加组与 capabilities，并启用禁止提权。工作目录仅该身份可写。为避免开放队列目录的遍历权限，工作目录经已有 FD 切换，HOME/TMP 为 `/proc/self/fd/3/home` 与 `/proc/self/fd/3/tmp`；适配程序及其子程序须兼容该路径和数值 UID，不能依赖 passwd 条目或关闭这些 FD 后再访问 HOME/TMP。仅传固定 PATH、语言及私有 HOME/TMP，不继承代理、平台配置或任何密钥环境变量。

stdout 只允许一个不超过 16 KiB 的 JSON 对象，无日志前缀、Markdown 围栏、重复 key 或尾随第二对象：

```json
{
  "version": 1,
  "nonce": "原样回显本次宿主nonce",
  "attempt": 1,
  "snapshot": "原样回显本次宿主snapshot",
  "review": {
    "state": "insufficient",
    "reason": "用短中文说明已有材料具体缺少什么。",
    "references": []
  }
}
```

state 只接受 supported、insufficient、conflicting；引用仍由主服务对照本次已存正文校验，缺可核验引用不能成为 supported。结果不能另填 task/finding 身份、工具执行状态或宿主授权。旧 nonce、旧 attempt、旧 snapshot、未知字段、重复 JSON 和超量输出均拒绝。stderr 另有 8 KiB 上限，不作为证据或原样暴露错误。

可选 `cost_usd` 是 CLI 自报值。未提供时明确 unknown，不记为 0；提供时只作为 `cli_self_reported_not_invoice` 随已有报告 CAS 一次保存到 `report_review.cli_receipt`。它不是账单、不汇总为已付款、不用于硬预算。CLI 没有原生 token 用量读数，活动保存 SQL NULL，metadata 标记 backend=cli/usage_status=unknown，摘要说明用量未知；不会制造零 token 已测量事实。原生 token 合计不代表包含这部分未知用量。

## 期限、失败及清理

报告 job 的总预算取 reporter.RunSecs：正值按配置，0 只继承父取消。本次修掉了报告恢复把 0 隐藏改成十分钟的旧 fallback，保留已有配置值，不迁移已有 0。现有自定义 Agent 的默认正值不变。

**整 job 与单次调用不同**：native 单次模型调用仍保留既有十分钟故障保护；显式正值（包括大于十分钟）传入该调用预算。CLI 用同一预算，在 worker 实际启动本次 CLI 时计时，排队不提前消耗单次调用保护；正值 job deadline/父取消可更早结束。0 不承诺永不返回的模型能无限悬挂。

报告数据库 lease 固定为 90 秒并定期续租，与总预算分离；任务/证据变化及续租失败仍按原 fencing 停止。队列的 30 秒心跳宽限只处理父端消失，不是总运行期限。取消会杀进程组；私有 PID namespace 内还按本次唯一 UID 收敛另建 session 的孙进程并回收。管道最多额外收敛一秒，进程清理最多两秒；无法清理时 worker 退出，由其 PID namespace 收敛余下进程，不继续处理下一任务。

成功返回后父端 ACK，worker 清理该 job 的工作目录和冻结输入副本；父端取消也写 cancel/ACK。父端崩溃则心跳过期后清理。worker 重启不会重放旧 worker 实例的请求。失败中止而尚未 ACK 的目录只在可信 worker 恢复时按身份/父端存活状态协调，不批量重放外部动作。队列卷中的 worker 心跳、锁和单调 UID 分配文件保留用于协调。原 DB 证据、旧报告、状态和归档内容不由文件清理修改。

## 实际验证范围

使用合成 CLI、独立 PG 和 WSL 子命名空间验证；未使用真实模型/凭据/目标。Linux 检查在 `unshare --mount --net --pid --fork --mount-proc` 子环境运行，tmpfs 仅挂在本轮 `cli-review/runtime` 子树，不修改全局 WSL 网络。验证包含实际 UID、空 capabilities、只读输入、跨 job DAC、符号链接、单一严格 JSON、旧身份拒绝、取消及逃逸孙进程回收、未知费用、既有报告 CAS。验收回执另记录确切 Go 版本、测试与未覆盖项。

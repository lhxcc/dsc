# pigo-desktop：AOCI 认知索引集成方案（终版）

> 日期：2026-12-18 ｜ 范围：`/Users/apple/workspace/golang/pigo-desktop`
> 依据：aoci-code 官方仓库（README、`docs/getting-started.md`、`docs/agent-integrations.md`、`docs/overview-delivery.md`、`docs/troubleshooting.md`、`docs/managed-scope-and-budget.md`）+ 对 `aoci` 0.2.0 二进制的实测 + pigo-desktop 源码链路核验

---

## 1. 需求与既定决策

1. `aoci` 执行路径、MCP 配置等**配置**放在「设置 → 智能体 → 认知索引」。
2. 「项目」处可**手动触发**生成索引。
3. 也可**通过对话**生成索引。

已定交互：
- 对话入口 = 新会话 + 预填提示词，**不自动发送**。
- 设置页 MCP 区块 = **只读展示 + 重新同步**。
- 不打包 / 不下载 / 不代升级 aoci 二进制。

## 2. 官方事实校准表

### 2.1 命令行为（实测 0.2.0）

| 命令 | 事实 |
|---|---|
| `aoci --version` | 输出 `aoci version 0.2.0 (commit …, built …)`；**无 `version` 子命令** |
| `init` | 写 `aoci.txt`、`aoci.meta.txt`、`aoci.code.txt`、`AGENTS.md`（managed block，约 10 KB）、`.aoci/config.json`、`.aoci/.gitignore`、`.aoci/hooks/`、`.aoci/verify_history/`、`.gitattributes`（`* text=auto eol=lf`，已存在则不覆盖） |
| `init --agent pi` | 额外写 `.pi/mcp.json`（server 名 `aoci`，`args=["--repo",<abs>,"mcp"]`），并把 `.pi/mcp.json` 追加进项目 `.gitignore` |
| `init` 默认 | `--locale en-US`、`--scope-profile production`、`automation.mode=auto`；**不调用模型**，不编造条目 |
| `init` 幂等性 | 已有索引时**只写宿主配置**，不动正式资产（官方 `getting-started.md` §"When the repository already has an index"） |
| `scan` | 首次建立 `.aoci/baseline.json`；**二次执行直接拒绝**，`--dry-run` 同样拒绝；`--force` 会抹掉未解决 drift，Managed Scope 下即使 `--force` 也拒绝 |
| `scan --json` | 返回 `authoring_estimate.rounds` / `parallel_rounds` / `parallel_batches` / `source_lines` —— **官方口径的工期估算** |
| `status --json` | `index_entries`、`baseline_exists`、`baseline_files`、`baseline_updated`、`volume_states`、`governance{result,aligned,next_action,findings,missing,stale,orphan,unbaselined}` |
| `status --deep` | **Legacy 布局专用**，Volumes v1 下不是维护路线 → 我们不用它 |
| `verify --json` | `structure_valid`、`governance_aligned`、`volumes[].object_count`；未对齐时 **exit 1** |
| `check --json` | `ok`、`findings[{code,domain,target}]`、`next_action`；未对齐时 **exit 1** |
| `doctor` | 只有人类可读文本，**`--json` 不生效** |
| 非 Git 目录 | `init`/`scan` 仍可运行（改走磁盘扫描） |

### 2.2 pigo-desktop 侧核验

| 项 | 结论 | 位置 |
|---|---|---|
| pigo 是否读 `.pi/mcp.json` | **不读** | MCP 记录只来自 `capability_dir(level, project, "servers")` = `<project>/.agents/servers/*.json`（`host-core/src/mcp_servers.rs`） |
| pigo 是否读项目 `AGENTS.md` | **读**，注入模型上下文 | `launch.rs:292` → `entries.push({"source":"AGENTS.md",...})` |
| MCP 工具结果是否被截断 | **不截断**，但被 JSON 包装 | `mcp.rs::execute` 返回 `{ok, content: <整个 MCP 响应>}` → host-core 原样透传 → sidecar `toolResultContent` 走 `prettyJSON(object)` |
| pigo 是否声明 MCP elicitation | **否**，`initialize` 里 `"capabilities": {}` | `mcp.rs:553` |
| 工具目录是否每轮重组装 | 是 | `launch::resolve_launch` 每个 prompt 路径都调用，内部 `aoci::sync` → `state.mcp.definitions(...)` |

## 3. 三件事必须分开（核心结论）

官方把流程拆成三段，混作一个"生成索引"按钮会直接误导用户：

| 阶段 | 做什么 | 谁执行 | 量级 |
|---|---|---|---|
| **初始化** | `init`（骨架 + AGENTS.md + 宿主配置）+ `scan`（基线） | CLI，秒级 | 实测 240 ms / 7 文件 |
| **构建索引** | 模型读每个文件，逐条写 FRAS 条目 | 只能由模型经 MCP 做 | **约 1 小时 / 20 万行，分批续跑** |
| **校验对齐** | `verify` + `check` | CLI，秒级 | 13,850 文件约 1.1 s |

因此项目对话框给三个动作：**初始化索引** / **校验对齐** / **用对话构建索引**。UI 不得承诺"点一下出索引"。

## 4. 关键红线

### R1 · 状态只有一个来源：`aoci status --json`
不自己探测 `aoci.txt` / `baseline.json` 判断能否 scan，不用 `--deep`。"下一步做什么"直接由 `governance.next_action` 驱动，不在前端复刻状态机（官方多处明令 `do not duplicate the internal state machine in a wrapper`）。

### R2 · 退出码不是成功判据
`verify`/`check` 未对齐就返回 1。成败读 JSON 的 `ok` / `structure_valid` / `governance_aligned`。

### R3 · 永不传 `--force`；已带索引的仓库不 scan
- `baseline_exists = true` → 不执行 scan，按钮禁用。
- **已带索引的 clone**（`aoci.txt` + `baseline.json` 都在）→ 官方要求"不要 scan，只 `init --agent` 补宿主配置"。对我们而言宿主配置由 pigo 自己写，所以这类项目**只需 sync 注册**，连 init 都可跳过。

### R4 · 不再自造 `.gitignore` 预检
`scan` 自己会以 `formal_cognition_assets_git_ignored` 拒绝，并指名资产与规则。UI 只需解析该错误码给可读文案 —— 自己扫 `.gitignore` 既不如官方准（还有 `.git/info/exclude`、`core.excludesFile`），也是白做。

### R5 · 不硬编码提示词流程
`init` 写入的 `AGENTS.md` 含约 10 KB 协议，且被 pigo 每轮注入。协议明文禁止预置工作流：

> Do not preload, guess, or reconstruct these specialized workflows.

提示词只点名 `aoci_rules`（AGENTS.md 明示的 minimal entry point）并委托给 AGENTS.md + Guide。

### R6 · MCP 记录必须是项目级，绝不能是全局（串仓库风险）
`aoci mcp` 绑定启动时的 `--repo`。官方 troubleshooting 明确：注册在全局配置时**所有项目都会出现这些工具，但都操作那一个仓库**。→ `sync` 必须写 `<project>/.agents/servers/`；若发现同名全局记录（`~/.agents/servers/aoci-mcp.json`），移除并提示。

### R7 · pigo 不支持 elicitation，人类批准只能走终端
aoci 的 `aoci_maintain(intent=human_approval)`、`scope activate` 都依赖 MCP form elicitation；pigo 的 `initialize` 只发 `capabilities: {}`，会得到 `host_dialog_unavailable`。UI 必须如实显示"需要你在终端执行"以及可复制的 `next_commands`，不能承诺全自动。

### R8 · 构建过程会让工作树变脏
每个 authoring 批次都写 `aoci.code.txt` + `.aoci/baseline.json`，未提交前树是脏的（官方 troubleshooting §"The repository must keep a clean working tree"）。对话入口要提前说明，避免用户误以为出错。

### R9 · 不要暴露 `--scope-profile`，要暴露 `--locale`
- `--scope-profile`（`production`/`full`/`custom`）决定 Managed Scope 严格度，误配会让 `scan` 行为变得不可解释 → 固定 `production`。
- `--locale`（`zh-CN`/`en-US`）决定索引文本语言，错了要重建 → 给用户选，默认跟随界面语言。

## 5. 改动清单

### 5.0 代码组织约束（先定，避免返工）

pigo-desktop 的 `desktop/AGENTS.md` 把 `router.rs` 列为 God Module（`SHRINK OR STAY STABLE`）。因此：

- **不要往 `router.rs` 的 match 里继续加 aoci 通道**。在 `aoci.rs` 里加一个 `pub async fn route(state, channel, params) -> Option<Value>`，`router.rs` 只加一段前缀分发（`channel.starts_with("pi-desktop/aoci/")`）。与既有 `im/channel/` 的处理方式同构。
- `ProjectCognitionDialog.tsx` 只做展示与动作触发；状态换算（phase → 文案/禁用）抽到同目录 `cognition-state.ts`，便于单测。
- 新建分支 + worktree（`desktop/AGENTS.md` §4 强制），不碰当前工作树里未提交的 repowiki 删除等改动。

### 5.1 Rust：`src-tauri/src/aoci.rs`

1. `Probe` 增字段（经 `status --json` 填充，仅在 `.aoci/` 存在时执行）：
   `indexEntries`、`baselineExists`、`baselineFiles`、`baselineUpdated`、`governanceAligned`、`nextAction`、`pending{missing,stale,orphan,unbaselined}`、`volumeStates`、`record`。
2. `pub async fn initialize(state, project_path, locale)`：
   - 守卫：无项目 / 未装二进制 → 可读错误；`baselineExists` → `{ok:false, blocked:"baseline"}` 且不执行。
   - 步骤：`init --agent pi --locale <l>`（仅当 `aoci.txt` 缺失）→ `scan --json`。
   - 从 `scan --json` 提取 `authoring_estimate` 一并返回（`rounds` / `parallel_rounds` / `source_lines`）。
   - 结束调 `sync(state, Some(root), true)`，返回 `{ok, blocked?, steps, estimate, status}`。
3. `pub async fn verify(state, project_path)`：跑 `verify --json` + `check --json`，按 JSON 判成败，截 `findings` 前 20 条，带 `nextAction`。
4. `pub async fn route(...)`：`status|sync|setPath|pickBinary|openPanel|initialize|verify` 单入口分发。
5. 错误码映射表（供 UI 直接取用）：`formal_cognition_assets_git_ignored`、`baseline_missing`、`scope_change_required`、`managed_scope_human_approval_required`、`legacy_read_only_migrate_required`、`host_dialog_unavailable`。

### 5.2 shared：`types/capabilities.ts` + `protocol.ts`

```ts
type AociRecord = { id: string; label?: string; level?: string; projectPath?: string;
                    command?: string; args?: string[]; enabled: boolean; path?: string };
type AociStep = { name: string; code: number | null; ok: boolean;
                  stdout: string; stderr: string; durationMs: number };
type AociEstimate = { rounds?: number; parallelRounds?: number; sourceLines?: number };
type AociStatus = {
  /* 既有 */ installed, bin?, configuredPath, source, version?, versionOk,
  projectPath?, projectEnabled, registered, detail?,
  /* 新增 */ indexEntries?, baselineExists?, baselineFiles?, baselineUpdated?,
  governanceAligned?, nextAction?, pending?, volumeStates?, locale?, record?,
  /* 新增：确定性错误码 → UI 文案 */ blockerCode?: string,
};
type AociInitializeResult = { ok: boolean; blocked?: "baseline"; steps: AociStep[];
                              estimate?: AociEstimate; status: AociStatus };
type AociVerifyResult = { ok: boolean; structureValid: boolean; aligned: boolean;
                          findings: { code: string; domain?: string; target?: string }[];
                          nextAction?: string; steps: AociStep[]; status: AociStatus };
```

`IPC.invoke` 增 `aociInitialize`、`aociVerify`。

### 5.3 前端：恢复设置页

- `lib/settings-search.ts` 加回 `"aoci"` 与 `SETTINGS_NAV` 条目（`agent` 组，位于 `mcp` 之后）。
- `features/settings/SettingsPage.tsx` 加回 `AgentAociPage` 分支与 `IconDatabase` 映射。
- 重建 `components/settings/AgentAociPage.tsx`：
  - **可执行文件**：`wide` 行 + `.aoci-path`（输入 + 选择 + 保存 + 自动检测），显示 `source` 四态与版本。
  - **索引语言**：`zh-CN` / `en-US`，注明"只影响下次 init，不会重建已有索引"。
  - **MCP 接入（只读）**：`record.id` / `command` / `args` / `level` / 落盘路径 / `enabled`；「重新同步」调 `syncAociIndex({recheck:true, projectPath})`。
  - **两处说明**：① `.pi/mcp.json` 由 aoci 自产、pigo 不读，真正生效的是 `.agents/servers/aoci-mcp.json`；② 这条记录**必须留在项目级**，放全局会让所有项目共享同一个仓库的工具（R6）。
  - **诊断**：提供可复制的 `aoci --repo <proj> doctor` 命令（不做解析，它不支持 `--json`）。

### 5.4 前端：`ProjectCognitionDialog.tsx` 改为生成入口

- 去掉路径配置，只留只读状态：条目数、基线文件数 / 更新时间、待补 / 漂移 / 孤儿、对齐徽标、`nextAction` 原文（小字、"机器建议"）。
- **三个动作**：
  1. **初始化索引** — 未装则禁用并指向设置页；`baselineExists` 时禁用（"已有基线，不会重建"）；点击先展开写入物确认（`aoci.*.txt` / `AGENTS.md` / `.aoci/` / `.gitattributes` / `.gitignore` 追加两行 / `.pi/mcp.json`），确认后执行；完成后展示每步输出与 `estimate`（"预计 N 轮作者，可并行 M 路，需读约 L 行源码"）。
  2. **校验对齐** — 展示 `structureValid` / `aligned` / `findings` 前 20 条 / `nextAction`；命中 `blockerCode` 时给对应中文提示与可复制命令。
  3. **用对话构建索引** — 仅 `projectEnabled` 时可用；`newSession({projectPath})` → `composerPrefill` → 关闭对话框；若 `governanceAligned` 已为真，文案改为"增量维护"。
- 构建前提示 R8（工作树会变脏）与 R7（需要人类批准时只能去终端）。

### 5.5 前端：`lib/aoci-prompt.ts`

```ts
export const AOCI_BUILD_PROMPT = [
  "为当前项目建立 AOCI 认知索引。",
  "",
  "先调用 aoci_rules 取得本会话的运行时契约，然后严格按它、项目 AGENTS.md 里的 AOCI 协议、以及 aoci 返回的 Guide 执行——不要自行猜测或简化流程。",
  "",
  "索引可能较大：按 aoci 给出的批次逐批写入，直到 remaining 为 0。批次内的内部步骤不必逐批问我，只在需要我批准、或确实无法继续时停下。",
  "如果有子代理，可以按 Maintain 给出的 siblings 并行作者。",
  "",
  "完成后用 aoci check 复核，并告诉我：已写入多少条目、还剩多少文件未覆盖、是否 aligned。",
  "若看不到 aoci_* 工具，先运行 aoci --repo . status 报告状态，不要编造条目。",
].join("\n");
```

只点名 `aoci_rules` 一个入口；并行那句是官方给的用法（由 `code_plan.siblings` 驱动），不构成硬编码状态机。

### 5.6 i18n（8 语言）

`project.cognition.*`：`init`、`initRunning`、`verify`、`verifying`、`build`、`buildHint`、`incrementalBuild`、`blockedBaseline`、`initWrites`、`dirtyTreeNotice`、`terminalApprovalNotice`、`estimate`、`entries`、`baselineFiles`、`pending`、`stale`、`orphan`、`aligned`、`notAligned`、`nextActionHint`、`goToSettings`
`settings.aoci.*`：`locale`、`localeZh`、`localeEn`、`localeHint`、`recordCommand`、`recordArgs`、`recordPath`、`recordLevel`、`resync`、`hostFilesNote`、`projectScopeOnly`、`doctorCommand`
`settings.nav.aoci` 恢复。

### 5.7 文档

- `docs/desktop-aoci-cognition-index-plan.md`：改为三阶段口径，补 R1–R9。
- `desktop/docs/spec/03-runtime/01-ipc-protocol.md` 12a.1：新增 `initialize` / `verify` 通道、新增状态字段、错误码映射表、"退出码 1 = 未对齐"、`init` 后 AGENTS.md 被注入的行为预期。
- 若涉及 MCP 风险等级表，补一句"aoci 只读 6 工具为 low"。

## 6. 状态机

| 条件 | 初始化 | 校验 | 对话构建 |
|---|---|---|---|
| 未安装 / 路径失效 | 禁用 → 设置页 | 禁用 | 禁用 |
| 无 `aoci.txt` | 可点（init + scan） | 禁用 | 禁用 |
| 有 `aoci.txt`、无 baseline | 可点（仅 scan） | 可点 | 可点 |
| 有 `aoci.txt`、有 baseline | 禁用（不改正式资产） | 可点 | 可点 |
| `governance.aligned = true` | 禁用 | 可点（显示已对齐） | 可点（增量维护） |

## 7. 落地顺序（每步可独立验证，避免一次性大改返工）

1. **只读层**：`aoci status --json` 接入 → 设置页与项目对话框只显示状态，不提供任何写动作。验证：真实仓库上数字与 `aoci status` 命令行一致。
2. **CLI 动作层**：`initialize` / `verify` 通道 + 项目对话框两个按钮。验证：空项目初始化后 `baselineExists=true`、`indexEntries=0`；二次点初始化被 `blocked="baseline"` 拒绝。
3. **对话入口**：`composerPrefill` + 提示词。验证：新会话预填未发送；发送后首轮即可见 `mcp_aoci_mcp_*`（init 与对话是两次独立 launch）。
4. **设置页收口**：导航恢复、二进制路径、locale、MCP 记录只读展示、重新同步、R6 全局记录检查。

## 8. 风险与验证清单

| 编号 | 风险 | 验证方式 | 兜底 |
|---|---|---|---|
| V1 | MCP 结果被 JSON 包装（`prettyJSON`），大段索引可读性/ token 成本变差 | 构建时观察模型收到的 `aoci_overview` / `aoci_maintain` 结果是否仍能定位 chunk marker 与 `next_cursor` | `aoci config set overview_delivery.chunk_tokens 4000`；若仍不可用，再评估对 `mcp_` 的 text content 做扁平化（行为变更，单独评审） |
| V2 | pigo 的结果窗口未测（官方明说 Pi 未测） | 一次完整 authoring 批次是否被截断 | 同上；必要时调 `maintain_transport_budget_bytes` |
| V3 | 首次构建需人类批准，pigo 无 elicitation | 触发 `scope_change_required` 场景 | UI 显示 `next_commands`，用户在终端执行 |
| V4 | 上下文压缩后 AOCI 要求重载 Whole-Index | pigo 压缩后继续对话 | 已知行为，文档写明；若反复重载影响体验，再评估 `cognition_refresh_threshold` |
| V5 | 每个 prompt 都注入 10 KB AGENTS.md | 观察 token 计数 | 官方设计，不改 |

## 9. 不做

- 不带 `--force`、不自动重扫基线、不改正式资产。
- 不自动发送对话首条消息。
- 不在设置页编辑 MCP 记录字段。
- 不暴露 `--scope-profile`、不接 `--hooks`、不做 `database` 源管理。
- 不用 `doctor` 做结构化诊断、不自己扫 `.gitignore`。
- 不下载 / 打包 / 升级官方二进制；不在 pigo 内重建索引 UI。
- 生成不流式：CLI 步骤单次 invoke 跑完，不引入后台作业与轮询。
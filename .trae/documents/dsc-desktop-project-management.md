# DSC 桌面端「项目管理」实现计划

> 参考对象：pigo-desktop 的项目（Project）模型与切换语义。
> 范围（已与用户确认）：阶段 0-3 —— 数据目录外置并迁移、项目注册表、真正的项目切换（重建宿主运行时）、项目级状态隔离（会话/记忆/附件/临时/定时任务、项目指令注入、重启恢复）。
> 忙时策略（已确认）：回合进行中拒绝切换项目。
> 数据目录策略（已确认）：config/sessions/memory/attachments/temp/projects.json 全部外置到系统 app data 目录，bundle 只做只读模板，首次启动自动迁移。

---

## 1. 现状分析

### 1.1 现在的「工作区」是启动期常量

- 工作区根在 `boot()` 里解析后写入包级全局 `core.WorkspaceRoot`：[start.go](file:///Users/apple/workspace/golang/dsc/desktop/start.go#L248)。
- 根路径经 `InjectRuntimeEnv` 以 `DSC_WORKSPACE_ROOT` 注入每个插件进程的 **spawn 环境**：[assemble.go](file:///Users/apple/workspace/golang/dsc/boot/assemble.go#L290-L310)。宿主内置工具/沙箱同样读 `core.WorkspaceRoot`。
- 含义：**只改全局变量不会改变已启动插件看到的根**，切换必须重建插件进程。

### 1.2 数据全部落在 .app bundle 内

- `resolveHomeDir()` 返回运行时目录（安装后是 `Contents/Resources/dsc-runtime`），随后：
  - `config.yaml`：`<execDir>/config/config.yaml`（[start.go](file:///Users/apple/workspace/golang/dsc/desktop/start.go#L234)）
  - 会话：`session.Dir(execDir)`（`<execDir>/sessions`，[start.go](file:///Users/apple/workspace/golang/dsc/desktop/start.go#L202)）
  - 记忆/附件/临时/技能：[start.go](file:///Users/apple/workspace/golang/dsc/desktop/start.go#L199-L204)
- 后果：写 config 会破坏 app 签名；覆盖安装 dmg 会丢配置与项目数据。

### 1.3 可复用的现有能力

- 会话默认 id 已按工作区路径编码：`session.SessionKeyForProject`（[store.go](file:///Users/apple/workspace/golang/dsc/session/store.go#L53)），`Manager.DefaultSessionID()` 已使用它（[manager.go](file:///Users/apple/workspace/golang/dsc/core/manager.go#L1628-L1630)）。
- 会话/导出的目录来自 `ManagerConfig.ExecDir`：
  - `sessionDir()`：[manager.go](file:///Users/apple/workspace/golang/dsc/core/manager.go#L1461-L1470)
  - `ExportSession`：`ExecDir/exports`（[manager.go](file:///Users/apple/workspace/golang/dsc/core/manager.go#L1486)）
  - `StartCron`：`ExecDir/cron`（[cron.go](file:///Users/apple/workspace/golang/dsc/core/cron.go#L28)）
  - `presetsDir()`：`ExecDir/config/presets`（[manager.go](file:///Users/apple/workspace/golang/dsc/core/manager.go#L3086-L3088)）
- 启动失败后的「配置自愈 + 重建插件集」已经是一条完整的重启配方，可作为 `launch()` 抽取的骨架：[start.go](file:///Users/apple/workspace/golang/dsc/desktop/start.go#L376-L424)。
- 原生目录选择器可用：`mygo.Dialog.Open(OpenDialogOptions{Directory: true})`（`~/go/pkg/mod/github.com/egoist/mygo@v1.0.0-beta.10/dialog.go#L47-L50`），现有 `PickImage` 是同一 API 的文件版实现：[host.go](file:///Users/apple/workspace/golang/dsc/desktop/host.go#L726-L748)。
- 前端已有：侧栏工作区块 [index.html](file:///Users/apple/workspace/golang/dsc/desktop/index.html#L38-L50)、会话列表渲染 [main.ts](file:///Users/apple/workspace/golang/dsc/desktop/src/main.ts#L734-L788)、管理面板分发 [main.ts](file:///Users/apple/workspace/golang/dsc/desktop/src/main.ts#L1453-L1474)、面板入口按钮 [index.html](file:///Users/apple/workspace/golang/dsc/desktop/index.html#L60-L67)。

### 1.4 pigo 可借鉴的抽象

- 项目记录：`{id, path, name, pinned, created_at, last_opened_at}`（pigo `model.rs`），排序 `pinned → last_opened_at → name`。
- 切换语义：切项目时清空会话面板/工作面板上下文，记住最近项目（pigo `project-slice.ts`）。
- 会话绑定项目：session 带 `projectPath`，解析顺序「显式绑定 → 唯一 primary root → 首个候选」。
- 项目上下文注入 prompt：`projectInstructions`（全局 + 项目 AGENTS.md）随请求下发。

---

## 2. 目标数据模型与目录布局

### 2.1 双根目录

- `runtimeDir`：随包只读（`plugins/`、`skills/`、`config/config.example.yaml`、`config/presets/`），沿用现有 `resolveHomeDir()` 结果。
- `dataDir`（新增，可写）：
  - macOS：`~/Library/Application Support/DSC-Desktop`
  - Windows：`%APPDATA%\DSC-Desktop`（缺失时 `%LOCALAPPDATA%`）
  - Linux/BSD：`$XDG_DATA_HOME/dsc-desktop`，否则 `~/.local/share/dsc-desktop`
  - 覆盖优先级：`DSC_DATA_DIR` > 上述默认；**若设置了 `DSC_HOME` 且未设置 `DSC_DATA_DIR`，则 `dataDir = DSC_HOME`，并进入「legacy 布局」**（保留开发/TUI 共用目录的习惯）。
  - **legacy 布局语义**：不迁移任何旧数据；默认项目直接**复用** `<dataDir>/sessions|memory|attachments|temp|cron` 原路径（`SessionDir` 等指向原处），只额外生成 `projects.json`；此后新建的项目仍使用 `projects/<id>/...` 独立目录。避免把 TUI 正在用的会话搬走导致历史“消失”。

### 2.2 dataDir 布局

```
<dataDir>/
  projects.json                    项目注册表（v1）
  projects.json.bak                上一次成功写入的备份
  probe-cache.json                 上下文窗口探测缓存（按 base_url 键，见 §3.4）
  config/
    config.yaml                    迁移/首次生成
    config.<profile>.yaml          从模板复制
    presets/                       从模板复制，可被用户修改
    config-backups/                自愈备份（沿用 core 逻辑，路径改到此）
  plugins/                         用户安装/升级的插件（可写层，runtime/plugins 只读回退）
  projects/<projectID>/
    sessions/                      该项目会话（Manager.SessionDir）
    memory/                        DSC_MEMORY_DIR
    attachments/                   DSC_ATTACHMENT_DIR
    temp/                          DSC_TEMP_DIR
    cron/                          Manager.CronDir
  exports/                         会话导出（全局）
  .migrated-from-bundle            迁移标记（内容为来源 runtimeDir）
```

> legacy 布局（`DSC_HOME` 且未设 `DSC_DATA_DIR`）下，默认项目的 `sessions/memory/attachments/temp/cron` 仍是 `<dataDir>/` 根下的原目录，不建 `projects/<id>/`；只新增 `projects.json`、`probe-cache.json` 与 `plugins/`。

### 2.3 注册表结构（`desktop/projects.go`）

```go
type projectRecord struct {
    ID           string `json:"id"`            // sha256(canonicalKey) 前 12 位十六进制
    Path         string `json:"path"`          // canonical 绝对路径，正斜杆
    Name         string `json:"name"`          // 默认 basename，可重命名
    Pinned       bool   `json:"pinned"`
    CreatedAt    int64  `json:"createdAt"`     // Unix 秒
    LastOpenedAt int64  `json:"lastOpenedAt"`
    LastSession  string `json:"lastSessionId,omitempty"`
}

type projectRegistry struct {
    Version  int             `json:"version"`   // 固定 1
    ActiveID string          `json:"activeId"`
    Projects []projectRecord `json:"projects"`
}
```

DTO（对外）：

```go
type ProjectDto struct {
    ID           string `json:"id"`
    Path         string `json:"path"`
    Name         string `json:"name"`
    Pinned       bool   `json:"pinned"`
    LastOpenedAt int64  `json:"lastOpenedAt"`
    Current      bool   `json:"current"`
    Available    bool   `json:"available"` // 路径当前是否存在（失效项目可重定位/移除）
}
```

### 2.4 规范化与去重

- `canonicalProjectDir(path)`：
  1. `strings.TrimSpace`；空则报错；
  2. `core.PAbs` → `core.PClean` → 存在时 `core.PEvalSymlinks`；
  3. 反斜杆两行替换（先 `\\` 后 `\`，AGENTS §10）后 `core.PClean`；
  4. `os.Stat` 必须是目录；不可读时报错。
- 去重键：`canonicalKey = strings.ToLower(path)` 当 `runtime.GOOS` 为 `darwin`/`windows`，否则原样。
- ID：`sha256(canonicalKey)` 前 12 位 hex；同一目录重复打开返回已有记录（不新增）。**ID 一经创建即为不透明主键**：`RelocateProject` 更新 `Path` 时保留原 ID 与 `LastSession`，会话目录（`projects/<id>/`）因此不丢；重定位时若新路径已被其它项目占用则拒绝。
- 排序：`Pinned desc → LastOpenedAt desc → Name asc`（唯一排序点 `sortProjects`，所有 API/UI 共用）。

### 2.5 原子写

- 写 `<dataDir>/projects.json.tmp` → `Sync` → `os.Rename` 覆盖 `projects.json`。
- 写前把现有 `projects.json` 复制为 `.bak`（仅当现有文件可解析时）。
- 读取失败：依次尝试 `.bak`；都失败则返回空注册表并让调用方用“当前工作区”创建默认项目（不阻塞启动）。

---

## 3. 逐文件改动

### 3.1 core（最小扩展，保持默认行为不变）

**`core/manager.go`**
- `ManagerConfig` 增加字段：
  - `SessionDir string`：为空时保持 `session.Dir(ExecDir)`。
  - `CronDir string`：为空时保持 `PJoin(ExecDir,"cron")`。
  - `PresetsDir string`：为空时保持 `PJoin(ExecDir,"config","presets")`。
- `sessionDir()`：`if m.config.SessionDir != "" { return m.config.SessionDir }`。
- 新增导出 `func (m *Manager) SessionDir() string { return m.sessionDir() }`，供桌面 `History()` 使用。
- `ExportSession` 的导出目录改为 `PJoin(m.sessionDir(), "..", "exports")`？**不采用**。保持 `ExecDir/exports`，桌面在 `launch` 时把 `ExecDir` 传 runtimeDir，导出仍落 runtime（只读风险）。改为新增 `ManagerConfig.ExportDir`（为空回退 `PJoin(ExecDir,"exports")`），桌面传 `dataDir/exports`。

**`core/cron.go`**
- `StartCron` 使用 `m.cronDir()`：`CronDir` 非空时用之。

**`core/manager.go`（presets）**
- `presetsDir()` 优先 `PresetsDir`（非空），否则原逻辑。

**测试**（`core/manager_config_paths_test.go` 新增）
- 三个覆盖字段生效；为空时与旧路径一致（回归）。
- `SessionDir()` 与 `sessionStore()` 实际落盘位置一致。

### 3.1b core + boot：插件目录可写覆盖层（本期落地）

**`core/manager.go`**
- `ManagerConfig` 增加 `WritePluginDir string`：用户安装/升级插件的可写根（桌面传 `dataDir/plugins`）；为空时回退 `ExecDir/plugins`（TUI 行为不变）。
- 新增 `pluginSearchDirs() []string`：`[WritePluginDir, PluginDir]` 去重、去空。
- 新增 `resolvePluginBinary(binaryPath string) string`：绝对路径原样返回；相对路径按 `pluginSearchDirs()` 顺序找存在的文件，命中即返回**绝对路径**；都不存在时返回原值（让 exec 报出原始错误）。
- `pluginCmd` 与 `HotReload` 的 `newBinaryPath` 入口统一走 `resolvePluginBinary`——这是全部 8 个插件拉起点（load / hot reload / 各类型）的唯一解析点，避免逐点改漏。
- `pluginsRoot()` 语义改为**写根**：`WritePluginDir` 非空时用它，否则 `PJoin(ExecDir,"plugins")`。

**`core/dsc_plugin_tool.go`**
- `install_dsc_plugin` / `uninstall_dsc_plugin` / 目录删除：写入/删除 `pluginsRoot()`（= dataDir/plugins）。
- `list_dsc_plugins` / `diskPluginBinary` / `listPluginDiskNames`：改为**合并扫描两个根**（dataDir 优先、同名目录以 dataDir 为准），保证 runtime 自带插件仍显示为 loaded/configured，而不是消失或全变 orphan。
- `upgrade_dsc_plugin`：目标目录在写根；若插件当前只存在于 runtime 根，先把整个目录**复制到写根**（保留权限位），再写版本化二进制并触发热重载——否则升级只读目录会失败。

**`boot/assemble.go`**
- `DiscoverFirstLLMPlugin` / `DiscoverFirstAgentPlugin` 增加多目录版本 `DiscoverFirst*In(dirs []string)`：桌面传 `[dataDir/plugins, runtimeDir/plugins]`，`AssembleOptions` 增加 `PluginDirs []string`（为空时仍用原 `PluginsDir`）。
- 新增 `boot.FindPluginBinary(dirs []string, rel string) string`：桌面启动期预检 LLM 二进制用，与 `core.resolvePluginBinary` 同一搜索顺序；`StatBinaryPath` 保留供 TUI/旧调用。

**`core/hot_reload_watch.go`**
- 无需改扫描根：watcher 已按「已加载插件的实际二进制目录」watch（[hot_reload_watch.go](file:///Users/apple/workspace/golang/dsc/core/hot_reload_watch.go#L63-L75)），覆盖层解析到 dataDir 后自动 watch 正确目录；确认 rescan 不受 `pluginsRoot` 影响（当前实现不依赖该根，已核实）。

**测试**（`core/plugin_overlay_test.go` 新增）
- 同名插件同时存在于两个根 → 加载 dataDir 的那一份；仅 runtime 存在 → 正常回退加载。
- `install_dsc_plugin` 落到 dataDir、`uninstall(delete_dir)` 只删 dataDir；runtime 目录不受影响。
- `upgrade_dsc_plugin` 对 runtime-only 插件：先复制到 dataDir 再替换，原 runtime 文件不变。
- `list_dsc_plugins` 合并两源：runtime 插件不显示为 orphan。
- 相对 `binary_path` 经绝对路径拉起（`pluginCmd` 的 `Path` 为绝对路径）。

### 3.2 desktop：数据目录与迁移（新增 `desktop/datadir.go`）

- `resolveDataDir(runtimeDir string) (string, error)`：按 §2.1 顺序；`os.MkdirAll(0o755)`；返回 `core.PClean` 后的路径。
- `migrateLegacyData(runtimeDir, dataDir string, defaultProjectID string) error`：
  - **幂等以 `<dataDir>/.migrated-from-bundle` 为准**：存在则直接返回；`config.yaml` 只用于“首次生成”判断，不得作为迁移完成依据（半迁移时 config 已落盘、标记未写，sessions/memory 会永不补迁）。
  - 复制：`config/config.yaml`、`config/config.*.yaml`、`config/presets/`、`config/config-backups/`（存在才复制）、`sessions/` → `projects/<defaultID>/sessions/`、`memory/`、`attachments/`、`cron/`。
  - 不复制：`temp/`（运行期产物）、`plugins/`（本计划不动插件安装目录）、`dist/`。
  - **目标已存在则跳过、不覆盖**：既保护迁移重试，也避免覆盖用户已改过的 presets/config。
  - **`dataDir == runtimeDir`（`DSC_HOME` 兜底）时进入 legacy 布局：完全不迁移、不搬任何目录**。`config/sessions/memory/attachments/temp/cron` 留在原处，默认项目直接复用这些路径（`SessionDir` 等指向原目录），只生成 `projects.json` 与 `probe-cache.json`；否则会把 TUI 正在使用的 `sessions/` 搬走，历史“消失”。
  - 跨根迁移仍以 marker 为唯一完成依据：`dataDir != runtimeDir` 且 marker 缺失时，即使 `<dataDir>/config/config.yaml` 已由首次启动生成，也要补迁 sessions/memory/attachments/cron。
  - 探测缓存 `probe-cache.json` 属运行期缓存，**不参与迁移**。
  - 失败处理：先复制到 `<dataDir>/.migrating/` 暂存目录，全部成功后再逐子树 rename 落位；中途失败清理暂存目录并返回错误（启动报错，不进入半迁移状态）。
  - 最后写 `.migrated-from-bundle`（内容含来源 runtimeDir 与迁移时间）。
- 本地复制辅助 `copyTreePreserveMode(src,dst)` 放 `desktop/fsutil.go`，用 `core.PWalk` + `OpenFile(..., info.Mode().Perm())`（与 core 的 copyFile 修正保持一致）。
- 测试 `desktop/datadir_test.go`：
  - `DSC_DATA_DIR` 覆盖生效；`DSC_HOME` 未设 `DSC_DATA_DIR` 时 dataDir=DSC_HOME 且进入 legacy 布局。
  - 迁移幂等（第二次不改动 mtime）；迁移后 `config.yaml`、`sessions` 内容一致；标记文件存在。
  - legacy 布局：不产生 `projects/<id>/sessions`，`SessionDir` 仍指 `<dataDir>/sessions`，原有文件未被移动。
  - 迁移失败（只读目标）返回错误而非半成品继续。

**`desktop/start.go` 调整**
- `execDir` 语义保持“运行时目录”（插件 cwd、插件目录、相对 binary_path 均不变）。
- 新增 `dataDir`、`configPath = <dataDir>/config/config.yaml`、`presetsDir = <dataDir>/config/presets`。
- `seedConfigFromExample(runtimeDir, configPath)` 保留（模板仍来自 runtimeDir）。
- 目录型 env 默认值改为按 **项目** 推导（见 3.4），不再在 boot 顶层一次性写死。
- `ManagerConfig` 增加 `SessionDir/CronDir/PresetsDir/ExportDir/WritePluginDir` 赋值。
- LLM 二进制预检改用 `boot.FindPluginBinary([dataDir/plugins, runtimeDir/plugins], rel)`；`core.UpdateMode` 写入 `configPath`（Host 增加 `configPath` 字段）。

### 3.3 desktop：项目注册表（新增 `desktop/projects.go`）

函数清单（全部纯数据 + 文件 I/O，便于测试）：
- `loadRegistry(dataDir string) (*projectRegistry, error)`
- `saveRegistry(dataDir string, reg *projectRegistry) error`（原子写 + .bak）
- `sortProjects([]projectRecord)`
- `canonicalProjectDir(path string) (string, error)`
- `projectKey(path string) string` / `projectID(path string) string`
- `findProject(reg, id) *projectRecord`、`findProjectByPath`
- `ensureDefaultProject(reg, fallbackRoot string) (*projectRecord, bool)`：注册表为空时用 `boot.ResolveWorkspaceRoot(absCwd, cfg.WorkspaceRoot)` 的结果建默认项目，`Pinned=false`，`Name=basename`。
- `selectActiveProject(reg) (*projectRecord, error)`：ActiveID 可用则返回；否则按 `sortProjects` 取第一个 `Available` 并回写 `ActiveID`；全不可用返回错误（调用方进入可操作错误态）。
- `projectDirAvailable(rec) bool`：`os.Stat` 是目录；用于 `ProjectDto.Available` 与启动选择。
- `relocateProjectRecord(reg, id, newPath string) (*projectRecord, error)`：按 canonical path 查重后只更新 `Path`，保留 ID/Name/LastSession；被占用则报错。
- `projectDirs(dataDir, rec) projectPaths`：返回 sessions/memory/attachments/temp/cron 路径（统一在 `desktop/projects.go`，避免多处拼接）。

测试 `desktop/projects_test.go`：
- 字段保真往返（AGENTS §3）：写入后读回逐字段相等，`Version/ActiveID/LastSession` 不丢。
- 原子写：`.bak` 存在；主文件损坏时能从 `.bak` 恢复。
- 去重：同一路径（含 symlink 与大小写差异）只保留一条。
- 排序：pinned → lastOpened → name。
- 删除项目只改注册表，不删磁盘（除非 `deleteData=true`）。
- 路径规范化：`..`、`\\`、尾随 `/` 归一。

### 3.4 desktop：启动装配抽取与项目切换

**`desktop/start.go` 重构**
- 新增
  ```go
  type launchConfig struct {
      runtimeDir string
      dataDir    string
      project    projectRecord
      registry   *projectRegistry
  }
  func (h *Host) launch(lc launchConfig) error
  ```
- `boot()` 变为四段：
  1. `runtimeDir := resolveHomeDir()`；`dataDir := resolveDataDir(runtimeDir)`；
  2. `reg := loadRegistry`；若空 → 用旧逻辑解析默认工作区并 `ensureDefaultProject`；`migrateLegacyData`（跨根才执行，legacy 布局跳过）；
  3. `project := selectActiveProject(reg)`：ActiveID 对应目录存在则用之；否则按排序取第一个 **Available** 项目并回写 ActiveID；全部不可用 → `ready=false`、`initErr=「当前没有可用项目，请在侧栏重新打开或重新定位」`，保留项目列表供 UI 操作；
  4. `h.launch(...)`。
- `launch()` 内部顺序（关键）：
  1. 校验项目目录存在；
  2. 读取 `configPath`（缺失则从 `runtimeDir/config/config.example.yaml` 生成）；
  3. 解析 preset（`dataDir/config/presets`，回退 runtime）；
  4. **设置 `core.WorkspaceRoot = project.Path`**（在创建 Manager 之前）；
  5. 按项目推导并 `os.Setenv`：`DSC_SESSION_DIR/MEMORY_DIR/ATTACHMENT_DIR/TEMP_DIR`（用 `setEnvDefault` 会失效——旧值残留，必须**直接覆盖**，因为同一进程内切换项目；`DSC_SKILLS_DIR` 仍指向 runtimeDir/skills）；
  6. **上下文窗口走缓存**：`resolveContextWindowCached(dataDir, baseURL, configured)`——命中缓存直接返回；首次（无缓存）才同步探测并写缓存；缓存超过 24h 时先用旧值、后台刷新，不阻塞 `launch`（见下方「探测缓存」）；
  7. `NewManager`（`ExecDir=runtimeDir`、`PluginDir=runtimeDir/plugins`、`WritePluginDir=dataDir/plugins`、`SessionDir/CronDir/PresetsDir/ExportDir` 按项目、`EnableHotReload/PTC` 按配置）；
  8. 复用现有流程：`CollectEntries` → 预检 LLM 二进制（`boot.FindPluginBinary([dataDir/plugins, runtimeDir/plugins], rel)`，再做 `core.NormalizeBinaryPath`）→ `AssembleMerged` → `InjectRuntimeEnv(merged, mode, project.Path, ...)` → `LoadFromConfig` → 自愈重试 → `CompactionRoleProblem` → 备份 → `StartHotReloadWatcher/StartCron/Admin` → `EventAgent` → `RegisterUserQuestionProvider` → 绑定会话；
  9. 会话选择：`project.LastSession` 若存在于项目 session 目录则用之，否则 `mgr.DefaultSessionID()`；
  10. 写 Host 字段（`execDir/dataDir/projectID/mgr/agent/sessionID/workspaceRoot/...`）。
- `Host` 增加字段：`dataDir string`、`configPath string`、`projectID string`、`switching bool`、`probe *probeCache`、`switchMu sync.Mutex`。
- `Host.History()` 改用 `mgr.SessionDir()`；`Host.State()` 增加 `Projects`/`ActiveProjectID`/`Switching`。
- `SetMode()` 写配置改用 `h.configPath`。

**探测缓存（新增 `desktop/probe_cache.go`）**
- 文件：`<dataDir>/probe-cache.json`，结构 `{version:1, entries:{<baseURL>: {window, updatedAt}}}`；baseURL 规范化（去尾随 `/`、去空白）作为键；原子写（tmp+rename），读写失败只记日志。
- `resolveContextWindowCached(dataDir, baseURL string, configured int) (window int, source string)`：
  - 无 baseURL → 现有默认逻辑；
  - 缓存命中且未过 24h → 直接用 `window`，`source="cache"`；
  - 缓存命中但已过期 → 先用旧值，`go refreshProbe(...)` 后台更新缓存（下次启动生效，**不中途改当前会话的窗口**）；
  - 无缓存 → 沿用现有 `ProbeContextWindowWithRetry` 同步探测一次，成功写缓存；失败不写，回退默认。
- `refreshProbe` 用 `context.WithTimeout(20s)`，单飞（同一 baseURL 同时只跑一个 goroutine），失败保留旧值。
- 测试 `desktop/probe_cache_test.go`：命中不调用探测函数（注入 fake probe）；过期先用旧值并触发刷新；文件损坏回退为空缓存；原子写后字段保真。

**启动期项目失效与重定位**
- `ProjectDto` 增加 `Available bool`（由 `os.Stat(Path)` 是否为目录实时计算，不落盘）。
- `selectActiveProject(reg)`：ActiveID 可用则用；否则取排序后第一个 Available 并回写 ActiveID；全不可用返回错误态（见 §3.4 `boot()` 第 3 步），不静默删除记录。
- `RelocateProject(id string) (ProjectDto, error)`（新增 Host 方法）：
  1. `mygo.Dialog.Open{Directory:true}` 选新目录（复用 `PickImage` 的写法）；
  2. `canonicalProjectDir` 规范化；若新路径已被其它项目占用 → 报错；
  3. 更新该记录 `Path`，**保留原 ID/Name/LastSession**（`projects/<id>/sessions` 因此不丢）；
  4. 若 `id == ActiveID` → 走 `OpenProject(id)` 重新拉起（从“无可用项目”错误态恢复）；否则只更新注册表并广播。

**`desktop/host.go` 新增导出方法**
```go
func (h *Host) Projects() []ProjectDto
func (h *Host) PickProjectFolder() (string, error)            // mygo.Dialog.Open{Directory:true}
func (h *Host) CreateProject(path string) (ProjectDto, error)  // 去重；不切换
func (h *Host) OpenProject(id string) (ProjectDto, error)      // 切换
func (h *Host) RelocateProject(id string) (ProjectDto, error)  // 重新定位失效项目
func (h *Host) RenameProject(id, name string) error
func (h *Host) SetProjectPinned(id string, pinned bool) error
func (h *Host) RemoveProject(id string, deleteData bool) error
```
- `OpenProject` 语义（忙时拒绝）：
  1. `h.mu` 下取 `busy/switching`；`busy` 返回 `errors.New("当前回合进行中，请先中断再切换项目")`；`switching` 返回“正在切换”。
  2. **后台任务守卫**：`mgr.ListJobs()` 中存在运行中任务、或 `mgr.ListCronJobs()` 有正在执行的任务时，返回明确错误（如“有 N 个后台任务/定时任务正在运行，请先处理或确认中断后再切换项目”）；首期不做自动中断——切换会 `Shutdown` 掉 jobs/cron，静默中断比回合更隐蔽。
  3. 置 `switching=true; ready=false; initErr=""` 并 `emitStateEvent()`（页面进入“切换中”）。
  4. 目标项目 `os.Stat` 校验；失败则恢复 `switching=false` 并返回原状态。
  5. 记录 `prevProject`；调用 `h.relaunch(prev, target)`（内部 `mgr.Shutdown()` → `launch(target)`）。
  6. `launch(target)` 失败：先 `Shutdown` 掉半初始化的 target Manager（`NewManager` 成功但 `LoadFromConfig` 失败时会残留已 spawn 的插件进程），再 `launch(prev)` 回滚；回滚成功则返回「切换失败，已回到原项目」，回滚也失败则 `initErr` 置为“需要重启”、`ready=false`。
  7. 成功：更新注册表 `ActiveID/LastOpenedAt`，`switching=false`，`emitStateEvent()`。
- 新增 `func (h *Host) relaunch(prev, next projectRecord) error`，全程持有 `h.switchMu sync.Mutex`（新增字段）串行化切换。
- 审批授权不跨项目：每次 `launch` 新建 Manager，授权记账天然清零（在计划中明确为验收点）。
- `SwitchSession` 成功后把 `LastSession` 写回注册表（`saveRegistry`，失败只记日志不影响切换）。
- `RemoveProject`：默认只删注册表条目；`deleteData=true` 时 `os.RemoveAll(projectDirs)`，并在 UI 二次确认；不允许删除当前项目（提示先切换）。

**新增测试 `desktop/switch_test.go`（不启动真实 GUI）**
- 抽取 `computeProjectEnv(dataDir, rec) map[string]string` 与 `resolveSessionChoice(...)` 为纯函数并测：
  - 项目 A/B 的 `DSC_SESSION_DIR/MEMORY_DIR/TEMP_DIR/ATTACHMENT_DIR` 互不相同且位于各自项目目录；
  - `LastSession` 失效时回落到 `SessionKeyForProject(path)`；
  - `busy=true` 时 `OpenProject` 返回明确错误（用可注入的 fake relaunch 或直接校验前置守卫）。

### 3.5 项目指令注入（`plugins/dsc-system`）

- 新增 `plugins/dsc-system/project_context.go`：一个常驻 `ContextFn` 贡献者，读取环境：
  - `DSC_PROJECT_ID`、`DSC_PROJECT_NAME`、`DSC_PROJECT_PATH`（由 `InjectRuntimeEnv` 之外的项目 env 注入，见下）；
  - `DSC_PROJECT_GLOBAL_INSTRUCTIONS`（`<dataDir>/AGENTS.md`，可选）。
- 内容（稳定顺序、一次性读取、上限 32 KiB）：
  ```
  ## Active project
  - Name: <name>
  - Root: <path>
  ## Project instructions (AGENTS.md)
  <文件内容，超限截断并标注 truncated>
  ```
- 项目内 `<path>/AGENTS.md` 由该常驻在启动时读取（同样限 32 KiB）；缺失则只输出 Name/Root。
- `boot.InjectRuntimeEnv` 增加参数？**不改**。在 `desktop/launch` 里对 `merged.Plugins` 追加 env：`DSC_PROJECT_ID/NAME/PATH/GLOBAL_INSTRUCTIONS`（`launch` 已有 merged 配置，直接循环写入；TUI 不设置该 env，行为不变）。
- 测试 `plugins/dsc-system/project_context_test.go`：无 env → 空；有 AGENTS.md → 内容出现且顺序稳定；超限截断；`project` 段不会包含未转义的控制字符。

### 3.6 前端（`desktop/index.html`、`desktop/src/main.ts`、`desktop/src/style.css`）

**index.html**
- 把「工作区」区块（第 38-50 行）改为「项目」区块：
  - `#project-switch` 按钮（复用 `card workspace` 样式），内含 `#project-name`、`#project-path`、`#project-caret`；
  - `#project-menu` 浮层容器（默认 `hidden`）。
- 侧栏工具区（第 60-67 行）增加 `<button class="btn tool-btn" type="button" data-panel="projects">项目</button>`。

**main.ts**
- `applySidebar(st)`：
  - 用 `st.projects` 找 `st.activeProjectId` 渲染 `#project-name`（`name`）与 `#project-path`（`path`）；
  - 渲染 `#project-menu`：按后端返回顺序逐项生成，当前项打勾；点击调用 `Dsc.openProject(id)`，失败 `pushToast`；
  - 菜单底部固定「打开文件夹…」→ `Dsc.pickProjectFolder()` → 非空则 `Dsc.createProject(path)` → 成功后 `Dsc.openProject(id)`。
- `openPanelByName` 增加 `case "projects"`。
- 新增 `buildProjectsPanel(body)`：表格行（名称/路径/最近打开/置顶/重命名/移除），操作分别调 `setProjectPinned/renameProject/removeProject`；重命名用 `window.prompt`，移除用 `window.confirm`（删除数据需二次输入确认）。
- **失效项目呈现**：`available=false` 的行打「路径不存在」标记，主操作变为「重新定位…」→ `Dsc.relocateProject(id)`（成功后刷新列表，若为当前项目则等待 `dsc:state` 恢复）；项目切换菜单中失效项置灰不可点。
- `applyState`：新增 `prevProjectID`；当 `st.activeProjectId !== prevProjectID` 时执行与切换会话相同的清理（`clearBlocks()`、重置指标、`loadHistory()`），保证切换项目不会残留上一条 transcript。
- `applyControls`：`st.switching` 时禁用发送/输入并显示「正在切换项目…」。

**style.css**
- 新增 `.project-switch`（按钮化 card + 省略号）、`.project-menu`（绝对定位浮层，最大高度 + 内部滚动）、`.project-menu-item`、`.project-row`（对齐 `.panel-row` 现有样式）。

**绑定**
- Go 方法加完后执行 `bun run generate` 重新生成 `desktop/src/mygo.ts`（不得手改）。

### 3.7 文档

- `desktop/README.md`：
  - 新增「项目」章节：项目模型、切换语义（重建运行时）、数据目录布局、迁移说明、忙时/后台任务拒绝、项目指令注入、失效项目重定位。
  - 更新「内置 DSC 运行时」：运行时只读；用户数据与**用户安装的插件**都在 app data；`DSC_HOME` 为 legacy 布局（复用不迁移）。
  - 环境变量表新增 `DSC_DATA_DIR`；说明探测缓存（`probe-cache.json`）与切换速度。
- 根 `README.md`：目录结构/行为描述中补「桌面端项目、数据目录与插件可写层」一句，避免与实现漂移；明确本版项目指令为“全局 + 项目根”两级简化，未对齐 pigo 路径级链式解析。

---

## 4. 关键决策与理由

1. **切换=重建宿主**：`DSC_WORKSPACE_ROOT` 在 spawn 时注入，热改全局变量对已启动插件无效（AGENTS §8 也禁止用 env 传动态状态；此处 env 是部署配置，重建即重新部署）。
2. **会话按项目目录隔离**：比“全局目录 + 元数据过滤”改动更小（不需要改 session 事件格式），且默认会话 id 已是路径派生；`Manager.SessionDir` 与插件侧 `DSC_SESSION_DIR` 同源。
3. **数据目录外置**：解决签名失效、升级丢数据；`DSC_HOME` 保留为开发/兼容入口。
4. **项目注册表用 JSON 而非 SQLite**：桌面端已有配置文件传统，无数据库依赖；用原子写 + `.bak` 保证安全。pigo 用 SQLite 是其多表模型（组/记忆）使然，DSC 首期不需要。
5. **项目组/多根不做**：沙箱目前是单一 `WorkspaceRoot`，多根需要沙箱改造，列为后续。
6. **项目级 AGENTS.md 进入 system prompt**：作为不可信上下文，限长、标注来源，不参与插件启用/权限决策。
7. **忙时拒绝切换**：与现有 `NewSession/SwitchSession` 行为一致，避免静默中断。
8. **插件目录本期外置（可写覆盖层）**：`runtimeDir/plugins` 只读，`dataDir/plugins` 可写；加载按「dataDir 优先 → runtime 回退」解析相对 `binary_path`，安装/升级/卸载只写 dataDir。这样既解决签名失效与覆盖安装丢插件，又不需要把 400MB 运行时分发目录整体复制一份。
9. **探测缓存不追求“永远最新”**：缓存只用于避免每次切换重跑慢探测；同一地址的窗口变化最多 24h 后刷新，超窗由宿主滑窗兜底。缓存值不得作为沙箱/预算的强约束。
10. **legacy 布局只复用不迁移**：`DSC_HOME` 场景下默认项目沿用根目录的 sessions/memory 等，新增项目才用 `projects/<id>/`；保证桌面端与 TUI 共用目录时互不破坏。
11. **重定位保留 ID**：路径可变、ID 不变，ID 从此只作不透明主键；会话目录以 ID 为键，因此改名/移动后历史仍可恢复。

---

## 5. 实施顺序（每步一个提交，均可独立构建/测试）

> 第 0 步为方案评估后补入的前置修复（见 §8.3）；不做这一步就进入切换能力开发，会留下 admin server 泄漏。

0. **前置：admin server 生命周期**：`StartAdmin` 改为持有 `net.Listener` 并 `Serve`（消除现有探测-重绑竞态）；`Manager` 持有 server/listener，新增 `stopAdmin()` 并纳入 `Shutdown()`；`StartAdmin` 幂等；补「连续切换后端口不漂移、旧端口释放」回归测试（含 `tool-harness-webui` 场景）。
1. **core 路径扩展**：`ManagerConfig.SessionDir/CronDir/PresetsDir/ExportDir` + 测试。
2. **插件目录覆盖层**：`ManagerConfig.WritePluginDir`、`pluginSearchDirs`/`resolvePluginBinary`、`pluginsRoot` 改为写根、install/uninstall/list/upgrade 双根适配、`boot.DiscoverFirst*In`/`FindPluginBinary` + 测试。
3. **desktop 数据目录**：`datadir.go`、`fsutil.go`、legacy 布局判定、跨根迁移（marker + 暂存）、config/presets 路径切换 + 测试。
4. **项目注册表**：`projects.go`（canonical/排序/原子写/Available/selectActiveProject/relocate 纯函数）+ 测试。
5. **探测缓存**：`probe_cache.go` + 测试（命中跳过探测、过期后台刷新、损坏回退）。
6. **启动抽取**：`launch(lc)`、`boot()` 四段化、env 按项目覆盖、`WritePluginDir` 接入 + `computeProjectEnv` 单测。
7. **切换能力**：`relaunch`、`Projects/PickProjectFolder/CreateProject/OpenProject/RelocateProject/RenameProject/SetProjectPinned/RemoveProject`、忙时与后台任务守卫、回滚、`LastSession` 持久化 + 单测。
8. **项目指令**：`plugins/dsc-system/project_context.go` + 测试；`launch` 注入项目 env。
9. **前端**：项目切换器/菜单/管理页（含失效项目重定位）/样式 + `bun run generate`。
10. **文档与全量验证**：README 同步（含插件目录覆盖层、"两级简化指令链"、legacy 布局）；`gofmt -w .`；七端交叉编译。

---

## 6. 验证清单

**单元/集成**
- `go test ./core/...`（主模块，包含新增路径字段、插件覆盖层、admin 生命周期测试）。
- `cd plugins/dsc-system && go test ./...`（项目指令常驻）。
- `cd desktop && go test ./...`（注册表、迁移、legacy 布局、探测缓存、切换纯函数）。
- 字段保真：`projects.json` 往返逐字段断言（AGENTS §3）。
- 插件覆盖层：同名插件 dataDir 优先、runtime 回退、install/uninstall/upgrade 只动 dataDir、`list_dsc_plugins` 合并两源不误报 orphan。
- 探测缓存：命中不调用网络、过期先用旧值并后台刷新、损坏文件回退。
- legacy 布局：`DSC_HOME` 下不迁移、默认项目 `SessionDir` 仍指 `<dataDir>/sessions`。
- 重定位：改名后的项目 `RelocateProject` 保留 ID 与会话；新路径冲突时拒绝。
- 真实进程链路：`desktop` 的注册表、`computeProjectEnv`、`resolveSessionChoice` 等纯函数/文件 I/O 可在 `go test` 中不启动 GUI 直接覆盖；**插件 spawn 链路**（`launch`/`relaunch`）需要完整 runtimeDir，改为在 `core` 侧用真实插件测试 `DSC_SESSION_DIR`/沙箱根随重建生效（参考现有宿主链测试的建法）。

**构建**
- `go build ./...`（主模块与 desktop）；`gofmt -l` 干净。
- `bun run generate && bun run typecheck && bun run build:web`。
- 交叉编译：主模块 `linux/amd64`、`linux/arm64`、`linux/loong64`、`darwin/amd64`、`darwin/arm64`、`windows/amd64`、`freebsd/amd64`（freebsd 带 purego 标志）；desktop 至少 darwin/amd64、windows/amd64、linux/amd64。

**手工 E2E（真机）**
1. 首次启动：旧 bundle 数据被迁移到 app data；应用正常就绪；`projects.json` 出现默认项目。
2. 新建/打开项目 B：切换后侧栏显示 B，工具写文件落在 B（`str_replace_editor`/shell），A 的会话列表在切换后不再出现。
3. 回合进行中点切换：收到明确拒绝，回合不中断。
4. 切回 A：会话列表与上次会话恢复；记忆/附件目录各归其位。
5. 重启应用：恢复到上次项目与上次会话。
6. 移除项目：只从列表消失；勾选删除数据后才删除目录。
7. 项目内放 `AGENTS.md`：切换后模型回复体现项目指令（system prompt 含 Active project 段）。
8. 安装包重装：app data 中项目与配置保留。
9. 启用 `tool-harness-webui`（`requires dsc/admin`）后连续切换 3 次：admin 端口不漂移、旧端口不再监听、旧 SSE 订阅收不到新项目事件。
10. 有运行中的后台任务或定时任务时切换项目：得到明确拒绝（不静默中断）。
11. 第二次及以后切换项目：命中探测缓存，切换在数秒内完成（不再等上下文窗口探测）。
12. 在桌面端安装/升级一个插件：文件落到 app data 的 `plugins/`，应用签名不再被改动；重装 dmg 后插件仍在。
13. 把项目文件夹改名后启动：项目显示「路径不存在」，重新定位后会话与上次会话恢复。
14. `DSC_HOME` 模式下启动桌面端：TUI 原有 `sessions/` 未被移动，桌面端能看到同一批会话。

---

## 7. 风险与回滚

- **迁移失败**：启动直接报错并给出源/目标路径，不进入半迁移状态；用户可设置 `DSC_DATA_DIR` 指定可写目录。**幂等判定须以 `.migrated-from-bundle` 为准，不能用 `config.yaml` 存在性**（半迁移时 config 已落盘、标记未写，会导致 sessions/memory 永不补迁），见 §8.4。
- **admin server 泄漏**：`Shutdown()` 当前不停止 admin HTTP server，切换项目会泄漏 server 与端口（端口自增到 10000…），旧 server 路由闭包仍捕获已 shutdown 的 Manager。列为第 0 步前置修复，见 §8.3。
- **切换回滚**：目标项目启动失败时回滚旧项目；回滚失败则进入 `ready=false` 并提示重启，禁止继续操作。`relaunch` 须先 `Shutdown` 掉半初始化的 target Manager 再重建 prev，避免插件进程泄漏（见 §8.4）。
- **审批泄漏**：每次 `launch` 新建 Manager，范围授权记账清零（验收项）。
- **前缀缓存**：项目上下文只在启动时读取一次，项目内稳定；切换项目本来就会重建会话视图，前缀变化可接受。
- **路径守卫**：新增代码一律 `core.P*` / 两行反斜杆替换，不引入 `filepath.*`/`ToSlash`（`core/filepath_guard_test.go` 守护）。
- **全局变量**：`core.WorkspaceRoot` 仍是包级变量；本次只在 `launch` 的串行化路径内修改（`switchMu` + `mgr.Shutdown` 之后），不做并发热切。
- **探测缓存的新鲜度**：换 `base_url` 会因缓存键不同自然失效；同一地址窗口变化最多 24h 后才刷新（期间可能用旧值，超窗由宿主滑窗兜底），可接受；不可把缓存值当作强约束。
- **legacy 布局是混合语义**：默认项目复用根目录、后续新项目用 `projects/<id>/`，README 必须写清，避免用户误以为所有项目都隔离在 `projects/` 下。
- **插件覆盖层**：runtime 根始终只读；升级 runtime-only 插件先复制到 dataDir（大插件有一次拷贝成本）；`list_dsc_plugins` 必须明确同名以 dataDir 为准，否则会出现“列表里两个同名插件”。
- **项目 ID 不再等于路径哈希**：重定位后保留旧 ID，后续任何代码不得再用 `ID == hash(Path)` 的假设（只用 ID 做目录键与引用）。

---

## 8. 方案评估结论与修订项

> 本节为对前述方案的逐条核实结论：核对了方案引用的 DSC 源码与 `pigo-desktop` 真实实现，确认可推进，同时列出动工前必须补的遗漏。结论按"已核实属实 → 高危遗漏 → 需补实 → 设计优点 → 修订后的实施顺序"组织。

### 8.1 总体评价

**结论：方案可推进，但须先完成第 0 步前置修复，并把三处补实项并入对应步骤。**

| 维度 | 评价 | 说明 |
|---|---|---|
| 现状分析准确性 | 高 | 引用的行号、函数、env 注入链路逐条核实属实 |
| 架构决策合理性 | 高 | "切换=重建宿主"判断正确；重构范围克制 |
| pigo 借鉴忠实度 | 中 | 数据模型抓得准，指令链大幅简化却被写成"借鉴" |
| 风险覆盖 | 中 | 漏了 admin server 泄漏这类运行时隐患 |
| 可落地性 | 高 | 分步提交清晰，测试与真机 E2E 齐全 |

### 8.2 已核实属实的引用（可放心依赖）

方案 §1.3、§3.1、§3.2 的关键引用全部命中真实代码：

| 方案引用 | 核实位置 | 结论 |
|---|---|---|
| `SessionKeyForProject` | `session/store.go:53`（另有 `sdk/session.go:38` 转发同一实现） | 属实，两处一致 |
| `Manager.DefaultSessionID()` | `core/manager.go:1628` | 属实 |
| `Manager.sessionDir()` / `presetsDir()` | `core/manager.go:1463` / `3085` | 属实（方案写的 1461-1470 / 3086-3088 为函数体范围） |
| `StartCron` | `core/cron.go:22` | 属实 |
| `InjectRuntimeEnv` 注入 `DSC_WORKSPACE_ROOT` | `boot/assemble.go:290` / `303` | 属实，**这是"切换必须重建插件进程"的证据**：env 在 spawn 时快照，热改全局无效 |
| `ResolveWorkspaceRoot` | `boot/boot.go` | 属实 |
| `UpdateMode(mode, configPath)` | `core/config.go:142` | 属实，签名已含 configPath，§3.2 的"Host 增加 configPath 字段"可行 |
| `setEnvDefault` 仅在空时设置 | `desktop/start.go:180` | 属实，故 §3.4「同一进程切换必须直接覆盖、不能用 setEnvDefault」的判断正确 |
| 启动自愈重启配方 | `desktop/start.go:376-424`（含 `LatestGoodBackup`/`RestoreGoodFile`/`AssemblePluginSet` 重建） | 属实，可作 `launch()` 抽取骨架 |
| pigo `ProjectRecord` 六字段 | `pigo-desktop/desktop/crates/host-core/src/db/model.rs:5-12` | 属实；pigo 的 `id` 是 i64 自增，本方案改用 sha256 字符串 id 是合理适配（不用 SQLite） |

### 8.3 高危遗漏：admin server 未纳入 Shutdown

**证据链**：

- `core/admin.go:39` 的 `StartAdmin` 用 `go func(){ e.Server.ListenAndServe() }()` 启动 HTTP server；Manager **不持有 server 引用，也没有 Stop 接口**（全仓只有 `adminEngine()` 与 `StartAdmin` 两处引用）。
- `core/manager.go:1307` 的 `Shutdown()` 停了 `StopHotReloadWatcher`、`stopCronLocked`、所有插件 client 与 LSP client，**没有停 admin server**。
- `desktop/start.go:448-451`：admin 默认在 `DSC_ADMIN_ADDR` 显式配置、或有插件要求 `dsc/admin` 能力时启动（默认端口 `127.0.0.1:9999`）；`listenAdminWithRetry` 在端口冲突时自增重试（9999→10000…）。
- 本方案 §3.4 `launch()` 复用现有流程，每次都会 `StartAdmin`；`relaunch` 是 `mgr.Shutdown()` → `launch(target)`。

**后果**：每切换一次项目，泄漏一个 HTTP server 并占用一个新端口；旧 server 的路由闭包（`m.adminEngine()` 里 `m.handleXxx`）仍捕获**已 Shutdown 的旧 Manager**，SSE 订阅、`/plugins/list`、`/plugins/load` 会打到僵尸实例，状态错乱且端口漂移——`tool-agentic-bench` 等依赖 admin API 的工具会连错端口。

**修复（第 0 步）**：

1. `StartAdmin` 不再“探测端口后 close、再交 `ListenAndServe` 重新绑定”（现有 `listenAdminWithRetry` 的竞态窗口，[admin.go](file:///Users/apple/workspace/golang/dsc/core/admin.go#L140-L153)）：把探测成功的 `net.Listener` 留住，直接 `e.Server.Serve(listener)`，避免二次 bind。
2. `Manager` 持有 `adminSrv *http.Server` 与 `adminLn net.Listener`；新增 `stopAdmin()`（`Shutdown(ctx)` + `ln.Close()`），并在 `Shutdown()` 开头调用。
3. `StartAdmin` 幂等：已有 admin 实例时先 `stopAdmin()` 再启动（或直接返回原地址），避免重复启动堆积。
4. 回归测试：连续 `launch` 两/三次后 admin 端口不漂移、旧端口不再监听、旧 server 已关闭；必须覆盖启用 `tool-harness-webui`（`requires dsc/admin`）的场景。

### 8.4 需补实的三项

| # | 问题 | 精确修订 |
|---|---|---|
| 1 | **迁移半途失败会漏迁**：§3.2 以 `<dataDir>/config/config.yaml` 存在判幂等并"直接返回"。但迁移顺序是 config 在前、sessions 在后；若中途失败，config 已落盘、`.migrated-from-bundle` 未写，下次启动直接返回，sessions/memory 永不补迁，标记也永远缺失 | 幂等判定改用 `.migrated-from-bundle` 存在性；`config.yaml` 只作为"首次生成"依据，不作为迁移完成依据。失败时清理由本次迁移已复制的内容，或改为"复制到临时目录 → 全部成功后再原子落位 + 写标记"，保证 §7「不进入半迁移状态」真正成立 |
| 2 | **pigo 指令链被过度简化却称"借鉴"**：pigo ADR-0037（`pigo-desktop/desktop/docs/adr/0037-project-instruction-chain.md`）实际是候选顺序 `AGENTS.override.md` → `AGENTS.md` → `CLAUDE.md` → `.claude/CLAUDE.md`、全局 `~/.pi/agent/AGENTS.md` 优先、root→target 目录链式拼接、路径级按需解析（sidecar proxy）、32 KiB 上限、每个来源标注；另有 ADR-0044 的 session-bound preflight。本方案 §3.5 只做全局 + 项目根两级、一次性读取 | 裁剪本身合理（首期够用，且 §4.6 已把项目 AGENTS.md 定义为不可信上下文、限长、不参与权限决策），但 §1.4 与 §3.7 文档须明说"**首期为两级简化版，未对齐 pigo 的路径级链式解析与按需 preflight**"，避免读者误判能力边界；pigo 的链式解析列为后续项 |
| 3 | **验证清单表述自相矛盾**：原 §6 说"desktop 无 GUI 测试难以覆盖插件 spawn"，但 §3.4 已明确 `switch_test.go` 不启动真实 GUI 测纯函数 | 已按 §6 现状修订：`desktop` 的注册表/`computeProjectEnv`/`resolveSessionChoice` 等纯函数与文件 I/O 可在 `go test` 直接覆盖；仅"插件 spawn 链路"（`launch`/`relaunch`，需要完整 runtimeDir）改在 `core` 侧用真实插件测试 |

另有一处实现细节需在 §3.4 `relaunch` 中写清：`launch(target)` 失败回滚前，必须先 `Shutdown` 掉**半初始化的 target Manager**（`NewManager` 已成功但 `LoadFromConfig` 失败时会残留已 spawn 的插件进程），再重建 prev，否则回滚路径本身会泄漏插件进程。

### 8.5 设计优点（保留，不要退化）

- **忙时拒绝切换**与现有 `NewSession`/`SwitchSession` 语义一致；切换失败回滚到 prev 的策略考虑周全。
- 主动对齐 `AGENTS.md` 红线：字段保真往返测试（§2.4/§3.3，第 3 条）、`sortProjects` 唯一排序点（§2.4，第 6 条前缀缓存确定性）、`core.P*` + 两行反斜杆替换（§7，路径守卫）、公共辅助抽取为 `projectDirs`/`computeProjectEnv`/`copyTreePreserveMode`（第 2 条）。
- `DSC_HOME` 兜底（§2.1）保留开发/TUI 习惯，避免开发运行也被迁到 app data；考虑细致。
- 范围克制：首期不做项目组/多根；插件安装目录本轮已从“不碰”调整为“可写覆盖层”（见 §9），但 runtime 根仍保持只读。

### 8.6 修订后的实施顺序

以第一轮的 8 步为基线（第二轮追加插件覆盖层、探测缓存、legacy 复用、失效重定位后，实施顺序以更新后的 §5 为准）：

| 步骤 | 相对原方案的调整 |
|---|---|
| **0（新增）** | admin server 生命周期修复（§8.3），独立提交 |
| 1 | 不变 |
| 2 | 迁移幂等判定改为以 `.migrated-from-bundle` 为准（§8.4-1） |
| 3、4 | 不变 |
| 5 | `relaunch` 回滚前先清理半初始化 target Manager（§8.4 末段） |
| 6 | 文档明确"两级简化版指令链"（§8.4-2） |
| 7 | 不变 |
| 8 | README 同步"未对齐 pigo 路径级指令链"；`gofmt -w .` |

**新增验收项**（并入 §6）：

- 连续切换项目 3 次后，admin 端口不漂移、无僵尸 server；旧项目的 SSE 订阅不会收到新项目事件（覆盖 `tool-harness-webui` / `requires dsc/admin` 场景）。
- 模拟迁移中途失败（在 sessions 复制阶段注入错误）后重启，能自动补迁 sessions/memory 且 `.migrated-from-bundle` 最终写入；`dataDir == runtimeDir` 时不会自拷 config 目录。
- 模拟 `launch(target)` 在 `LoadFromConfig` 失败，回滚到 prev 后无残留插件进程。
- 有运行中的后台任务/定时任务时切换项目被明确拒绝，任务不被打断。

### 8.7 结论

方案对现状的判断、契约扩展方式与分步提交顺序都站得住，核心架构决策（切换=重建宿主）有源码证据支撑，**建议按修订后的顺序推进**；动工前先把第 0 步（admin server 生命周期）与迁移幂等判定这两处修掉，否则切换能力一落地就会引入难以复现的运行时状态错乱。

---

## 9. 第二轮修订记录（本期追加范围）

本节记录在 §8 评估之后、与用户确认追加的四项能力，均纳入本期实现；实施顺序以 §5（10 步）为准。

1. **上下文窗口探测缓存**（§3.4「探测缓存」）
   动机：每次切换项目都会重跑 `ProbeContextWindowWithRetry`，端点不可达时本机实测约 90 秒，切换体验不可接受。
   做法：`probe-cache.json` 按 `base_url` 键缓存窗口值；命中直接用，首次才同步探测；过期先用旧值并后台刷新；切换不再阻塞等待探测。
2. **`DSC_HOME` legacy 布局：复用不搬**（§2.1、§3.2）
   动机：原方案在同根场景把 `sessions/` 搬进 `projects/<id>/`，会让共用该目录的 TUI 历史“消失”。
   做法：legacy 布局完全不迁移，默认项目复用根下原目录；只有 bundle → app data 的跨根场景才迁移（marker + 暂存 + 跳过已存在）。
3. **失效项目与重定位**（§2.3 `Available`、§3.3、§3.4）
   动机：项目 ID 由路径派生，目录改名/移动后启动行为未定义，旧会话会成为孤儿。
   做法：`Available` 实时判定；启动时 ActiveID 失效自动选第一个可用项目；全不可用进入可操作错误态；`RelocateProject` 选新目录、保留原 ID 与会话、路径冲突拒绝。
4. **插件目录可写覆盖层（本期做）**（§3.1b、§4.8、§5 步骤 2）
   动机：插件安装/升级仍写 bundle 会破坏签名、覆盖安装丢失，抵消数据目录外置的收益。
   做法：`runtimeDir/plugins` 只读、`dataDir/plugins` 可写；相对 `binary_path` 按「dataDir 优先 → runtime 回退」解析；install/uninstall/upgrade 只写 dataDir（runtime-only 插件升级先复制）；`list_dsc_plugins` 双源合并；发现机制与 LLM 预检走同一搜索顺序。

对应验收项已并入 §6（第 9-14 条）与 §8.6 新增验收；风险与已知边界见 §7 末段。

---

## 10. 实现复核（切换项目丢上下文后的补正）

真机操作「项目 B → 切回 A」暴露出三处与计划不一致或计划未覆盖的问题，均已修复：

1. **会话恢复与 `history_injection=-1` 的冲突（计划未覆盖）**
   `-1` 的语义是「不注入从存档恢复的历史」，而切换项目必须重建插件进程，历史只能从
   存档恢复——沿用 `-1` 会让刚聊完的对话对模型完全消失（会话文件仍在，页面能回放，
   但模型看不到）。现按「切换 = 继续会话」处理：切换到目标项目时把负值按 `0`（不限制）
   注入，`N>0` 的显式条数限制保留；**冷启动仍遵守 `-1`**。会话内 `/settings history off`
   写入的 `history/limit` 事件仍优先（那是会话内的显式选择）。
2. **迁移顺序与计划不一致**
   计划要求「先迁移、再由模板补缺」（§3.2/§3.4 第 2 步），实现曾先 `seedDataConfig`
   生成 `config.yaml`，迁移因「目标已存在」跳过，旧 bundle 的用户配置永远迁不过来。
   已改为：注册表/默认项目 → 跨根迁移 → 模板补缺。
3. **项目目录未建全**
   计划 §2.2 要求每个项目有 `sessions/memory/attachments/temp/cron`，实现只建了
   `sessions/temp`；记忆与附件插件在目录不存在时读到空数据（表现为「记忆全丢」）。
   已改为五个目录 + 全局 `exports/` 一起建。

顺带修正的两处：

- **默认项目根**：访达启动的 GUI 进程 cwd 常为文件系统根，原先会生成一个 `/` 项目
  （沙箱边界也落到整盘）。现回退用户主目录；已存在的 `/` 项目不追溯删除。
- **恢复会话的用量读数**：切换后 `ContextTokens` 从 0 开始，页面显示 `0 / 窗口`，
  与「记忆丢失」的观感叠加。现从会话账本取上次请求的 prompt 用量预置。

仍与计划/理想存在差距，明确记录：

- 项目指令仍是「全局 + 项目根」两级，未对齐 pigo 的路径级链式解析（§8.4-2 已声明）。
- `computeProjectEnv` / `resolveSessionChoice` 未抽成计划里点名的独立纯函数，行为由
  `projectPathsFor` 与 launch 内联覆盖，`desktop/*_test.go` 已覆盖等价路径。
- 升级前写在旧 bundle 里的会话/记忆没有可迁移来源（覆盖安装会替换整个 `.app`），
  这部分数据无法由本项目恢复。


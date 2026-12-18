# DSC 桌面版（desktop）

以 [mygo](https://github.com/egoist/mygo) 承载的原生窗口桌面界面，功能对齐 DSC TUI：宿主侧直接复用仓库根模块的 `boot`、`core`、`session`、`jobs`、`cron` 与 `userquestions`，模型、工具、插件管理、会话与持久化逻辑全部沿用 TUI 的既有实现，桌面前端只负责呈现与交互。

## 目录结构

```
desktop/
├── main.go            mygo 窗口启动、生命周期钩子
├── start.go           与根入口一致的装配流程（定位内置运行时、配置、预设、插件、上下文窗口；冷启动配置自愈）
├── host.go            Host 结构、状态快照、事件发射、会话切换、提问桥
├── turn.go            Send 回合（流式帧转发、用量计量、@ 引用、后台任务唤醒）
├── slash.go           斜杆命令分发与文本输出（对齐 TUI 文案）
├── admin.go           管理面结构化 RPC（后台任务、定时任务、技能、配置档）
├── plugin_admin.go    /plugin 子命令参数解析与结果渲染（经 ExecuteTool 走插件）
├── types.go           对前端暴露的传输 DTO
├── mygo.config.ts     mygo 工程配置（绑定生成、前端构建、打包）
├── scripts/
│   └── prepare-runtime.mjs  调用仓库 builder 生成完整 DSC 并镜像进 desktop 资源目录
├── resources/         图标与构建期生成的指定平台运行时（resources/<platform>/dsc-runtime/，已忽略）
├── index.html         页面骨架
└── src/
    ├── main.ts        页面逻辑（事件订阅、流式渲染、面板、斜杆补全、发送、主题切换）
    ├── markdown.ts    Markdown 与 LaTeX 公式渲染（移植自 seppia-kvmem WEB UI，KaTeX，含流式增量渲染）
    ├── style.css      设计系统（seppia 风格暖黑/骨白/朱砂红、深/浅主题变量与布局样式）
    └── mygo.ts        mygo generate 生成的绑定（勿手改）
```

## 内置 DSC 运行时

桌面版不再依赖外部 DSC 运行目录：构建时先由 `scripts/prepare-runtime.mjs` 调用仓库根的 builder（`builder/builder.exe`，缺失或过期时自动 `go build`）打包当前平台，产出 `dist/dsc-for-<platform>/`（含 `dsc.exe`、`plugins/`、`config/`、`skills/` 等完整发布目录），再整份镜像到 `desktop/resources/<platform>/dsc-runtime/`。随后 `mygo build` 会把该目录作为资源复制到桌面可执行文件旁（`build/<platform>/dsc-runtime/`）并打进 Windows 安装包，因此只要构建成功，桌面版启动时运行时一定在。

启动时宿主按以下顺序解析运行目录：

1. 环境变量 `DSC_HOME`（显式覆盖，不再探测）；
2. 内置运行时：可执行文件旁的 `dsc-runtime/`（打包产物；开发期 `mygo dev` 也会把它同步到 `.mygo/dev/<platform>/dsc-runtime/`）；macOS 的 `.app` 里可执行文件位于 `Contents/MacOS`、资源位于 `Contents/Resources`，因此同时探测 `Contents/Resources/dsc-runtime/`；
3. 可执行文件所在目录本身（旧布局：宿主直接放在 DSC 运行目录内）；
4. 当前工作目录及其 `dsc-runtime/`；
5. 从可执行文件目录 / 当前目录向上若干级的 `dsc-runtime/`、仓库 `dist/dsc-for-<platform>/` 与祖先目录本身。

按上述顺序取第一个同时含 `plugins/` 与 `config/config.yaml`（或首启模板 `config/config.example.yaml`）的候选目录；内置 `dsc-runtime/` 始终最优先，不会因尚未生成 `config.yaml` 而退化到外部目录。首次启动自动用 `config.example.yaml` 生成 `config.yaml`，因此新装后直接打开即可进入就绪状态。只有内置运行时本身缺失或损坏（例如被误删、构建残缺）时才会在页面显示错误，此时重新构建（`bun run build`）或重新安装即可。

**运行时只读、用户数据外置**：`dsc-runtime/` 只当作只读模板（`plugins/`、`skills/`、`config/config.example.yaml` 与 `presets/`）。可写数据放在系统 app data 目录：

| 平台 | 数据目录 |
| --- | --- |
| macOS | `~/Library/Application Support/DSC-Desktop` |
| Windows | `%APPDATA%\DSC-Desktop`（缺失时 `%LOCALAPPDATA%`） |
| Linux/BSD | `$XDG_DATA_HOME/dsc-desktop`，否则 `~/.local/share/dsc-desktop` |

数据目录布局：`config/`（config.yaml、presets、自愈备份）、`projects.json`（项目注册表）、`projects/<项目ID>/`（该项目的 sessions/memory/attachments/temp/cron）、`plugins/`（用户安装/升级的插件）、`exports/`、`probe-cache.json`（上下文窗口探测缓存）。首次启动会把旧版本写在 bundle 内的 config/sessions 等数据迁移过来（**先迁移、再用模板补缺**，避免模板先占住 `config.yaml` 导致用户配置迁不过来），完成依据是 `.migrated-from-bundle` 标记；迁移不覆盖已存在的文件。设置 `DSC_HOME` 但未设置 `DSC_DATA_DIR` 时进入 **legacy 布局**：不迁移、默认项目直接复用 `DSC_HOME` 下的原目录，保证与 TUI 共用时数据不被搬走。

插件目录是可写覆盖层：加载时按「数据目录 `plugins/` 优先 → 随包 `plugins/` 回退」解析，`install_dsc_plugin`/`upgrade_dsc_plugin`/`uninstall_dsc_plugin` 只写数据目录；升级随包自带的插件时会先复制到数据目录再替换，随包目录保持不变。因此安装插件不再破坏 `.app` 签名，覆盖安装也不会丢插件。

## 项目

桌面端以「项目」为工作单元：项目 = 一个工作区根目录 + 展示名 + 置顶/最近打开 + 上次会话。侧栏顶部是项目切换器，管理面板可切换、置顶、重命名、移除与重新定位。

- **切换 = 重建宿主运行时**：`DSC_WORKSPACE_ROOT` 等环境变量在插件 spawn 时快照，因此切换项目会先停止旧的插件子进程，再按新项目重新装配（工作区根、会话/记忆/附件/临时/定时目录、沙箱边界都随之切换）。回合进行中或后台/定时任务运行时拒绝切换，避免静默中断。
- **切换失败不改配置**：`config/config.yaml` 是全局用户资产，项目切换只重建运行时。目标项目的插件加载失败时切换整体回滚到原项目并显示原因，配置文件一字不动；「配置自愈」（把无法解析的配置还原成最近正常备份）只发生在冷启动，且只在配置解析失败时触发——插件自身启动失败不属配置损坏，不会被回退成旧配置。
- **切换视为「继续会话」**：切换必然重建插件进程，历史只能从会话存档恢复。因此 `history_injection` 的负值（= 不注入恢复历史）**只在冷启动生效**，切换项目时按 0（不限制）处理，切回旧项目后模型能看到上次的完整对话；`N > 0` 的显式条数限制仍然保留。会话文件本身不受该设置影响，页面始终能回放完整历史。
- **项目目录一次建全**：`sessions`、`memory`、`attachments`、`temp`、`cron` 在装配时全部创建，避免记忆/附件插件因目录不存在而读到空数据。
- **两阶段与回滚**：切换前先校验目标目录并按目标配置装配；提交阶段失败会用原项目重新拉起。回滚也失败时进入“需要重启”错误态。
- **项目级隔离**：会话按 `projects/<ID>/sessions` 隔离（默认会话 id 仍由项目路径派生）；记忆、附件、临时目录、定时任务同样按项目分开；审批授权记账随新 Manager 清零，不跨项目继承。
- **失效与重定位**：项目目录被改名/移动后，启动时会自动回落到第一个可用项目；失效项目在列表中标「路径不存在」，可用「重新定位」换到新目录（保留项目 ID 与历史会话）。
- **项目指令**：项目根的 `AGENTS.md` 与数据目录下的全局 `AGENTS.md` 会作为 `Active project` 片段进入 system prompt（限 32 KiB、标注截断、作为不可信上下文）。本版为「全局 + 项目根」两级简化版，**未对齐 pigo 的路径级链式解析**（`AGENTS.override.md`、`CLAUDE.md`、子目录按需解析等）。
- **上下文窗口探测缓存**：首次探测成功后写入 `probe-cache.json`（按 `base_url`）；之后切换项目直接命中缓存，过期条目先用旧值再后台刷新，不再每次重建都等慢探测。

### 窗口空白 / 全黑时

页面经 WebView2 渲染。若窗口只有背景色而无内容，先用 `DSC_LOG=stderr`（或指向文件）并设置 `WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS="--enable-logging --v=1 --log-file=<路径>"` 查看 Chromium 日志：如果反复出现 `GPU process exited unexpectedly` / `GPU process isn't usable`，说明当前环境无法拉起 WebView2 的 GPU 子进程（部分虚拟机、受限会话或被安全软件拦截时会出现）。可先以 `WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS="--no-sandbox --disable-gpu-sandbox"` 启动验证页面是否正常；该参数会关闭 Chromium 的进程沙箱，仅建议在排查或受信任的受限环境中临时使用，不要作为常规配置。若日志显示的是页面加载失败（`failed to load ...`），说明桌面端页面资源异常，请重新执行 `bun run build`。

## 环境变量

除根项目既有变量（provider 密钥、`DSC_*` 系列）外，桌面宿主自身读取或提供默认值的有：

| 变量 | 说明 |
| --- | --- |
| `DSC_HOME` | 显式指定 DSC 运行目录（默认使用随包内置的 `dsc-runtime/`）；未设 `DSC_DATA_DIR` 时数据目录也用它（legacy 布局，不迁移） |
| `DSC_DATA_DIR` | 显式指定可写数据目录（默认见上表平台路径） |
| `DSC_LOG` | 空＝静默（GUI 无终端）；`1`/`true`/`stderr` 输出到标准错误；其余值视为日志文件路径（追加写） |
| `DSC_LOG_LEVEL` | `debug` / `info`（默认）/ `warn` / `error` |
| `DSC_HISTORY_INJECTION` | 未显式设置时由配置的恢复历史条数写入（`0` 不注入，`-1` 不限制，正整数为条数） |
| `PLUGIN_BROKER_CONN_TIMEOUT` | 未设置时默认 `5m` |
| `DSC_ADMIN_ADDR` | 指定后开启管理面监听地址 |
| `DSC_NO_ADMIN` | 为 `1`/`true` 时不自动开启管理面 |

目录型变量的默认值（按**当前项目**推导，已设置时不覆盖）：`DSC_ATTACHMENT_DIR`、`DSC_TEMP_DIR`、`DSC_SESSION_DIR`、`DSC_MEMORY_DIR`；`DSC_SKILLS_DIR` 仍指向运行时的 `skills/`。

## 开发与构建

```bash
cd desktop
bun install            # 安装前端依赖
bun run generate       # 由 Go 侧绑定重新生成 src/mygo.ts（改动导出方法、DTO 或事件后必须执行）
bun run typecheck      # tsc --noEmit
bun run build:web      # tsc --noEmit && vite build → dist/
bun run runtime        # 调 builder 生成完整 DSC 并镜像到 resources/<platform>/dsc-runtime/
bun run dev            # 开发窗口（缺失内置运行时则先构建，再 mygo dev + vite 热更新）
bun run build          # 先运行 runtime，再 mygo build，产物位于 build/<platform>/
go build ./...         # 仅编译 Go 宿主（不含前端资源，直接运行会显示 "No frontend"；请用 bun run build 或 bun run dev）
```

`bun run build` 的产物 `build/<platform>/` 自包含：`DSC-Desktop.exe`、`dsc-runtime/`（`dsc.exe` + 插件 + 配置模板等）与 Windows 安装包 `dsc-desktop-setup-<version>-<arch>.exe`。直接双击运行或分发安装包都无需再另外准备 DSC 运行目录。打包前若改动了 Go 侧的导出方法签名、DTO 字段或事件负载，先执行 `bun run generate`，否则 `src/mygo.ts` 与宿主接口不一致。

## 功能对照

### 界面布局

- 视觉沿用 `seppia-kvmem` 的 WEB UI 设计语言：暖黑 / 骨白 + 朱砂红点缀的 oklch 色阶、Host Grotesk + Martian Mono 字体栈（离线时回退系统中文字体）、细边框小圆角、点阵品牌标记与上下文用量条；默认跟随系统深 / 浅主题，顶栏右侧按钮可手动切换并记住选择。窄于 1024px 时侧栏改为抽屉（带遮罩）。
- 左侧栏：品牌、新建会话、工作区名称与路径、模式下拉（minimal / standard / creation / ptc）、会话列表（当前高亮，悬停可删除）、六个管理面板入口（技能 / 插件 / 定时任务 / 后台任务 / 配置档 / 帮助）、状态卡（状态灯 / 就绪状态、上下文用量条、当前模型名）。
- 右侧主区：空态时居中显示品牌标记、标题与输入框，产生消息后自动滚动到底部（用户上滚时暂停跟随）；顶部显示会话标题、plan / 运行中角标、回合指标与主题切换按钮。
- 输入区：斜杆命令补全浮层（上下方向键切换时会自动滚动保持选中项可见）、多行自动增高输入框、沙箱策略下拉（read-only / workspace-write / full-access）、审批策略下拉（ask / never）、plan 开关、思考强度下拉（默认 / 关闭 / 极低 / 低 / 中 / 高 / 最高）、停止 / 发送按钮。模型名只在左侧状态卡显示，不在输入区重复。

### 思考强度

输入区右侧的「思考强度」下拉对应活动 LLM 插件的 `DSC_REASONING_EFFORT`（`none/minimal/low/medium/high/max`，`默认` 即删除该键、退回插件默认行为）。选择后宿主把新值写回 `config.yaml` 中该插件条目的 `env`（保留其余内容与注释），并热重载该 LLM 插件使其即时生效；热重载失败时回滚配置并保留旧进程继续服务。回合运行期间禁用该下拉（避免打断当前请求）。

### 斜杆命令

与 TUI 同一套语义与提示文案（页面在本地拦截 `/clear`、`/quit`、`/exit`）。支持的命令：

```text
/help
/clear
/skills
/sessions
/session <id|new|delete <id>|default>
/mode <name>
/export
/plan [on|off]
/config [list|<name>]
/plugins
/plugin <list|install|remove|upgrade|load|unload|help>
/crons
/cron list|add [--notify] <cron> <prompt>|remove <id>|notify <id> on|off|on <id>|off <id>
/jobs [list|output <id>|kill <id> [reason]]
/sandbox <read-only|workspace-write|full-access>
/approval <ask|never>
/settings history <N|off|unlimited>
/quit
/exit
```

插件声明的自定义命令同样可用：`HasCommand` 命中后经 `RunCommand` 以 20 秒超时执行。

`/plugin` 的权限授予与 TUI 一致：先 `WithUserGrant` 再 `WithApprovalPolicy("never")`，超时 120 秒。`/config <name>` 切换配置档后返回备份路径并提示重启；宿主不热加载配置。

### 回合与流式呈现

- 文本按增量渲染：流式期间逐帧做 Markdown 排版（未闭合的代码围栏直接写入 `<pre>` 流式追加，尾部未确定部分轻量重排），结束后整体重排一次；支持标题、粗斜体、删除线、行内代码、链接、引用、表格、列表、围栏代码（语法高亮与一键复制）以及 KaTeX 公式（`$$…$$`、`\[…\]`、`\(…\)` 与行内 `$…$`，`$5` 之类金额不会误判）。输出一律先转义再拼装，不注入原始 HTML；公式字体随构建打包，离线可用。
- 思考内容折叠在可展开块中；长工具结果折叠并支持「显示全部 / 收起」。
- 工具调用与结果配成卡片：调用中、成功、失败（结果为 `error` 或尾部 `[exit_code: N]` 非零）三种状态。
- `todo` 帧渲染为待办面板，全部完成时自动隐藏。
- 顶栏指标显示回合 / 步数、每秒词元、初速、缓存命中率；侧栏显示上下文用量，超过 70% 标黄、90% 标红。
- `system` 帧以系统块呈现；后台任务与定时任务的完成通知以通知块加浮层提示呈现，唤醒新回合时显示唤醒提示。

### 提问与审批

宿主注册 `userquestions` provider，插件发起的审批、计划评审与用户提问弹出模态层：单选题渲染为选项按钮，多选题渲染为复选列表，每题均可填自定义回答；提交调用 `answer`，取消调用 `dismissAsk`。宿主侧取消或超时会通过 `dsc:ask-closed` 关闭对应弹层。

### @ 引用

输入框按 `@` 会弹出系统文件选择框（过滤 png / jpg / jpeg / gif / webp），选中后自动插入 `@路径`；也可把手头的图片文件从资源管理器 / 访达直接拖入窗口，同样自动插入 `@路径`。插入时路径统一归一化为正斜杆（`G:\...\icon.png` → `@G:/.../icon.png`），带空格的路径按宿主约定转义为 `\ `。手动输入 `@路径` 也可用。

输入中的 `@路径` 由宿主解析：图片按视觉能力与像素上限转为 `dsc-img://` 附件，文本按字节上限转存为文本附件；发送结果返回注入数量与告警，页面以标签形式提示（`图片 ×N`、`已注入当前回合`、以及超限告警）。

### 管理面板

- 技能：读取运行目录 `skills/builtin` 与 `skills/installed`，显示名称与描述；空状态文案与 TUI 一致。
- 插件：命令输入框等价于 `/plugin <args>`，下方表格显示名称、类型、启用状态与数量。
- 定时任务：新建（cron 表达式、提示词、完成后通知模型）、启用 / 停用、通知开关、删除。
- 后台任务：列表、查看输出（与 `/jobs output` 同文案，含状态、已运行与上次活动时间）、取消。
- 配置档：列出 `config/` 下的配置档并标记当前项，切换后提示重启。
- 帮助：`/help` 文本。

## 新增绑定或事件时的注意事项

- `mygo.BindAs` 会把 `Host` 的全部导出方法暴露为 RPC；仅内部使用的方法须保持未导出（例如 `close`）。方法最多两个返回值且第二个必须为 `error`，参数与返回值须能通过 mygo 的类型校验。
- 事件通过 `mygo.NewEvent[T]` 包级变量注册，必须在 `App.Run` 之前完成；当前事件：`dsc:state`、`dsc:frame`、`dsc:ask`、`dsc:ask-closed`、`dsc:notice`。
- 改动后执行 `bun run generate`，并运行 `gofmt -l desktop`、`go vet ./...`、`go build ./...`、`bun run typecheck` 与 `bun run build:web`。
- 新增路径拼接只用 `core.PJoin` / `core.PDir` 等辅助函数，不使用 `filepath.*`（根仓库的路径守卫测试会覆盖 `desktop/`）。

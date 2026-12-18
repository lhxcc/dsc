package main

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"dsc/boot"
	"dsc/core"
	"dsc/cron"
	"dsc/jobs"
	"dsc/session"

	"github.com/hashicorp/go-hclog"
)

// bundledRuntimeDirName 是桌面版随包携带的 DSC 运行目录名：构建时由
// scripts/prepare-runtime.mjs 调用 builder 生成完整发布目录并镜像到
// resources/<platform>/dsc-runtime/，mygo build 再把它放到桌面可执行文件旁。
const bundledRuntimeDirName = "dsc-runtime"

// runtimePlatformName 返回当前平台的 builder 发布目录后缀（如 windows-amd64）。
func runtimePlatformName() string {
	return runtime.GOOS + "-" + runtime.GOARCH
}

// start 在后台 goroutine 里执行桌面宿主的启动装配（窗口创建后调用，不阻塞事件循环）。
func (h *Host) start() {
	defer func() {
		if r := recover(); r != nil {
			h.finishStart(fmt.Errorf("启动异常: %v", r))
		}
	}()
	if err := h.boot(); err != nil {
		h.finishStart(err)
		return
	}
	h.finishStart(nil)
}

// finishStart 标记启动流程结束（成功或失败）并把最新快照推给页面。
func (h *Host) finishStart(err error) {
	h.mu.Lock()
	h.ready = true
	if err != nil {
		h.initErr = err.Error()
	} else {
		h.initErr = ""
	}
	h.mu.Unlock()
	h.emitStateEvent()
}

// resolveHomeDir 定位 DSC 运行目录（随包只读：plugins/、skills/、config 模板）。
//
// 查找顺序（按优先级取第一个同时含 plugins/ 与 config/config.yaml（或首启模板
// config/config.example.yaml）的候选目录）：
//  1. DSC_HOME 环境变量（显式覆盖）；
//  2. 内置运行时：可执行文件旁的 dsc-runtime/（打包产物；开发期 mygo dev 也会把它
//     同步到 .mygo/dev/<platform>/dsc-runtime/），macOS 上另含 .app 包内的
//     Contents/Resources/dsc-runtime/——自带运行时始终优先，缺 config.yaml
//     时由 boot 用模板生成，不会退化去用外部目录；
//  3. 旧布局：可执行文件所在目录本身（直接放在 DSC 运行目录里的情形）；
//  4. 启动目录（cwd）及其 dsc-runtime/；
//  5. 从 exeDir / cwd 向上若干级的 dsc-runtime/、仓库 dist/dsc-for-<platform>/ 与目录本身。
//
// 都不符合时回退可执行文件目录，并在 boot 中报「内置 DSC 运行目录不可用」。
func resolveHomeDir() string {
	if v := strings.TrimSpace(os.Getenv("DSC_HOME")); v != "" {
		if abs, err := core.PAbs(v); err == nil {
			return abs
		}
		return core.PClean(v)
	}
	exeDir, err := boot.ExecutableDir()
	if err != nil || exeDir == "" {
		if abs, aerr := core.PAbs("."); aerr == nil {
			exeDir = abs
		}
	}
	cwd, _ := os.Getwd()
	return resolveHomeDirFrom(exeDir, core.PClean(cwd))
}

// resolveHomeDirFrom 在已知可执行文件目录与启动目录的前提下挑运行目录。拆出来是为了
// 让 .app bundle 这类平台布局可以被测试覆盖（见 start_test.go），不依赖真实进程路径。
func resolveHomeDirFrom(exeDir, cwd string) string {
	seen := map[string]bool{}
	var candidates []string
	add := func(dir string) {
		if dir == "" {
			return
		}
		dir = core.PClean(dir)
		if dir == "." || seen[dir] {
			return
		}
		seen[dir] = true
		candidates = append(candidates, dir)
	}

	// 1) 内置运行时与旧布局。macOS 的 .app 里可执行文件在 Contents/MacOS、资源在
	// Contents/Resources（mygo build 把 dsc-runtime 放在资源目录），故按 bundle 布局
	// 补一条候选；其他平台的同一路径不存在，add 时自然被跳过（重复路径另有去重）。
	add(core.PJoin(exeDir, bundledRuntimeDirName))
	add(core.PJoin(exeDir, "..", "Resources", bundledRuntimeDirName))
	add(exeDir)
	if cwd != "" && cwd != "." {
		add(core.PJoin(cwd, bundledRuntimeDirName))
		add(cwd)
	}
	// 2) 向上若干级：同级的 dsc-runtime、仓库 dist 发布目录、祖先目录本身
	releaseName := "dsc-for-" + runtimePlatformName()
	for _, base := range []string{exeDir, cwd} {
		if base == "" || base == "." {
			continue
		}
		dir := base
		for i := 0; i < 4; i++ {
			parent := core.PDir(dir)
			if parent == "" || parent == dir || parent == "." {
				break
			}
			add(core.PJoin(parent, bundledRuntimeDirName))
			add(core.PJoin(parent, "dist", releaseName))
			add(parent)
			dir = parent
		}
	}

	for _, dir := range candidates {
		if runtimeDirHas(dir) {
			return dir
		}
	}
	return core.PClean(exeDir)
}

// runtimeDirHas 判断 dir 是否是一个 DSC 运行目录：含 plugins/ 与
// config/config.yaml，或首启可据以生成它的 config/config.example.yaml。
func runtimeDirHas(dir string) bool {
	if dir == "" {
		return false
	}
	hasConfig := func(name string) bool {
		fi, err := os.Stat(core.PJoin(dir, "config", name))
		return err == nil && !fi.IsDir()
	}
	if !hasConfig("config.yaml") && !hasConfig("config.example.yaml") {
		return false
	}
	if fi, err := os.Stat(core.PJoin(dir, "plugins")); err != nil || !fi.IsDir() {
		return false
	}
	return true
}

// seedDataConfig 用随包模板初始化数据目录的 config/：config.yaml（缺失时）、
// presets/、config.<profile>.yaml 与 examples/。目标已存在的文件一律保留，
// 因此升级运行时新增的模板只补缺，不会覆盖用户改动。
func seedDataConfig(runtimeDir, dataDir string) error {
	cfgDir := core.PJoin(dataDir, "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		return fmt.Errorf("创建配置目录: %w", err)
	}
	runtimeCfgDir := core.PJoin(runtimeDir, "config")
	target := core.PJoin(cfgDir, "config.yaml")
	if _, err := os.Stat(target); os.IsNotExist(err) {
		src := core.PJoin(runtimeCfgDir, "config.yaml")
		if _, serr := os.Stat(src); serr != nil {
			src = core.PJoin(runtimeCfgDir, "config.example.yaml")
		}
		if err := copyFilePreserveMode(src, target, 0o644); err != nil {
			return fmt.Errorf("初始化 config.yaml: %w", err)
		}
	}
	for _, sub := range []string{"presets", "examples"} {
		src := core.PJoin(runtimeCfgDir, sub)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		if err := copyTreePreserveMode(src, core.PJoin(cfgDir, sub)); err != nil {
			return fmt.Errorf("初始化 %s: %w", sub, err)
		}
	}
	entries, err := os.ReadDir(runtimeCfgDir)
	if err != nil {
		return nil // 运行时无 config 目录：由 launch 的 config 读取报错说明
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "config.") || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		dst := core.PJoin(cfgDir, name)
		if _, serr := os.Stat(dst); serr == nil {
			continue
		}
		if err := copyFilePreserveMode(core.PJoin(runtimeCfgDir, name), dst, 0o644); err != nil {
			return fmt.Errorf("初始化 %s: %w", name, err)
		}
	}
	return nil
}

func setEnvDefault(key, val string) {
	if os.Getenv(key) == "" {
		_ = os.Setenv(key, val)
	}
}

// projectPathsFor 返回项目状态目录。legacy 布局下的「默认项目」复用数据根下的
// sessions/memory/attachments/temp/cron（不迁移，TUI 共用目录不受影响）；其余项目
// 一律使用 projects/<id>/ 独立目录。
func projectPathsFor(dataDir string, rec projectRecord, useLegacy bool) projectPaths {
	if useLegacy {
		return projectPaths{
			Root:        dataDir,
			Sessions:    core.PJoin(dataDir, "sessions"),
			Memory:      core.PJoin(dataDir, core.MemoryDirName),
			Attachments: core.PJoin(dataDir, "attachments"),
			Temp:        core.PJoin(dataDir, "temp"),
			Cron:        core.PJoin(dataDir, "cron"),
		}
	}
	return projectDirs(dataDir, rec)
}

// boot 解析运行目录/数据目录与项目注册表，选出活动项目后交给 launch 完成装配。
func (h *Host) boot() error {
	runtimeDir := resolveHomeDir()
	dataDir, legacy, err := resolveDataDir(runtimeDir)
	if err != nil {
		return err
	}

	reg, regErr := loadRegistry(dataDir)
	if regErr != nil {
		// 注册表与备份都不可用：按空注册表继续，下面会用默认项目重建。
		reg = newProjectRegistry()
	}
	if sanitizeProjectSessions(reg) {
		// 旧版本曾把 "<id>.usage"（用量账本）当成会话记进注册表，读到即清理。
		_ = saveRegistry(dataDir, reg)
	}
	legacyDefaultID := ""
	if len(reg.Projects) == 0 {
		// 兼容旧配置：优先沿用用户在旧 config.yaml 里显式设置的 workspace_root。
		var cfgRoot string
		if oldCfg, _ := boot.LoadConfig(core.PJoin(runtimeDir, "config", "config.yaml")); oldCfg != nil {
			cfgRoot = oldCfg.WorkspaceRoot
		}
		rec, _, eerr := ensureDefaultProject(reg, boot.ResolveWorkspaceRoot(defaultProjectRoot(), cfgRoot), time.Now().Unix())
		if eerr != nil {
			return fmt.Errorf("初始化默认项目失败: %w", eerr)
		}
		legacyDefaultID = rec.ID
		if serr := saveRegistry(dataDir, reg); serr != nil {
			return fmt.Errorf("保存项目注册表失败: %w", serr)
		}
	} else if legacy {
		sorted := append([]projectRecord(nil), reg.Projects...)
		sortProjects(sorted)
		legacyDefaultID = sorted[0].ID
	}
	if reg.ActiveID == "" && len(reg.Projects) > 0 {
		sorted := append([]projectRecord(nil), reg.Projects...)
		sortProjects(sorted)
		reg.ActiveID = sorted[0].ID
	}
	if !legacy {
		// 跨根迁移：marker 缺失就补迁（即使 config.yaml 已由首次启动生成）。
		if merr := migrateLegacyData(runtimeDir, dataDir, reg.ActiveID); merr != nil {
			return fmt.Errorf("迁移旧数据失败: %w", merr)
		}
	}
	// 迁移之后再补模板：迁移会把旧 bundle 的 config.yaml 与 presets 落位，若先 seed，
	// 数据目录的 config.yaml 会被模板占住，迁移因「目标已存在」跳过，用户配置就丢了。
	if err := seedDataConfig(runtimeDir, dataDir); err != nil {
		return fmt.Errorf("初始化数据目录失败: %w", err)
	}

	h.mu.Lock()
	h.execDir = runtimeDir
	h.dataDir = dataDir
	h.registry = reg
	h.probe = newProbeCache(dataDir)
	h.legacyLayout = legacy
	h.legacyDefaultID = legacyDefaultID
	h.mu.Unlock()

	rec, serr := selectActiveProject(reg)
	if serr != nil {
		// 保持可操作：State 仍会列出项目，页面可重新定位；finishStart 记录错误。
		return serr
	}
	_ = saveRegistry(dataDir, reg)
	return h.launch(launchConfig{
		runtimeDir:      runtimeDir,
		dataDir:         dataDir,
		project:         *rec,
		legacy:          legacy,
		legacyDefaultID: legacyDefaultID,
		healConfig:      true,
	})
}

// defaultProjectRoot 返回注册表为空时的默认项目根（当前工作目录）。
// 从访达/LaunchServices 启动的 GUI 进程 cwd 往往是文件系统根（macOS 为 "/"），
// 那不是一个可用的工作区：拿它建默认项目会多出一个根目录项目，切换过去还会把
// 沙箱边界放到整个磁盘。此时回退到用户主目录。
func defaultProjectRoot() string {
	cwd, _ := os.Getwd()
	abs, err := core.PAbs(cwd)
	if err != nil {
		abs = core.PClean(cwd)
	}
	return projectRootOrHome(abs)
}

// projectRootOrHome 在 abs 是文件系统根时返回用户主目录，否则原样返回。
// 拆成纯函数便于测试（不依赖启动目录）。
func projectRootOrHome(abs string) string {
	if abs == "" {
		abs = "."
	}
	if abs == "." || core.PDir(abs) != abs {
		return abs
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return core.PClean(home)
	}
	return abs
}

// launchConfig 是一次宿主装配所需的全部输入（启动与项目切换共用）。
type launchConfig struct {
	runtimeDir      string
	dataDir         string
	project         projectRecord
	legacy          bool
	legacyDefaultID string
	// healConfig 允许在 config.yaml 无法解析时用最近正常备份自愈。只在冷启动
	// 置真：项目切换是运行期动作，失败应原样回滚，绝不能改写用户的配置。
	healConfig bool
	// continueSession 表示本次装配是「继续上次会话」（项目切换），而不是冷启动。
	// 它会让 history_injection 的负值失效：切换必然重建进程，历史只能从存档恢复，
	// 再按「不注入恢复历史」处理等于把用户刚聊完的上下文整段丢掉。
	continueSession bool
}

// effectiveHistoryInjection 计算实际生效的恢复历史注入条数。
// 冷启动沿用配置（-1 = 不注入恢复历史）；项目切换视为继续会话，负值按 0（不限制）
// 处理，N>0 的显式条数限制保持不变。
func effectiveHistoryInjection(configured int, continuation bool) int {
	if continuation && configured < 0 {
		return 0
	}
	return configured
}

// launch 按给定项目装配宿主：全部插件按项目根与项目目录重新拉起。
// 调用方负责串行化（项目切换持 switchMu），launch 本身不做互斥。
func (h *Host) launch(lc launchConfig) error {
	runtimeDir, dataDir := lc.runtimeDir, lc.dataDir
	dirs := projectPathsFor(dataDir, lc.project, lc.legacy && lc.project.ID == lc.legacyDefaultID)
	pluginsDir := core.PJoin(runtimeDir, "plugins")
	writePluginsDir := core.PJoin(dataDir, "plugins")
	pluginDirs := []string{writePluginsDir, pluginsDir}
	if err := os.MkdirAll(writePluginsDir, 0o755); err != nil {
		return fmt.Errorf("创建插件可写目录: %w", err)
	}

	// 日志默认静默（GUI 无终端）；DSC_LOG=stderr 开屏，DSC_LOG=<路径> 写文件。
	logOut := io.Discard
	switch v := strings.TrimSpace(os.Getenv("DSC_LOG")); v {
	case "":
	case "1", "true", "stderr":
		logOut = os.Stderr
	default:
		if f, ferr := os.OpenFile(v, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); ferr == nil {
			logOut = f
		}
	}
	logLevel := hclog.Info
	switch strings.ToLower(strings.TrimSpace(os.Getenv("DSC_LOG_LEVEL"))) {
	case "debug":
		logLevel = hclog.Debug
	case "warn":
		logLevel = hclog.Warn
	case "error":
		logLevel = hclog.Error
	}
	logFanout := core.NewLogFanout(logOut)
	logger := hclog.New(&hclog.LoggerOptions{Name: "dsc-host", Level: logLevel, Output: logFanout})
	coreLogger := hclog.New(&hclog.LoggerOptions{Name: "core", Level: logLevel, Output: logFanout})

	if err := core.EnableProcessJob(); err != nil {
		logger.Warn("process job object unavailable, relying on graceful plugin shutdown", "error", err)
	}

	mainConfigPath := core.PJoin(dataDir, "config", "config.yaml")
	mainCfg, cfgErr := boot.LoadConfig(mainConfigPath)
	if (cfgErr != nil || mainCfg == nil) && lc.healConfig {
		// 仅「配置无法解析」才自愈：把坏版留档后还原最近正常备份，再重读一次。
		if recovered, herr := core.HealConfigFile(mainConfigPath, logger); herr != nil {
			logger.Warn("配置自愈失败", "error", herr)
		} else if recovered != "" {
			logger.Warn("config.yaml 无法解析，已还原最近正常备份", "recovered", recovered)
			mainCfg, cfgErr = boot.LoadConfig(mainConfigPath)
		}
	}
	if cfgErr != nil || mainCfg == nil {
		return fmt.Errorf("数据目录 %s 不可用：无法读取 config/config.yaml（%v）。请检查 %s 是否可写，或设置 DSC_DATA_DIR", dataDir, cfgErr, dataDir)
	}

	// 工作区根随项目切换；必须在创建 Manager / 注入 env 之前设置。
	core.WorkspaceRoot = lc.project.Path

	mode := strings.TrimSpace(mainCfg.Mode)
	if mode == "" {
		mode = core.ModeStandard
	}
	presetsDir := core.PJoin(dataDir, "config", "presets")
	presetPath := core.PJoin(presetsDir, mode+".yaml")
	presetCfg, perr := boot.LoadConfig(presetPath)
	if perr != nil {
		presetCfg = nil
		logger.Info("preset config not found or invalid, using default config", "presetPath", presetPath, "error", perr)
	}

	histInj, hasHist := boot.HistoryInjectionCount(mainCfg)
	histInj = effectiveHistoryInjection(histInj, lc.continueSession)
	if hasHist {
		_ = os.Setenv("DSC_HISTORY_INJECTION", strconv.Itoa(histInj))
	}
	logger.Info("history injection", "limit", histInj, "continuation", lc.continueSession, "configured", hasHist)
	setEnvDefault("PLUGIN_BROKER_CONN_TIMEOUT", "5m")

	// 项目级目录直接覆盖（不能用 setEnvDefault：同一进程内切换项目时旧值会残留）。
	// 五个目录都要先建出来：记忆/附件插件在目录不存在时读路径会静默返回空，
	// 表现就是「切回项目后记忆全没了」。
	for _, dir := range []string{dirs.Sessions, dirs.Memory, dirs.Attachments, dirs.Temp, dirs.Cron, core.PJoin(dataDir, "exports")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建项目目录 %s: %w", dir, err)
		}
	}
	_ = os.Setenv("DSC_SESSION_DIR", dirs.Sessions)
	_ = os.Setenv("DSC_MEMORY_DIR", dirs.Memory)
	_ = os.Setenv("DSC_ATTACHMENT_DIR", dirs.Attachments)
	_ = os.Setenv("DSC_TEMP_DIR", dirs.Temp)
	_ = os.Setenv("DSC_SKILLS_DIR", core.PJoin(runtimeDir, "skills"))

	mgr := core.NewManager(&core.ManagerConfig{
		PluginDir:       pluginsDir,
		WritePluginDir:  writePluginsDir,
		ExecDir:         runtimeDir,
		SessionDir:      dirs.Sessions,
		CronDir:         dirs.Cron,
		PresetsDir:      presetsDir,
		ExportDir:       core.PJoin(dataDir, "exports"),
		Handshake:       core.Handshake,
		Logger:          logger,
		PluginLogger:    coreLogger,
		LogFanout:       logFanout,
		DebuggerEnabled: false,
		EnableHotReload: mainCfg.HotReload,
		PTC:             mode == core.ModePTC || boot.PTCEnvEnabled(),
	})
	mgr.SetConfigPath(mainConfigPath)
	fail := func(err error) error {
		logger.Error(err.Error())
		mgr.Shutdown()
		return err
	}

	opts := boot.AssembleOptions{PluginDirs: pluginDirs}
	llmEntries, agentEntry, activeLLMName, err := boot.CollectEntries(mainCfg, opts)
	if err != nil {
		return fail(err)
	}

	activeLLMEnv := map[string]string{}
	activeLLMBinary := ""
	defaultLLMRel := "./plugins/llm-" + activeLLMName + "/llm-" + activeLLMName + boot.ModelExt()
	for _, e := range llmEntries {
		if e.Name == activeLLMName {
			activeLLMEnv = e.Env
			rel := e.BinaryPath
			if rel == "" {
				rel = defaultLLMRel
			}
			activeLLMBinary = core.NormalizeBinaryPath(boot.FindPluginBinary(pluginDirs, rel))
			break
		}
	}
	if activeLLMBinary == "" {
		activeLLMBinary = core.NormalizeBinaryPath(boot.FindPluginBinary(pluginDirs, defaultLLMRel))
	}
	if _, serr := os.Stat(activeLLMBinary); serr != nil {
		return fail(fmt.Errorf("未找到 LLM 插件二进制 %s（provider %q）", activeLLMBinary, activeLLMName))
	}

	configuredWindow := 0
	if mainCfg.ContextWindow > 0 {
		configuredWindow = mainCfg.ContextWindow
	}
	probeBaseURL := boot.ActiveLLMBaseURL(activeLLMEnv, activeLLMName)
	h.mu.Lock()
	probe := h.probe
	h.mu.Unlock()
	if probe == nil {
		probe = newProbeCache(dataDir)
	}
	contextWindow, windowSource := probe.resolve(probeBaseURL, configuredWindow)
	logger.Info("context window", "window", contextWindow, "source", windowSource)

	merged, err := boot.AssembleMerged(llmEntries, agentEntry, mainCfg, presetCfg, opts)
	if err != nil {
		return fail(err)
	}
	injectProjectEnv(merged, lc.project, dataDir)

	llmModelName := boot.ResolveActiveModelName(llmEntries, activeLLMName)
	boot.InjectModelName(merged, llmModelName)
	mgr.SetModelName(llmModelName)
	mgr.SetContextWindow(contextWindow)

	if _, ok := boot.ExplicitMaxOutputTokens(merged, activeLLMName); ok {
		mgr.SetMaxOutputExplicit(true)
	} else if base := boot.ActiveLLMBaseURL(activeLLMEnv, activeLLMName); base != "" {
		budget, src := boot.ProbeMaxOutputBudget(base, boot.ActiveLLMFlavor(activeLLMName), llmModelName,
			boot.ActiveLLMAPIKey(activeLLMEnv, activeLLMName), contextWindow)
		if budget > 0 {
			mgr.SetMaxOutputBudget(budget)
			logger.Info("max output budget probed", "server_limit", budget, "source", src, "provider", activeLLMName)
		}
	}

	boot.InjectRuntimeEnv(merged, mode, core.WorkspaceRoot, boot.SandboxPolicyEnv())
	boot.InjectContextWindow(merged, contextWindow)

	pluginsSnap := writePluginsDir + "-backup"
	loadErr := mgr.LoadFromConfig(merged)
	if loadErr == nil {
		grants := make(map[string]map[string]string, len(merged.Plugins))
		for _, e := range merged.Plugins {
			grants[e.Name] = e.Env
		}
		for _, warn := range mgr.MissingCapabilityGrants(core.GrantMap(grants)) {
			logger.Warn(warn)
		}
	}
	if loadErr != nil {
		// 插件起不来（二进制缺失、插件自身 panic 等）不是配置损坏：配置能解析就
		// 原样保留，否则会把用户最近改好的配置替换成旧备份、静默丢修改。这里只
		// fail loud，把具体插件与原因交给页面显示，由用户修复后重启。
		return fail(fmt.Errorf("插件加载失败: %w", loadErr))
	}

	if problem := mgr.CompactionRoleProblem(); problem != "" {
		return fail(fmt.Errorf("缺少可用的上下文压缩后端: %s。请启用声明 Provides compaction 的插件（多个后端时在配置里写 compaction: <name>）", problem))
	}

	if _, berr := core.BackupGoodFile(mainConfigPath, logger); berr != nil {
		logger.Warn("failed to backup config after successful start", "err", berr)
	}
	if _, berr := core.BackupGoodFile(presetPath, logger); berr != nil {
		logger.Warn("failed to backup preset after successful start", "err", berr)
	}
	if _, berr := core.BackupPluginsDir(writePluginsDir, pluginsSnap, logger); berr != nil {
		logger.Warn("failed to snapshot plugins dir", "err", berr)
	}

	if werr := mgr.StartHotReloadWatcher(); werr != nil {
		logger.Warn("failed to start hot-reload watcher", "err", werr)
	}
	if cerr := mgr.StartCron(); cerr != nil {
		logger.Warn("failed to start cron scheduler", "err", cerr)
	}

	// 管理 API 仅在显式配置或被插件要求时开启（桌面默认无服务端口）。
	if adminAddr := strings.TrimSpace(os.Getenv("DSC_ADMIN_ADDR")); adminAddr != "" {
		mgr.StartAdmin(adminAddr)
	} else if os.Getenv("DSC_NO_ADMIN") != "1" && os.Getenv("DSC_NO_ADMIN") != "true" && mgr.HasPluginRequiringCapability("dsc", "admin") {
		mgr.StartAdmin("127.0.0.1:9999")
	}

	agent, ok := mgr.EventAgent()
	if !ok {
		name := mgr.GetMainAgentName()
		if name == "" {
			name = "agent-" + boot.DiscoverFirstAgentPluginIn(pluginDirs)
		}
		return fail(fmt.Errorf("agent %s 未找到（插件加载后不可用）", name))
	}

	if rerr := mgr.RegisterUserQuestionProvider(h.askProvider); rerr != nil {
		logger.Warn("register user-question provider failed", "err", rerr)
	}
	h.registerCompletionEvents(mgr)

	// 恢复该项目上次会话；失效则回落到项目默认会话。
	sid := mgr.DefaultSessionID()
	if last := strings.TrimSpace(lc.project.LastSession); last != "" && last != sid {
		if !session.ValidID(last) {
			// 历史版本曾把用量账本 "<id>.usage" 当成会话记进注册表，这里直接忽略。
			logger.Warn("上次会话 id 非法（旁挂文件/保留名），回落到默认会话", "session", last)
		} else if _, serr := os.Stat(core.PJoin(dirs.Sessions, last+session.FileSuffix)); serr == nil {
			if serr := agent.SwitchSession(h.ctx, last); serr != nil {
				logger.Warn("恢复上次会话失败，回落到默认会话", "session", last, "error", serr)
			} else {
				sid = last
			}
		}
	}

	// 恢复会话历史时把上次成功请求的用量读数种回去：否则切回项目后页面一直显示
	// 0 / 窗口，看起来像「记忆全丢」，压缩压力也会退回全量派生估算。
	if seed := restoredUsageTokens(dirs.Sessions, sid); seed > 0 {
		mgr.SeedContextUsage(sid, seed)
	}

	h.mu.Lock()
	h.execDir = runtimeDir
	h.dataDir = dataDir
	h.configPath = mainConfigPath
	h.projectID = lc.project.ID
	h.workspaceRoot = core.WorkspaceRoot
	h.mode = mode
	h.llmModel = llmModelName
	h.contextWindow = contextWindow
	h.historyLimit = histInj
	h.historyShows = mainCfg.HistoryShows
	h.supportsImages = mgr.SupportsImageInput()
	h.mgr = mgr
	h.agent = agent
	h.sessionID = sid
	h.usedTokens = mgr.ContextTokens(sid)
	// 换了一套运行时，旧运行时的回合进度与 plan 状态不再属于当前会话：
	// 不复位会让页面上残留「运行中 / 第 N 轮第 M 步」这类旧值。
	h.turnGen++
	h.busy = false
	h.streaming = false
	h.turn = 0
	h.step = 0
	h.turnCancel = nil
	h.plan = false
	h.todoArgs = ""
	h.mu.Unlock()
	return nil
}

// restoredUsageTokens 从会话日志里取上次成功请求的 prompt 侧用量，供恢复会话时
// 预置「已用」读数（取不到返回 0）。与 core 的 LoadHistoryReplay 同一口径：
// 实测优先，其次当时的表面估算。
func restoredUsageTokens(sessionsDir, sid string) int {
	if sessionsDir == "" || sid == "" {
		return 0
	}
	st, err := session.NewStore(sessionsDir)
	if err != nil {
		return 0
	}
	sess, err := st.Load(sid)
	if err != nil || sess == nil {
		return 0
	}
	a, ok := session.LastUsageAnchor(sess)
	if !ok {
		return 0
	}
	if a.PromptTokens > 0 {
		return a.PromptTokens
	}
	if a.SentEstimate > 0 {
		return a.SentEstimate
	}
	return 0
}

// injectProjectEnv 把项目身份传给所有插件进程：dsc-system 的项目上下文驻留据此
// 贡献 system prompt。项目切换会重建插件进程，因此 env 快照总是当前项目。
func injectProjectEnv(cfg *core.Config, rec projectRecord, dataDir string) {
	if cfg == nil {
		return
	}
	env := map[string]string{
		"DSC_PROJECT_ID":   rec.ID,
		"DSC_PROJECT_NAME": rec.Name,
		"DSC_PROJECT_PATH": rec.Path,
	}
	if global := core.PJoin(dataDir, "AGENTS.md"); fileExists(global) {
		env["DSC_PROJECT_GLOBAL_INSTRUCTIONS"] = global
	}
	for i := range cfg.Plugins {
		e := &cfg.Plugins[i]
		if e.Env == nil {
			e.Env = map[string]string{}
		}
		for k, v := range env {
			e.Env[k] = v
		}
	}
}

func fileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

// registerCompletionEvents 订阅后台任务/定时任务完成事件，转成页面提示 + 模型唤醒。
func (h *Host) registerCompletionEvents(mgr *core.Manager) {
	mgr.OnEvent(core.JobDoneEvent, func(ctx core.EventContext) (any, error) {
		s, ok := ctx.Data.(jobs.JobSnapshot)
		if !ok {
			return nil, nil
		}
		notice := renderJobDoneNotice(s)
		h.emitNoticeEvent(HostNotice{
			Kind:  "job",
			Title: fmt.Sprintf("后台任务 %s 已完成", s.ID),
			Text:  notice,
		})
		go h.deliverNotice(notice)
		return nil, nil
	})
	mgr.OnEvent(core.CronDoneEvent, func(ctx core.EventContext) (any, error) {
		j, ok := ctx.Data.(cron.Job)
		if !ok || !j.Notify {
			return nil, nil
		}
		notice := renderCronDoneNotice(j)
		h.emitNoticeEvent(HostNotice{
			Kind:  "cron",
			Title: fmt.Sprintf("定时任务 %s 已完成", j.Name),
			Text:  notice,
		})
		go h.deliverNotice(notice)
		return nil, nil
	})
}

// renderJobDoneNotice 渲染后台任务完成通知文本（对齐 TUI 唤醒文本）。
func renderJobDoneNotice(s jobs.JobSnapshot) string {
	label := s.Label
	switch {
	case label == "":
		label = s.Kind
	case s.Kind != "" && !strings.HasPrefix(label, s.Kind+": "):
		label = s.Kind + ": " + label
	}
	return fmt.Sprintf("background job %s (%s) finished [status: %s]. Read its output with job_output.",
		s.ID, label, s.Status)
}

// renderCronDoneNotice 渲染定时任务完成通知文本。
func renderCronDoneNotice(j cron.Job) string {
	return fmt.Sprintf("cron job %s (%s) finished [status: %s]. Read its output with cron_list.",
		j.ID, j.Name, j.LastStatus)
}

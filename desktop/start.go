package main

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"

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

// resolveHomeDir 定位 DSC 运行目录（存放 config/config.yaml 与 plugins/ 的目录）。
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

// seedConfigFromExample 在首次启动（config.yaml 不存在）时用随包的
// config/config.example.yaml 生成 config.yaml，避免内置运行目录因缺配置而启动失败。
func seedConfigFromExample(execDir, configPath string) (bool, error) {
	if _, err := os.Stat(configPath); err == nil {
		return false, nil
	}
	data, err := os.ReadFile(core.PJoin(execDir, "config", "config.example.yaml"))
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(core.PDir(configPath), 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(configPath, data, 0o644); err != nil {
		return false, err
	}
	return true, nil
}

func setEnvDefault(key, val string) {
	if os.Getenv(key) == "" {
		_ = os.Setenv(key, val)
	}
}

// boot 复用 boot/core 包完成与 TUI 根入口一致的装配，然后把可服务状态挂到 Host。
func (h *Host) boot() error {
	execDir := resolveHomeDir()
	cwd, err := os.Getwd()
	if err != nil || cwd == "" {
		cwd = execDir
	}
	absCwd, aerr := core.PAbs(cwd)
	if aerr != nil {
		absCwd = core.PClean(cwd)
	}

	// 与根入口一致的目录型环境变量默认值（插件进程继承宿主环境）。
	setEnvDefault("DSC_ATTACHMENT_DIR", core.PJoin(execDir, "attachments"))
	setEnvDefault("DSC_TEMP_DIR", core.PJoin(execDir, "temp"))
	_ = os.MkdirAll(os.Getenv("DSC_TEMP_DIR"), 0o755)
	setEnvDefault("DSC_SESSION_DIR", session.Dir(execDir))
	setEnvDefault("DSC_MEMORY_DIR", core.PJoin(execDir, core.MemoryDirName))
	setEnvDefault("DSC_SKILLS_DIR", core.PJoin(execDir, "skills"))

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

	mainConfigPath := core.PJoin(execDir, "config", "config.yaml")
	pluginsDir := core.PJoin(execDir, "plugins")

	mainCfg, cfgErr := boot.LoadConfig(mainConfigPath)
	if cfgErr != nil || mainCfg == nil {
		// 首次启动：内置运行时只带 config.example.yaml，按模板生成 config.yaml。
		seeded, seedErr := seedConfigFromExample(execDir, mainConfigPath)
		if seedErr != nil {
			logger.Warn("seed config.yaml from example failed", "err", seedErr)
		} else if seeded {
			logger.Info("initialized config.yaml from bundled template", "path", mainConfigPath)
			mainCfg, cfgErr = boot.LoadConfig(mainConfigPath)
		}
	}
	if cfgErr != nil || mainCfg == nil {
		return fmt.Errorf("内置 DSC 运行目录 %s 不可用：无法读取 config/config.yaml（%v）。正常情况下桌面版自带完整运行时；请重新构建（bun run build）或重新安装", execDir, cfgErr)
	}

	core.WorkspaceRoot = boot.ResolveWorkspaceRoot(absCwd, mainCfg.WorkspaceRoot)

	mode := strings.TrimSpace(mainCfg.Mode)
	if mode == "" {
		mode = core.ModeStandard
	}
	presetPath := core.PJoin(execDir, "config", "presets", mode+".yaml")
	presetCfg, perr := boot.LoadConfig(presetPath)
	if perr != nil {
		presetCfg = nil
		logger.Info("preset config not found or invalid, using default config", "presetPath", presetPath, "error", perr)
	}

	histInj, hasHist := boot.HistoryInjectionCount(mainCfg)
	if hasHist {
		_ = os.Setenv("DSC_HISTORY_INJECTION", strconv.Itoa(histInj))
	}
	setEnvDefault("PLUGIN_BROKER_CONN_TIMEOUT", "5m")

	mgr := core.NewManager(&core.ManagerConfig{
		PluginDir:       pluginsDir,
		ExecDir:         execDir,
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

	opts := boot.AssembleOptions{PluginsDir: "./plugins"}
	llmEntries, agentEntry, activeLLMName, err := boot.CollectEntries(mainCfg, opts)
	if err != nil {
		return fail(err)
	}

	activeLLMEnv := map[string]string{}
	activeLLMBinary := ""
	for _, e := range llmEntries {
		if e.Name == activeLLMName {
			activeLLMEnv = e.Env
			rel := e.BinaryPath
			if rel == "" {
				rel = "./plugins/llm-" + activeLLMName + "/llm-" + activeLLMName + boot.ModelExt()
			}
			activeLLMBinary = boot.StatBinaryPath(execDir, rel, "./plugins/llm-"+activeLLMName+"/llm-"+activeLLMName+boot.ModelExt())
			break
		}
	}
	if activeLLMBinary == "" {
		activeLLMBinary = boot.StatBinaryPath(execDir, "", "./plugins/llm-"+activeLLMName+"/llm-"+activeLLMName+boot.ModelExt())
	}
	// config.yaml 的 binary_path 是跨平台模板（Windows 习惯带 .exe），非 Windows 上
	// 实际二进制没有后缀；与 manager 加载插件时用同一份归一化，别把模板后缀当成缺失。
	activeLLMBinary = core.NormalizeBinaryPath(activeLLMBinary)
	if _, serr := os.Stat(activeLLMBinary); serr != nil {
		return fail(fmt.Errorf("未找到 LLM 插件二进制 %s（provider %q）", activeLLMBinary, activeLLMName))
	}

	probeWindow, probeAttempts := 0, 0
	if probeBaseURL := boot.ActiveLLMBaseURL(activeLLMEnv, activeLLMName); probeBaseURL != "" {
		probeWindow, probeAttempts = boot.ProbeContextWindowWithRetry(probeBaseURL)
		if probeWindow <= 0 {
			logger.Warn("context window probe returned nothing; falling back to config/default",
				"endpoint", boot.EndpointForLog(probeBaseURL), "attempts", probeAttempts)
		}
	}
	configuredWindow := 0
	if mainCfg.ContextWindow > 0 {
		configuredWindow = mainCfg.ContextWindow
	}
	contextWindow, windowSource, clamped := boot.ResolveContextWindow(configuredWindow, probeWindow, boot.DefaultContextWindow)
	if clamped {
		logger.Warn("configured context_window exceeds what the server reports; using the server value",
			"configured", configuredWindow, "server", probeWindow)
	}
	logger.Info("context window", "window", contextWindow, "source", windowSource)

	merged, err := boot.AssembleMerged(llmEntries, agentEntry, mainCfg, presetCfg, boot.AssembleOptions{
		ContextWindow: contextWindow,
		PluginsDir:    "./plugins",
	})
	if err != nil {
		return fail(err)
	}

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

	pluginsSnap := pluginsDir + "-backup"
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
		// 配置自愈：备份坏版、还原最近正常备份、重建插件集重试一次。
		latestCfg, _ := core.LatestGoodBackup(mainConfigPath)
		latestPreset, _ := core.LatestGoodBackup(presetPath)
		badCfg, _ := core.BackupGoodFile(mainConfigPath, logger)
		badPreset, _ := core.BackupGoodFile(presetPath, logger)
		recovered := ""
		if latestCfg != "" {
			if rerr := core.RestoreGoodFile(mainConfigPath, latestCfg, logger); rerr == nil {
				recovered = latestCfg
			}
		}
		if latestPreset != "" {
			if rerr := core.RestoreGoodFile(presetPath, latestPreset, logger); rerr == nil && recovered == "" {
				recovered = latestPreset
			}
		}
		if recovered != "" {
			newMain, _ := boot.LoadConfig(mainConfigPath)
			if newMain != nil {
				newPreset := presetCfg
				if p, _ := boot.LoadConfig(presetPath); p != nil {
					newPreset = p
				}
				merged, err = boot.AssemblePluginSet(newMain, newPreset, boot.AssembleOptions{
					ContextWindow: contextWindow,
					PluginsDir:    "./plugins",
				})
				if err != nil {
					return fail(fmt.Errorf("配置自愈后重建插件集失败: %w", err))
				}
				if rerr := core.RestorePluginsDir(pluginsSnap, pluginsDir, logger); rerr != nil {
					logger.Warn("plugins dir restore skipped (no snapshot?)", "err", rerr)
				}
				core.ReportOrphanPlugins(pluginsDir, core.RequiredPluginDirBases(merged), logger)
				boot.InjectRuntimeEnv(merged, mode, core.WorkspaceRoot, boot.SandboxPolicyEnv())
				boot.InjectContextWindow(merged, contextWindow)
				boot.InjectModelName(merged, llmModelName)
				logger.Warn("启动加载失败，已还原最近正常配置并重试（降级模式）",
					"cause", loadErr, "recovered", recovered, "badConfig", badCfg, "badPreset", badPreset)
				if lerr := mgr.LoadFromConfig(merged); lerr != nil {
					return fail(fmt.Errorf("插件加载失败（配置自愈后仍失败）: %w", lerr))
				}
				loadErr = nil
			}
		}
		if loadErr != nil {
			return fail(fmt.Errorf("插件加载失败: %w", loadErr))
		}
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
	if _, berr := core.BackupPluginsDir(pluginsDir, pluginsSnap, logger); berr != nil {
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
			name = "agent-" + boot.DiscoverFirstAgentPlugin("./plugins")
		}
		return fail(fmt.Errorf("agent %s 未找到（插件加载后不可用）", name))
	}

	if rerr := mgr.RegisterUserQuestionProvider(h.askProvider); rerr != nil {
		logger.Warn("register user-question provider failed", "err", rerr)
	}
	h.registerCompletionEvents(mgr)

	sid := mgr.DefaultSessionID()
	h.mu.Lock()
	h.execDir = execDir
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
	h.mu.Unlock()
	return nil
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

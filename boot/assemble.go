package boot

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"dsc/core"
)

// DiscoverFirstLLMPlugin 扫描给定 plugins 目录，按名升序返回首个 llm-* 目录的
// provider 名（如 "anthropic"）。无任何 llm-* 目录返回空串。
// 与 setup.go discoverLLMProviders 同款发现机制，但此处仅返回首个供兜底。
// 对齐 AGENTS.md §8：宿主核心不得硬编码插件名——发现机制是目录名驱动的，
// 不预设具体 provider。
func DiscoverFirstLLMPlugin(pluginsDir string) string {
	return discoverFirstPluginIn([]string{pluginsDir}, "llm-")
}

// DiscoverFirstAgentPlugin 扫描给定 plugins 目录，按名升序返回首个 agent-* 目录的
// agent 名（如 "react-loop"）。无任何 agent-* 目录返回空串。
// 与 DiscoverFirstLLMPlugin 同款发现机制，对齐 AGENTS.md §8。
func DiscoverFirstAgentPlugin(pluginsDir string) string {
	return discoverFirstPluginIn([]string{pluginsDir}, "agent-")
}

// AssembleOptions 是合并配置时的上下文参数。
type AssembleOptions struct {
	// ContextWindow 有效上下文窗口，注入所有插件与 agent 的 DSC_CONTEXT_WINDOW。
	ContextWindow int
	// PluginsDir 发现 agent-* / llm-* 目录时扫描的目录（通常 "./plugins" 或 <root>/plugins）。
	PluginsDir string
	// PluginDirs 是插件发现目录的搜索顺序（可写根优先、随包根回退）；非空时优先于
	// PluginsDir。桌面端据此让用户安装的 agent/llm 插件也能被发现。
	PluginDirs []string
	// SingleTurn 为 true 时向 agent 注入 DSC_SINGLE_TURN=1（单轮不自动续行）。
	SingleTurn bool
}

func (o AssembleOptions) pluginsDir() string {
	if o.PluginsDir == "" {
		return "./plugins"
	}
	return o.PluginsDir
}

// pluginSearchDirs 返回插件发现目录（去空、去重）；未显式给出时退回 pluginsDir()。
func (o AssembleOptions) pluginSearchDirs() []string {
	var dirs []string
	seen := map[string]bool{}
	for _, d := range o.PluginDirs {
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		dirs = append(dirs, d)
	}
	if len(dirs) == 0 {
		return []string{o.pluginsDir()}
	}
	return dirs
}

// discoverFirstPluginIn 在多个插件目录中按目录名升序返回首个 <prefix>* 的名字
// （去掉前缀）。同名目录以先出现的根为准（可写根优先）。
func discoverFirstPluginIn(dirs []string, prefix string) string {
	seen := map[string]bool{}
	var names []string
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
				continue
			}
			name := strings.TrimPrefix(e.Name(), prefix)
			if seen[name] {
				continue
			}
			seen[name] = true
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return names[0]
}

// DiscoverFirstLLMPluginIn 在多目录（可写根优先）中发现首个 llm-* provider 名。
func DiscoverFirstLLMPluginIn(dirs []string) string {
	return discoverFirstPluginIn(dirs, "llm-")
}

// DiscoverFirstAgentPluginIn 在多目录（可写根优先）中发现首个 agent-* 名。
func DiscoverFirstAgentPluginIn(dirs []string) string {
	return discoverFirstPluginIn(dirs, "agent-")
}

// AssembleMerged 把 config.yaml（llm/agent）+ preset（tool/policy/dsc）合并成
// 交给 Manager 声明式加载的插件集，并做两件关键事：
//  1. config.yaml 里启用的 tool/policy/dsc（含 install_dsc_plugin 安装的）也并入，
//     与 preset 按名去重、preset 优先（同名冲突取 preset，config 仅补 preset 没有的）——
//     使模型安装的插件也能跨重启生效；
//  2. 为主路径与「失败回退续启」共用，避免重复的合并逻辑。
//
// agentName 为空（config.yaml 未声明启用的 agent 条目）时从 plugins 目录发现首个
// agent-* 目录；找不到返回错误（调用方决定 log.Fatal 还是界面报错）。
func AssembleMerged(llmEntries []core.PluginEntry, agentEntry *core.PluginEntry, mainCfg, presetCfg *core.Config, opts AssembleOptions) (*core.Config, error) {
	merged := &core.Config{}
	merged.Plugins = append(merged.Plugins, llmEntries...)

	ag := agentEntry
	if ag == nil {
		ext := ModelExt()
		// 发现机制：扫描 plugins/ 目录取首个 agent-* 目录（按名升序），
		// 不再硬编码具体的 agent 插件名（对齐 AGENTS.md §8）。
		agentName := DiscoverFirstAgentPluginIn(opts.pluginSearchDirs())
		if agentName == "" {
			return nil, fmt.Errorf("no agent plugin configured: declare an agent entry in config.yaml or install a plugin under plugins/agent-*/")
		}
		ag = &core.PluginEntry{Name: agentName, Type: "agent", Enabled: true,
			BinaryPath: core.PJoin("./plugins", "agent-"+agentName, "agent-"+agentName+ext)}
	}
	agentEnv := map[string]string{"DSC_CONTEXT_WINDOW": strconv.Itoa(opts.ContextWindow)}
	if presetCfg != nil && presetCfg.Persona != "" {
		agentEnv["DSC_PRESET_PERSONA"] = presetCfg.Persona
	}
	if presetCfg != nil && presetCfg.PlanSection != "" {
		agentEnv["DSC_PLAN_SECTION"] = presetCfg.PlanSection
	}
	if opts.SingleTurn {
		agentEnv["DSC_SINGLE_TURN"] = "1"
	}
	for k, v := range ag.Env {
		agentEnv[k] = v
	}
	ag.Env = agentEnv
	merged.Plugins = append(merged.Plugins, *ag)

	// tool/policy/dsc：preset 是具体的预设、优先；config.yaml 只是补充——同名冲突取 preset，
	// config 仅并入 preset 没有的（install_dsc_plugin 写入 config.yaml 的插件因此仍能跨重启生效）。
	seen := map[string]bool{}
	for _, p := range merged.Plugins {
		seen[p.Name] = true
	}
	if presetCfg != nil {
		for _, e := range presetCfg.Plugins {
			if !e.Enabled || (e.Type != "tool" && e.Type != "policy" && e.Type != "dsc") {
				continue
			}
			if seen[e.Name] {
				continue
			}
			seen[e.Name] = true
			merged.Plugins = append(merged.Plugins, e)
		}
	}
	if mainCfg != nil {
		for _, e := range mainCfg.Plugins {
			if !e.Enabled || (e.Type != "tool" && e.Type != "policy" && e.Type != "dsc") {
				continue
			}
			if seen[e.Name] {
				continue
			}
			seen[e.Name] = true
			merged.Plugins = append(merged.Plugins, e)
		}
	}
	// 压缩后端选择（配置层）：preset 显式声明的 compaction 优先（preset 是具体
	// 预设、主导行为，与插件条目同规），config.yaml 仅在 preset 未声明时兜底。
	// preset 缺省启用某个压缩后端——「无配置时按能力依赖启动不因压缩
	// 后端缺席而阻塞」；merged 经 LoadFromConfig 交 Manager，m.compactionBackend
	// 据此验证 Provides compaction 能力声明（registerDscCoreLocked）。
	if presetCfg != nil && presetCfg.Compaction != "" {
		merged.Compaction = presetCfg.Compaction
	} else if mainCfg != nil {
		merged.Compaction = mainCfg.Compaction
	}
	return merged, nil
}

// AssemblePluginSet 重试专用：从 config.yaml + preset 重新推导 llm/agent 条目并合并。
// 用于启动失败回退后，在主路径合并逻辑之外独立重建插件集（复用 AssembleMerged）。
func AssemblePluginSet(mainCfg, presetCfg *core.Config, opts AssembleOptions) (*core.Config, error) {
	var llmEntries []core.PluginEntry
	if mainCfg != nil {
		for _, e := range mainCfg.Plugins {
			if e.Enabled && e.Type == "llm" {
				llmEntries = append(llmEntries, e)
			}
		}
	}
	if len(llmEntries) == 0 {
		llmName := os.Getenv("LLM_PROVIDER")
		if llmName == "" && mainCfg != nil {
			llmName = mainCfg.DefaultLLM
		}
		if llmName == "" {
			// 未显式配置 LLM provider 时，扫描 plugins/ 目录发现首个 llm-*
			// 目录（按名升序），与 setup.go discoverLLMProviders 一致——
			// 发现机制而非硬编码 "openai"（对齐 AGENTS.md §8：宿主核心不得
			// 硬编码插件名）。无任何 llm-* 目录时返回空，由下方错误拦截。
			llmName = DiscoverFirstLLMPluginIn(opts.pluginSearchDirs())
		}
		if llmName == "" {
			return nil, fmt.Errorf("no LLM provider configured: set default_llm in config.yaml, LLM_PROVIDER env, or install a plugin under plugins/llm-*/")
		}
		llmEntries = []core.PluginEntry{{Name: llmName, Type: "llm", Enabled: true,
			BinaryPath: core.PJoin("./plugins", "llm-"+llmName, "llm-"+llmName+ModelExt())}}
	}
	var agentEntry *core.PluginEntry
	if mainCfg != nil {
		for i := range mainCfg.Plugins {
			e := mainCfg.Plugins[i]
			if e.Enabled && e.Type == "agent" {
				agentEntry = &e
				break
			}
		}
	}
	return AssembleMerged(llmEntries, agentEntry, mainCfg, presetCfg, opts)
}

// CollectEntries 从 config.yaml 收集启用的 LLM 条目与首个启用的 agent 条目
// （沿用其 binary_path/env 声明），并构造默认 LLM 条目（config 未声明时按
// LLM_PROVIDER → DefaultLLM → 目录发现回退）。
//
// 返回的 activeLLMName 是「活跃 LLM」：LLM_PROVIDER → DefaultLLM → 首个启用条目。
func CollectEntries(mainCfg *core.Config, opts AssembleOptions) (llmEntries []core.PluginEntry, agentEntry *core.PluginEntry, activeLLMName string, err error) {
	ext := ModelExt()
	if mainCfg != nil {
		for i := range mainCfg.Plugins {
			e := mainCfg.Plugins[i]
			if !e.Enabled {
				continue
			}
			switch e.Type {
			case "llm":
				llmEntries = append(llmEntries, e)
			case "agent":
				if agentEntry == nil {
					agentEntry = &mainCfg.Plugins[i]
				}
			}
		}
	}
	// 若 config.yaml 未声明任何启用的 LLM，则按 环境变量 → DefaultLLM → 发现机制回退构造默认条目
	if len(llmEntries) == 0 {
		llmName := os.Getenv("LLM_PROVIDER")
		if llmName == "" && mainCfg != nil {
			llmName = mainCfg.DefaultLLM
		}
		if llmName == "" {
			// 发现机制：扫描 plugins/llm-* 目录取首个（与 setup.go 一致），
			// 不再硬编码 "openai"（对齐 AGENTS.md §8）。
			llmName = DiscoverFirstLLMPluginIn(opts.pluginSearchDirs())
		}
		if llmName == "" {
			return nil, nil, "", fmt.Errorf("no LLM provider configured: set default_llm in config.yaml, LLM_PROVIDER env, or install a plugin under plugins/llm-*/")
		}
		llmEntries = append(llmEntries, core.PluginEntry{
			Name:       llmName,
			Type:       "llm",
			Enabled:    true,
			BinaryPath: LoadBinaryPath("", "./plugins/llm-"+llmName+"/llm-"+llmName+ext),
		})
	}
	// 确定“活跃 LLM”用于探测上下文窗口与展示模型名：LLM_PROVIDER → DefaultLLM → 首个启用条目
	// （agent 的 primary LLM 由宿主按能力依赖解析，main 不再直接读 agent.depends_on.llm）
	if v := os.Getenv("LLM_PROVIDER"); v != "" {
		activeLLMName = v
	} else if mainCfg != nil && mainCfg.DefaultLLM != "" {
		activeLLMName = mainCfg.DefaultLLM
	}
	if activeLLMName == "" && len(llmEntries) > 0 {
		activeLLMName = llmEntries[0].Name
	}
	return llmEntries, agentEntry, activeLLMName, nil
}

// InjectContextWindow 向所有插件注入 DSC_CONTEXT_WINDOW（有效上下文窗口值）。
//
// 为什么不能只给 agent：压缩后端（基础压缩与上下文管理插件）
// 在各自进程里按窗口算压力阈值，此前拿不到该值只能退回 128K 默认——云端接 1M 窗口时
// 仍按 128K 判压力，几步就触发压缩（用户实测 TUI 标题已显示 1.0M）。
// 显式配置优先：插件条目 env 里写了该键（或宿主环境已有）则不覆盖。
func InjectContextWindow(merged *core.Config, contextWindow int) {
	if contextWindow <= 0 {
		return
	}
	for i := range merged.Plugins {
		e := &merged.Plugins[i]
		if e.Env == nil {
			e.Env = map[string]string{}
		}
		if _, ok := e.Env["DSC_CONTEXT_WINDOW"]; ok {
			continue
		}
		e.Env["DSC_CONTEXT_WINDOW"] = strconv.Itoa(contextWindow)
	}
}

// InjectRuntimeEnv 向所有插件进程注入当前模式/工作根/沙箱档/审批策略（主路径与「失败重试」共用）。
func InjectRuntimeEnv(merged *core.Config, mode, workspaceRoot, sandboxPolicy string) {
	// 审批策略 env（供 agent 渲染 approval:policy 上下文）：显式 DSC_APPROVAL 尊重之；
	// 未显式时注入「沙箱预设绑定」默认（对齐 DSH permission-presets：full→never、其餘→ask）。
	approvalPolicy := core.ApprovalPolicyName(core.SandboxApprovalDefault(core.ParseSandboxPolicy(os.Getenv("DSC_SANDBOX"))))
	if os.Getenv("DSC_APPROVAL") != "" {
		approvalPolicy = core.ApprovalPolicyName(core.DefaultApprovalPolicy())
	}
	for i := range merged.Plugins {
		e := &merged.Plugins[i]
		if e.Env == nil {
			e.Env = map[string]string{}
		}
		e.Env["DSC_MODE"] = mode
		e.Env["DSC_WORKSPACE_ROOT"] = workspaceRoot
		e.Env["DSC_SANDBOX_POLICY"] = sandboxPolicy
		e.Env["DSC_APPROVAL_POLICY"] = approvalPolicy
		// DSC_HOST_PID：宿主进程 PID，供插件 hostLivenessWatchdog（sdk/host_watchdog.go）
		// 定时检测宿主是否存活——宿主崩溃/OOM/被强杀时插件主动退出，避免残留孤儿进程。
		// 对齐 DSH Node.js 子进程的父进程 PID 监控（process.ppid + process.kill(ppid, 0)）。
		e.Env["DSC_HOST_PID"] = strconv.Itoa(os.Getpid())
	}
}

// ResolveActiveModelName 解析当前 provider 的模型名（DSC_ 前缀优先、旧名回退）。
// 单一来源：TUI 展示与 request/header 的信封字段都用它，避免两处各解析一遍。
func ResolveActiveModelName(llmEntries []core.PluginEntry, activeLLMName string) string {
	for _, e := range llmEntries {
		if e.Name != activeLLMName {
			continue
		}
		provider := strings.ToUpper(strings.TrimPrefix(e.Name, "llm-"))
		if v := GroupEnv(e.Env, provider, EnvGroupPreferDSC(e.Env, provider), "MODEL"); v != "" {
			return v
		}
		break
	}
	for _, provider := range []string{"OPENAI", "ANTHROPIC", "OLLAMA"} {
		if v := OSGroupEnv(provider, OSEnvGroupPreferDSC(provider), "MODEL"); v != "" {
			return v
		}
	}
	return "Agentic-Model"
}

// InjectModelName 向所有插件注入 DSC_MODEL（模型名）：agent 写 request/header 时把
// 它作为信封字段（插件自己不解析 provider 配置）。显式配置优先，不覆盖已有值。
func InjectModelName(merged *core.Config, model string) {
	if model == "" {
		return
	}
	for i := range merged.Plugins {
		e := &merged.Plugins[i]
		if e.Env == nil {
			e.Env = map[string]string{}
		}
		if _, ok := e.Env["DSC_MODEL"]; ok {
			continue
		}
		e.Env["DSC_MODEL"] = model
	}
}

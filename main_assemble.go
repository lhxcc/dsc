package main

import (
	"os"

	"dsc/boot"
	"dsc/core"
	"github.com/hashicorp/go-hclog"
)

// 以下薄包装把启动期装配逻辑委托给 boot 包（主程序与桌面宿主共用同一实现），
// 保留原有函数名与签名以兼容本包内的调用点与测试。出错时按主程序惯例 log.Fatal
// 退出（桌面宿主直接调用 boot 包，拿到 error 后在界面呈现）。

func fatalBootError(err error) {
	logger := hclog.New(&hclog.LoggerOptions{Output: os.Stderr})
	logger.Error(err.Error())
	os.Exit(1)
}

// discoverFirstLLMPlugin 扫描 ./plugins 目录，按名升序返回首个 llm-* 目录的
// provider 名（如 "anthropic"）。无任何 llm-* 目录返回空串。
func discoverFirstLLMPlugin() string { return boot.DiscoverFirstLLMPlugin("./plugins") }

// discoverFirstAgentPlugin 扫描 ./plugins 目录，按名升序返回首个 agent-* 目录的
// agent 名（如 "react-loop"）。无任何 agent-* 目录返回空串。
func discoverFirstAgentPlugin() string { return boot.DiscoverFirstAgentPlugin("./plugins") }

// assembleMerged 把 config.yaml（llm/agent）+ preset（tool/policy/dsc）合并成
// 交给 Manager 声明式加载的插件集（实现见 boot.AssembleMerged）。
func assembleMerged(llmEntries []core.PluginEntry, agentEntry *core.PluginEntry, mainCfg, presetCfg *core.Config, contextWindow int, headless bool, inputText string) *core.Config {
	merged, err := boot.AssembleMerged(llmEntries, agentEntry, mainCfg, presetCfg, boot.AssembleOptions{
		ContextWindow: contextWindow,
		PluginsDir:    "./plugins",
		SingleTurn:    (inputText != "" && !stdinIsRedirected()) || headless,
	})
	if err != nil {
		fatalBootError(err)
	}
	// default_llm：Manager 在多 LLM provider 并存时用它做显式 primary 选择
	// （findProviderByCapabilityLocked → m.agentLLMName）。它只存在于 config.yaml，
	// 不随 preset 合并——漏拷会让 LLM 选择退化为「按名升序取首个」，与用户配置不符。
	if mainCfg != nil {
		merged.DefaultLLM = mainCfg.DefaultLLM
	}
	return merged
}

// assemblePluginSet 重试专用：从 config.yaml + preset 重新推导 llm/agent 条目并合并。
func assemblePluginSet(mainCfg, presetCfg *core.Config, contextWindow int, headless bool, inputText string) *core.Config {
	merged, err := boot.AssemblePluginSet(mainCfg, presetCfg, boot.AssembleOptions{
		ContextWindow: contextWindow,
		PluginsDir:    "./plugins",
		SingleTurn:    (inputText != "" && !stdinIsRedirected()) || headless,
	})
	if err != nil {
		fatalBootError(err)
	}
	return merged
}

func modelExt() string { return boot.ModelExt() }

func injectContextWindow(merged *core.Config, contextWindow int) {
	boot.InjectContextWindow(merged, contextWindow)
}

func injectRuntimeEnv(merged *core.Config, mode, workspaceRoot, sandboxPolicy string) {
	boot.InjectRuntimeEnv(merged, mode, workspaceRoot, sandboxPolicy)
}

func resolveActiveModelName(llmEntries []core.PluginEntry, activeLLMName string) string {
	return boot.ResolveActiveModelName(llmEntries, activeLLMName)
}

func injectModelName(merged *core.Config, model string) { boot.InjectModelName(merged, model) }

package main

import (
	"os"
	"strings"

	dsc "dsc-sdk"
)

// 项目上下文：桌面端在切换项目/启动时注入 DSC_PROJECT_*，本驻留把「活动项目 +
// 项目指令」作为 system prompt 片段贡献给 agent。TUI 没有这些环境变量，返回空串，
// 行为与之前一致。
//
// 指令只在插件启动时读取一次（项目切换会重建插件进程），保证同一项目内前缀稳定、
// 不破坏提示前缀缓存；项目内 AGENTS.md 属不可信输入，只作上下文，限长并标注来源。
const (
	projectInstructionLimit = 32 * 1024
	projectContextTitle     = "## Active project"
)

// projectContextBlock 是 Hook.ContextFn 的实现：返回空串表示无贡献。
func projectContextBlock() string {
	path := strings.TrimSpace(os.Getenv("DSC_PROJECT_PATH"))
	if path == "" {
		return ""
	}
	name := strings.TrimSpace(os.Getenv("DSC_PROJECT_NAME"))
	if name == "" {
		name = path
	}
	var b strings.Builder
	b.WriteString(projectContextTitle + "\n")
	b.WriteString("- Name: " + name + "\n")
	b.WriteString("- Root: " + path + "\n")
	b.WriteString(projectInstructionsSection("Project instructions (AGENTS.md)", dsc.PJoin(path, "AGENTS.md")))
	if global := strings.TrimSpace(os.Getenv("DSC_PROJECT_GLOBAL_INSTRUCTIONS")); global != "" {
		b.WriteString(projectInstructionsSection("Global instructions", global))
	}
	return strings.TrimRight(b.String(), "\n")
}

// projectInstructionsSection 读取一份指令文件并渲染为一段（超限截断并标注）。
// 文件缺失/为空返回空串；内容先做 UTF-8 净化，避免非法字节让整个 RPC 序列化失败。
func projectInstructionsSection(title, path string) string {
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	text := strings.TrimSpace(strings.ToValidUTF8(string(data), "\uFFFD"))
	if text == "" {
		return ""
	}
	truncated := false
	if len(text) > projectInstructionLimit {
		text = strings.ToValidUTF8(text[:projectInstructionLimit], "")
		truncated = true
	}
	if truncated {
		text += "\n\n[truncated: instruction file exceeds 32 KiB]"
	}
	return "\n" + title + ":\n" + text + "\n"
}

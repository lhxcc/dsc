package main

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	dsc "dsc-sdk"
)

// TestProjectContextBlock 覆盖项目上下文注入：无 env 零贡献；有项目时含名称/根/
// 项目 AGENTS.md 与全局指令；超限截断；非法 UTF-8 被净化。
func TestProjectContextBlock(t *testing.T) {
	t.Setenv("DSC_PROJECT_PATH", "")
	t.Setenv("DSC_PROJECT_NAME", "")
	t.Setenv("DSC_PROJECT_GLOBAL_INSTRUCTIONS", "")
	if got := projectContextBlock(); got != "" {
		t.Fatalf("无项目 env 时应零贡献，got %q", got)
	}

	projectDir := t.TempDir()
	if err := os.WriteFile(dsc.PJoin(projectDir, "AGENTS.md"), []byte("Use tabs.\n"), 0o644); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
	globalFile := dsc.PJoin(t.TempDir(), "AGENTS.md")
	if err := os.WriteFile(globalFile, []byte("Global rule.\n"), 0o644); err != nil {
		t.Fatalf("write global: %v", err)
	}
	t.Setenv("DSC_PROJECT_PATH", projectDir)
	t.Setenv("DSC_PROJECT_NAME", "demo")
	t.Setenv("DSC_PROJECT_GLOBAL_INSTRUCTIONS", globalFile)

	got := projectContextBlock()
	for _, want := range []string{"## Active project", "- Name: demo", "- Root: " + projectDir, "Use tabs.", "Global rule."} {
		if !strings.Contains(got, want) {
			t.Fatalf("项目上下文缺少 %q:\n%s", want, got)
		}
	}

	// 超限截断。
	big := strings.Repeat("x", projectInstructionLimit+128)
	if err := os.WriteFile(dsc.PJoin(projectDir, "AGENTS.md"), []byte(big), 0o644); err != nil {
		t.Fatalf("write big: %v", err)
	}
	if got := projectContextBlock(); !strings.Contains(got, "truncated") {
		t.Fatalf("超限应标注 truncated，got len=%d", len(got))
	}

	// 非法 UTF-8 必须净化（否则 system prompt 会让整个 RPC 序列化失败）。
	if err := os.WriteFile(dsc.PJoin(projectDir, "AGENTS.md"), []byte{0xff, 0xfe, 'a'}, 0o644); err != nil {
		t.Fatalf("write invalid: %v", err)
	}
	got = projectContextBlock()
	if !utf8.ValidString(got) {
		t.Fatalf("项目上下文必须是合法 UTF-8")
	}
	if !strings.Contains(got, "\uFFFD") {
		t.Fatalf("非法字节应替换为 U+FFFD，got %q", got)
	}
}

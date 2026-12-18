package boot

import (
	"os"
	"testing"

	"dsc/core"
)

// makePluginDir 在 root 下建一个插件目录；withBin 为 true 时放入同名可执行文件。
func makePluginDir(t *testing.T, root, name string, withBin bool) {
	t.Helper()
	dir := core.PJoin(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	if withBin {
		if err := os.WriteFile(core.PJoin(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatalf("write bin: %v", err)
		}
	}
}

// TestDiscoverFirstPluginIn 覆盖多根发现：可写根优先、同名去重、跨根按名排序。
func TestDiscoverFirstPluginIn(t *testing.T) {
	writeRoot := core.PJoin(t.TempDir(), "plugins")
	runtimeRoot := core.PJoin(t.TempDir(), "plugins")
	makePluginDir(t, writeRoot, "llm-zzz", true)
	makePluginDir(t, runtimeRoot, "llm-aaa", true)
	makePluginDir(t, writeRoot, "agent-react-loop", true)

	if got, want := DiscoverFirstLLMPluginIn([]string{writeRoot, runtimeRoot}), "aaa"; got != want {
		t.Fatalf("LLM 发现应跨根按名取首个: got %q want %q", got, want)
	}
	if got, want := DiscoverFirstAgentPluginIn([]string{writeRoot, runtimeRoot}), "react-loop"; got != want {
		t.Fatalf("agent 发现: got %q want %q", got, want)
	}
	if got := DiscoverFirstLLMPluginIn(nil); got != "" {
		t.Fatalf("空目录应返回空串，got %q", got)
	}
}

// TestFindPluginBinaryOverlay 覆盖预检搜索顺序：可写根优先、运行时回退、缺失时给出
// 预期位置（最后一个根），供错误信息展示。
func TestFindPluginBinaryOverlay(t *testing.T) {
	writeRoot := core.PJoin(t.TempDir(), "plugins")
	runtimeRoot := core.PJoin(t.TempDir(), "plugins")
	makePluginDir(t, writeRoot, "llm-openai", true)
	makePluginDir(t, runtimeRoot, "llm-anthropic", true)

	rel := "./plugins/llm-openai/llm-openai"
	if got, want := FindPluginBinary([]string{writeRoot, runtimeRoot}, rel), core.PJoin(writeRoot, "llm-openai", "llm-openai"); got != want {
		t.Fatalf("可写根优先: got %q want %q", got, want)
	}
	if got, want := FindPluginBinary([]string{writeRoot, runtimeRoot}, "./plugins/llm-anthropic/llm-anthropic"), core.PJoin(runtimeRoot, "llm-anthropic", "llm-anthropic"); got != want {
		t.Fatalf("运行时回退: got %q want %q", got, want)
	}
	if got, want := FindPluginBinary([]string{writeRoot, runtimeRoot}, "./plugins/llm-missing/llm-missing"), core.PJoin(runtimeRoot, "llm-missing", "llm-missing"); got != want {
		t.Fatalf("缺失时应回退最后一个根: got %q want %q", got, want)
	}
	abs := core.PJoin(t.TempDir(), "x")
	if got := FindPluginBinary([]string{writeRoot}, abs); got != abs {
		t.Fatalf("绝对路径应原样返回: got %q want %q", got, abs)
	}
}

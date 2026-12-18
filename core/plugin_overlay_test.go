package core

import (
	"os"
	"testing"
)

// TestResolvePluginBinaryOverlay 覆盖插件加载解析顺序：可写根优先、随包根回退、
// 都不存在时回退 ExecDir 下的原路径（让 exec 报原始错误）。
func TestResolvePluginBinaryOverlay(t *testing.T) {
	execDir := t.TempDir()
	writeRoot := PJoin(t.TempDir(), "plugins")
	runtimeRoot := PJoin(t.TempDir(), "plugins")
	mustWriteExec(t, PJoin(writeRoot, "tool-a", "tool-a"))
	mustWriteExec(t, PJoin(runtimeRoot, "tool-a", "tool-a"))
	mustWriteExec(t, PJoin(runtimeRoot, "tool-b", "tool-b"))

	m := NewManager(&ManagerConfig{
		ExecDir:        execDir,
		WritePluginDir: writeRoot,
		PluginDir:      runtimeRoot,
	})
	t.Cleanup(m.Shutdown)

	if got, want := m.resolvePluginBinary("./plugins/tool-a/tool-a"), PJoin(writeRoot, "tool-a", "tool-a"); got != want {
		t.Fatalf("同名插件应优先可写根: got %q want %q", got, want)
	}
	if got, want := m.resolvePluginBinary("./plugins/tool-b/tool-b"), PJoin(runtimeRoot, "tool-b", "tool-b"); got != want {
		t.Fatalf("仅随包根存在时应回退: got %q want %q", got, want)
	}
	if got, want := m.resolvePluginBinary("./plugins/tool-c/tool-c"), PJoin(execDir, "plugins/tool-c/tool-c"); got != want {
		t.Fatalf("都不存在时应回退 ExecDir 原路径: got %q want %q", got, want)
	}

	// pluginCmd 是唯一拉起入口：相对路径必须已解析为绝对路径。
	cmd := m.pluginCmd(PluginEntry{Name: "tool-a", Type: "tool"}, "./plugins/tool-a/tool-a", "")
	if want := PJoin(writeRoot, "tool-a", "tool-a"); cmd.Path != want {
		t.Fatalf("pluginCmd 应使用解析后的绝对路径: got %q want %q", cmd.Path, want)
	}
}

// TestEnsureWritablePluginDir 覆盖「升级仅存在于随包根的插件」：先复制到可写根，
// 随包根保持原样，复制结果保留执行位。
func TestEnsureWritablePluginDir(t *testing.T) {
	writeRoot := PJoin(t.TempDir(), "plugins")
	runtimeRoot := PJoin(t.TempDir(), "plugins")
	mustWriteExec(t, PJoin(runtimeRoot, "tool-b", "tool-b"))

	m := NewManager(&ManagerConfig{WritePluginDir: writeRoot, PluginDir: runtimeRoot})
	t.Cleanup(m.Shutdown)

	dir, err := m.ensureWritablePluginDir("tool-b")
	if err != nil {
		t.Fatalf("ensureWritablePluginDir: %v", err)
	}
	if want := PJoin(writeRoot, "tool-b"); dir != want {
		t.Fatalf("应返回可写根目录: got %q want %q", dir, want)
	}
	fi, err := os.Stat(PJoin(dir, "tool-b"))
	if err != nil {
		t.Fatalf("复制后应存在二进制: %v", err)
	}
	if fi.Mode().Perm()&0o111 == 0 {
		t.Fatalf("复制应保留执行位: mode=%v", fi.Mode())
	}
	if _, err := os.Stat(PJoin(runtimeRoot, "tool-b", "tool-b")); err != nil {
		t.Fatalf("随包根不应被改动: %v", err)
	}
}

// TestListPluginDiskNamesMergesRoots 覆盖 list_dsc_plugins 的磁盘扫描：两源合并、
// 同名只报一次，且随包插件不会被当成不存在。
func TestListPluginDiskNamesMergesRoots(t *testing.T) {
	writeRoot := PJoin(t.TempDir(), "plugins")
	runtimeRoot := PJoin(t.TempDir(), "plugins")
	mustWriteExec(t, PJoin(writeRoot, "tool-a", "tool-a"))
	mustWriteExec(t, PJoin(runtimeRoot, "tool-a", "tool-a"))
	mustWriteExec(t, PJoin(runtimeRoot, "tool-b", "tool-b"))

	m := NewManager(&ManagerConfig{WritePluginDir: writeRoot, PluginDir: runtimeRoot})
	t.Cleanup(m.Shutdown)

	names := map[string]int{}
	for _, n := range m.listPluginDiskNames() {
		names[n]++
	}
	if names["tool-a"] != 1 || names["tool-b"] != 1 {
		t.Fatalf("两源合并且同名去重，got %v", names)
	}
	if got, want := m.diskPluginBinary("tool-a"), PJoin(writeRoot, "tool-a", "tool-a"); got != want {
		t.Fatalf("diskPluginBinary 应优先可写根: got %q want %q", got, want)
	}
}

// mustWriteExec 在 path 建一个带执行位的假插件文件（不执行，仅用于解析/拷贝断言）。
func mustWriteExec(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(PDir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write: %v", err)
	}
}

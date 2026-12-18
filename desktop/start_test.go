package main

import (
	"os"
	"testing"

	"dsc/core"
)

// writeRuntime 在 dir 下造一个最小可用的 DSC 运行目录（plugins/ + config 模板）。
func writeRuntime(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(core.PJoin(dir, "plugins"), 0o755); err != nil {
		t.Fatalf("mkdir plugins: %v", err)
	}
	cfgDir := core.PJoin(dir, "config")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatalf("mkdir config: %v", err)
	}
	if err := os.WriteFile(core.PJoin(cfgDir, "config.example.yaml"), []byte("default_llm: llm-anthropic\n"), 0o644); err != nil {
		t.Fatalf("write config.example.yaml: %v", err)
	}
}

// TestResolveHomeDirFromMacOSBundle 回归 macOS 安装包现场：可执行文件在
// Contents/MacOS、内置运行时在 Contents/Resources/dsc-runtime，二者不同级；
// 只按「可执行文件旁」找会漏掉随包运行时，启动直接报「内置 DSC 运行目录不可用」。
func TestResolveHomeDirFromMacOSBundle(t *testing.T) {
	appDir := core.PJoin(t.TempDir(), "DSC-Desktop.app")
	exeDir := core.PJoin(appDir, "Contents", "MacOS")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatalf("mkdir exeDir: %v", err)
	}
	runtimeDir := core.PJoin(appDir, "Contents", "Resources", "dsc-runtime")
	writeRuntime(t, runtimeDir)

	got := resolveHomeDirFrom(exeDir, core.PJoin(t.TempDir(), "elsewhere"))
	if got != core.PClean(runtimeDir) {
		t.Fatalf("应选中 .app 包内运行时 %s，实际 %s", runtimeDir, got)
	}
}

// TestResolveHomeDirFromLegacyLayout 旧布局：可执行文件直接放在运行目录里。
func TestResolveHomeDirFromLegacyLayout(t *testing.T) {
	exeDir := t.TempDir()
	writeRuntime(t, exeDir)

	got := resolveHomeDirFrom(exeDir, core.PJoin(t.TempDir(), "elsewhere"))
	if got != core.PClean(exeDir) {
		t.Fatalf("旧布局应回落到可执行文件目录 %s，实际 %s", exeDir, got)
	}
}

// TestResolveHomeDirFromMissing 内置运行时缺失时回退可执行文件目录，
// 由 boot 报「内置 DSC 运行目录不可用」而不是静默挑到无关目录。
func TestResolveHomeDirFromMissing(t *testing.T) {
	exeDir := core.PJoin(t.TempDir(), "bin")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatalf("mkdir exeDir: %v", err)
	}

	got := resolveHomeDirFrom(exeDir, core.PJoin(t.TempDir(), "elsewhere"))
	if got != core.PClean(exeDir) {
		t.Fatalf("无可用运行目录时应回退可执行文件目录 %s，实际 %s", exeDir, got)
	}
}

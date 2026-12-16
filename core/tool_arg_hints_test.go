package core

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestMissingPathParamHint(t *testing.T) {
	cases := []struct {
		name     string
		tool     string
		args     string
		wantSubs []string
		wantNone []string
	}{
		{
			name:     "file_path 误名给出自纠提示",
			tool:     "str_replace_editor",
			args:     `{"command":"create","file_path":"G:/ws/sorts/sorts.go","file_text":"package main"}`,
			wantSubs: []string{"str_replace_editor", `"path"`, `"file_path"`, "not a sandbox restriction", "no escalation"},
			wantNone: []string{"escalation available"},
		},
		{
			name:     "camelCase filePath 同样识别",
			tool:     "str_replace_editor",
			args:     `{"command":"str_replace","filePath":"G:/ws/a.go","old_str":"a","new_str":"b"}`,
			wantSubs: []string{`"filePath"`, `"path"`},
		},
		{
			name:     "完全缺 path",
			tool:     "str_replace_editor",
			args:     `{"command":"view"}`,
			wantSubs: []string{`did not provide "path"`},
		},
		{
			name: "带 path 不提示",
			tool: "str_replace_editor",
			args: `{"command":"view","path":"G:/ws/a.go"}`,
		},
		{
			name:     "空白 path 视为缺失",
			tool:     "str_replace_editor",
			args:     `{"command":"view","path":"  "}`,
			wantSubs: []string{`"path"`},
		},
		{
			name: "非表内工具不提示",
			tool: "shell",
			args: `{"command":"echo hi"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := MissingPathParamHint(tc.tool, tc.args)
			if len(tc.wantSubs) == 0 {
				if got != "" {
					t.Fatalf("应返回空串，得到 %q", got)
				}
				return
			}
			for _, sub := range tc.wantSubs {
				if !strings.Contains(got, sub) {
					t.Fatalf("提示缺少 %q: %q", sub, got)
				}
			}
			for _, sub := range tc.wantNone {
				if strings.Contains(got, sub) {
					t.Fatalf("提示不应包含 %q: %q", sub, got)
				}
			}
		})
	}
}

// TestSandboxWorkspaceMisnamedPathGivesCorrection 回归模型把 str_replace_editor 的
// path 写成 file_path 的现场：沙箱须给出「把参数名改回 path」的自纠提示，且不能
// 附沙箱拒绝标记与 escalation 提示（升级解决不了参数名错误，只会把模型引向绕路）。
func TestSandboxWorkspaceMisnamedPathGivesCorrection(t *testing.T) {
	orig := WorkspaceRoot
	WorkspaceRoot = t.TempDir() + "/ws"
	defer func() { WorkspaceRoot = orig }()
	m := newRouterManager()
	m.events.OnWaterfall(EventToolPreExecute, sandboxPolicy(fixedPolicy(SandboxWorkspaceWrite)))
	_ = m.toolRegistry.Register(&mockTool{name: "str_replace_editor"})

	args := `{"command":"create","file_path":"` + jsonPath(WorkspaceRoot) + `/demo/sorts.go","file_text":"package main"}`
	_, err := m.ExecuteTool(context.Background(), "str_replace_editor", json.RawMessage(args))
	if err == nil {
		t.Fatal("缺 path 的写调用应被拒（fail-closed）")
	}
	msg := err.Error()
	for _, want := range []string{`"path"`, `"file_path"`, "parameter-name error"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("提示应含 %q: %s", want, msg)
		}
	}
	for _, bad := range []string{"escalation available", "cannot determine the write target", "file access denied"} {
		if strings.Contains(msg, bad) {
			t.Fatalf("参数名提示不应混入 %q: %s", bad, msg)
		}
	}
}

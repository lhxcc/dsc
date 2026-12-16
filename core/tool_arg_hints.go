package core

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// toolRequiredPathArgs 记录「目标路径字段名固定为 "path"」的内置工具及其 schema
// 已知字段集合，用于识别模型把路径字段写错名（如把 path 写成 file_path）。
var toolRequiredPathArgs = map[string]map[string]bool{
	"str_replace_editor": {
		"command":             true,
		"path":                true,
		"file_text":           true,
		"old_str":             true,
		"new_str":             true,
		"insert_line":         true,
		"view_range":          true,
		"sandbox_permissions": true,
		"justification":       true,
	},
}

// MissingPathParamHint 检查一次工具调用是否缺少必需的目标路径参数 "path"：
// 若缺失，返回面向模型的自纠提示（点明正确字段名与本次误传的字段名）；带了 path
// 或工具不在表内时返回空串。
//
// 现场：模型沿用 Claude Code 系工具的 file_path 习惯调用 str_replace_editor
// （本工具 schema 要求 path）。旧行为只有沙箱的「cannot determine the write
// target」+ escalation 提示，模型读成「沙箱不支持该工具」并转去绕路；而照提示
// 升级也解决不了参数名错误。此处不做别名兼容（静默接受错名会掩盖模型偏离
// schema），只把正确字段名讲清楚，让模型下一步照 schema 自纠。
// 沙箱（core/sandbox.go）与工具插件（经 sdk 再导出）共用这一份文案。
func MissingPathParamHint(toolName, argsJSON string) string {
	known, ok := toolRequiredPathArgs[toolName]
	if !ok {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &m); err != nil {
		return ""
	}
	if p, _ := m["path"].(string); strings.TrimSpace(p) != "" {
		return ""
	}
	// 未知顶层字段里值为非空字符串的，视为疑似「写错名的路径字段」（排序保证稳定）。
	var unknown []string
	for k, v := range m {
		if known[k] {
			continue
		}
		if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	const tail = " — this is a parameter-name error, not a sandbox restriction; no escalation is needed, fix the arguments and retry."
	if len(unknown) == 0 {
		return fmt.Sprintf(`%s requires its target file in the "path" parameter, but this call did not provide "path"; add "path" (absolute path to the file) and retry.`+tail, toolName)
	}
	return fmt.Sprintf(`%s requires its target file in the "path" parameter, but this call did not pass "path" (it passed %s); move the file path into "path" and retry.`+tail,
		toolName, quoteArgNames(unknown))
}

// quoteArgNames 把字段名列表拼成 `"a", "b"` 形式（稳定顺序由调用方保证）。
func quoteArgNames(keys []string) string {
	quoted := make([]string, len(keys))
	for i, k := range keys {
		quoted[i] = fmt.Sprintf("%q", k)
	}
	return strings.Join(quoted, ", ")
}

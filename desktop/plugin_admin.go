package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// 插件管理斜杆命令族：把模型已有的六个插件管理工具原样暴露给用户（/plugin ...）。
//
// 与 TUI 同一套约束：
//  1. 前端不写任何插件名（项目硬约束），可用插件一律由 list_dsc_plugins 动态枚举；
//  2. 执行走宿主工具流水线（manager.ExecuteTool），校验/备份/热加载/审批语义不在
//     前端复制一份；
//  3. 用户手打命令本身即授权：经 core.WithUserGrant 让审批门跳过询问；工具内部的
//     校验与回滚照旧。（approval=never 同时满足要求 never 的工具能力闸门，与
//     WithUserGrant 是两件事。）

// pluginAdminTimeout 插件管理命令的超时：安装/升级要拷贝目录并热加载进程。
const pluginAdminTimeout = 120 * time.Second

// pluginAdminSub 一条子命令：用法、宿主工具名、参数构造。
type pluginAdminSub struct {
	usage string
	tool  string
	build func(pos []string, opts map[string]string) (map[string]any, error)
}

// pluginAdminSubs 子命令表（含常用别名）。键是用户输入，值是宿主工具。
var pluginAdminSubs = map[string]pluginAdminSub{
	"list": {
		usage: "list",
		tool:  "list_dsc_plugins",
		build: func([]string, map[string]string) (map[string]any, error) { return map[string]any{}, nil },
	},
	"install": {
		usage: "install <name> <source> [--type tool]",
		tool:  "install_dsc_plugin",
		build: func(pos []string, opts map[string]string) (map[string]any, error) {
			if len(pos) < 2 {
				return nil, errors.New("需要 <name> <source>")
			}
			typ := opts["type"]
			if typ == "" {
				typ = "tool" // 安装时宿主会按插件元数据校验，类型不符会整体回滚
			}
			return map[string]any{"name": pos[0], "source": pos[1], "type": typ}, nil
		},
	},
	"remove": {
		usage: "remove <name>",
		tool:  "uninstall_dsc_plugin",
		build: func(pos []string, _ map[string]string) (map[string]any, error) {
			if len(pos) < 1 {
				return nil, errors.New("需要 <name>")
			}
			return map[string]any{"name": pos[0]}, nil
		},
	},
	"upgrade": {
		usage: "upgrade <name> <version> <source>",
		tool:  "upgrade_dsc_plugin",
		build: func(pos []string, _ map[string]string) (map[string]any, error) {
			if len(pos) < 3 {
				return nil, errors.New("需要 <name> <version> <source>")
			}
			return map[string]any{"name": pos[0], "version": pos[1], "source": pos[2]}, nil
		},
	},
	"load": {
		usage: "load <name> [--type tool] [--persist]",
		tool:  "load_dsc_plugin",
		build: func(pos []string, opts map[string]string) (map[string]any, error) {
			if len(pos) < 1 {
				return nil, errors.New("需要 <name>")
			}
			a := map[string]any{"name": pos[0], "persist": opts["persist"] == "true"}
			if typ := opts["type"]; typ != "" {
				a["type"] = typ
			}
			return a, nil
		},
	},
	"unload": {
		usage: "unload <name> [--persist]",
		tool:  "unload_dsc_plugin",
		build: func(pos []string, opts map[string]string) (map[string]any, error) {
			if len(pos) < 1 {
				return nil, errors.New("需要 <name>")
			}
			return map[string]any{"name": pos[0], "persist": opts["persist"] == "true"}, nil
		},
	},
}

// pluginAdminAliases 别名 → 规范子命令。
var pluginAdminAliases = map[string]string{
	"ls":        "list",
	"rm":        "remove",
	"uninstall": "remove",
	"delete":    "remove",
	"up":        "upgrade",
	"help":      "help",
}

// normalizePluginSub 归一子命令（别名折叠）；未知返回空串。
func normalizePluginSub(sub string) string {
	sub = strings.ToLower(strings.TrimSpace(sub))
	if canon, ok := pluginAdminAliases[sub]; ok {
		return canon
	}
	if _, ok := pluginAdminSubs[sub]; ok {
		return sub
	}
	return ""
}

// pluginAdminUsage 用法清单（按子命令名排序，便于阅读）。
func pluginAdminUsage() string {
	names := make([]string, 0, len(pluginAdminSubs))
	for n := range pluginAdminSubs {
		names = append(names, n)
	}
	sort.Strings(names)
	lines := []string{"插件管理（与模型同一套工具，动态枚举，无硬编码插件名）："}
	for _, n := range names {
		lines = append(lines, "  /plugin "+pluginAdminSubs[n].usage)
	}
	lines = append(lines, "  /plugins  = /plugin list")
	return strings.Join(lines, "\n")
}

// parsePluginArgs 解析位置参数与旗标（--type X / --type=X / --persist）。
func parsePluginArgs(argv []string) (pos []string, opts map[string]string, err error) {
	opts = map[string]string{}
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch {
		case a == "--persist" || a == "-p":
			opts["persist"] = "true"
		case a == "--type" || a == "-t":
			if i+1 >= len(argv) {
				return nil, nil, errors.New("--type 需要一个值")
			}
			opts["type"] = argv[i+1]
			i++
		case strings.HasPrefix(a, "--type="):
			opts["type"] = strings.TrimPrefix(a, "--type=")
		case strings.HasPrefix(a, "-"):
			return nil, nil, fmt.Errorf("未知选项 %s", a)
		default:
			pos = append(pos, a)
		}
	}
	return pos, opts, nil
}

// parsePluginAdminResult 把工具返回的 JSON 整理成结构化结果与可读文本：
// 列表渲染成表格，其余保留 note 与 pretty JSON（小对象原样打印更好核对）。
func parsePluginAdminResult(sub, text string) PluginAdminResult {
	res := PluginAdminResult{Sub: sub, Text: text}
	if strings.TrimSpace(text) == "" {
		res.Text = "（无输出）"
		return res
	}
	var probe map[string]any
	if err := json.Unmarshal([]byte(text), &probe); err != nil {
		return res
	}
	if rows, ok := probe["plugins"].([]any); ok {
		for _, r := range rows {
			obj, ok := r.(map[string]any)
			if !ok {
				continue
			}
			res.Plugins = append(res.Plugins, PluginDto{
				Name:    anyToString(obj["name"]),
				Type:    anyToString(obj["type"]),
				State:   anyToString(obj["state"]),
				Enabled: anyToBool(obj["enabled"]),
			})
		}
		res.Count = len(res.Plugins)
		if n, ok := probe["count"]; ok {
			res.Count = anyToInt(n)
		}
		res.Text = renderPluginRows(res.Plugins, res.Count)
		return res
	}
	if note, ok := probe["note"].(string); ok && note != "" {
		res.Note = note
	}
	if pretty, err := json.MarshalIndent(probe, "", "  "); err == nil {
		if res.Note != "" {
			res.Text = res.Note + "\n" + string(pretty)
		} else {
			res.Text = string(pretty)
		}
	}
	return res
}

// renderPluginRows 渲染插件列表为文本表格（列宽按显示宽度算，CJK 名不会错位）。
func renderPluginRows(plugins []PluginDto, count int) string {
	if len(plugins) == 0 {
		return "（没有插件）"
	}
	wName, wType, wState := displayWidth("名称"), displayWidth("类型"), displayWidth("状态")
	for _, p := range plugins {
		wName = max(wName, displayWidth(p.Name))
		wType = max(wType, displayWidth(p.Type))
		wState = max(wState, displayWidth(p.State))
	}
	var b strings.Builder
	b.WriteString(padDisplay("名称", wName) + "  " + padDisplay("类型", wType) + "  " + padDisplay("状态", wState) + "  启用\n")
	for _, p := range plugins {
		b.WriteString(padDisplay(p.Name, wName) + "  " + padDisplay(p.Type, wType) + "  " + padDisplay(p.State, wState) + "  " + anyToString(p.Enabled) + "\n")
	}
	fmt.Fprintf(&b, "\n共 %d 个（state: loaded=已加载; configured=配置未加载; orphan=磁盘未配置）", count)
	return strings.TrimRight(b.String(), "\n")
}

// displayWidth 计算字符串在等宽字体下的显示宽度（CJK 等宽字符按 2 列）。
func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if isWideRune(r) {
			w += 2
		} else {
			w++
		}
	}
	return w
}

func isWideRune(r rune) bool {
	return (r >= 0x1100 && r <= 0x115F) ||
		(r >= 0x2E80 && r <= 0xA4CF) ||
		(r >= 0xAC00 && r <= 0xD7A3) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFE30 && r <= 0xFE6F) ||
		(r >= 0xFF00 && r <= 0xFF60) ||
		(r >= 0xFFE0 && r <= 0xFFE6) ||
		(r >= 0x20000 && r <= 0x3FFFD)
}

func padDisplay(s string, width int) string {
	if pad := width - displayWidth(s); pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

func anyToString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		if x == float64(int64(x)) {
			return fmt.Sprintf("%d", int64(x))
		}
		return fmt.Sprintf("%v", x)
	default:
		return fmt.Sprint(x)
	}
}

func anyToInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return int(n)
		}
	case string:
		var n int
		if _, err := fmt.Sscanf(x, "%d", &n); err == nil {
			return n
		}
	}
	return 0
}

func anyToBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "true" || x == "1" || x == "yes" || x == "on"
	case float64:
		return x != 0
	}
	return false
}

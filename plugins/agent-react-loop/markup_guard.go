package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"dsc/proto"
)

// markupTailWindow 只检查回复尾部窗口：残留标记必然在末尾（前面是正文），
// 避免把模型在正文中引用的历史标记当成残留。
const markupTailWindow = 4096

// trailingUnreadToolMarkup 检查模型回复文本尾部是否残留未解析的工具调用标记。
//
// 命中两类形状：
//  1. 工具调用标记残留：<tool_call>、<function=、</function>、</tool_call>（含被截断的
//     半截标记，如末尾停在 <function=shell）；被 ``` 围栏或行内 `code` 包住的示例文本
//     不算（模型讲解标记语法时的合法文本）。
//  2. 末行未闭合的行内反引号：模型写到「显式加上 `-lkern」这类行内代码中途就停了
//     （S68 的真实形状：未闭合反引号后紧跟工具标记）。
//
// 返回 (是否残留, 命中类型, 尾部片段供日志定位)。
func trailingUnreadToolMarkup(content string) (bool, string, string) {
	trimmed := strings.TrimRight(content, " \t\r\n")
	if trimmed == "" {
		return false, "", ""
	}
	// 去掉围栏代码块与行内代码后再找标记：讲解语法时的标记不算残留。
	var prose strings.Builder
	inFence := false
	for _, line := range strings.Split(trimmed, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		prose.WriteString(stripInlineCode(line))
		prose.WriteByte('\n')
	}
	fenceAtEnd := inFence
	text := strings.TrimRight(prose.String(), " \t\r\n")
	tail := text
	if len(tail) > markupTailWindow {
		tail = tail[len(tail)-markupTailWindow:]
	}
	if kind, ok := markupMarkerAtTail(tail); ok {
		return true, kind, tailSnippet(tail)
	}
	// 末行未闭合行内代码（末行不在围栏里、反引号个数为奇数——成对行内 code 为偶数）。
	lastLine := lastNonEmptyLine(trimmed)
	if lastLine != "" && !fenceAtEnd && !strings.HasPrefix(strings.TrimSpace(lastLine), "```") && oddBackticks(lastLine) {
		return true, "unclosed_backtick", tailSnippet(lastLine)
	}
	return false, "", ""
}

// repairUnreadToolMarkup 尝试把回复尾部的残缺工具调用标记「剥离 + 补全」成可执行的
// tool_use（S68 形状：正文后紧跟 `<tool_call>\n<function=shell>\n<parameter=command>\n…\n
// <parameter=description>\n…\n</tool_call>`，模型漏写 </parameter>/</function> 等结构
// 闭合，服务端解析器没能解析）。这样低量化模型偶尔漏写闭合标签时仍能成功调用工具，
// 而不是直接失败或只能靠模型重发。
//
// 只做确定性结构修复，不做语义猜测：
//   - 剥离尾部标记块与夹在中间的多余 </think>，返回干净正文（写入会话/展示）；
//   - 允许补上缺失的 </parameter>、</function>、</tool_call>；
//   - 允许给裸 <function=…> 补外层 <tool_call>；
//   - 参数值取 <parameter=名> 到下一个标记标签（或结尾）之间的原文；
//   - 尾部块中除标签/空白/参数值外不得夹杂普通正文；<function=名> 必须带完整 `>`
//     且块内必须有闭合标签或参数（只有孤零零的 `<function=shell` 不补全）。
//
// 补全成功返回 (cleanContent, calls, true)；任何不确定形态返回 ok=false，交给上层
// 「重试 1 次 / 工具调用解析失败」路径。截断响应（finish_reason=max_tokens/length）
// 不调用本函数——参数可能被切断，交给续行让模型写完。
func repairUnreadToolMarkup(content string) (string, []*proto.ToolCall, bool) {
	trimmed := strings.TrimRight(content, " \t\r\n")
	if trimmed == "" {
		return "", nil, false
	}
	// 从右往左检查每个可能的标记起点：只有能让 trimmed[start:] 完整解析为工具标记块
	// （不含额外正文）的起点才算有效的尾部残留；越靠左且能完整解析的起点覆盖更多
	// 前导标记块（多调用场景），取最左者。
	bestStart := -1
	var bestCalls []*proto.ToolCall
	for i := len(trimmed) - 1; i >= 0; i-- {
		if trimmed[i] != '<' {
			continue
		}
		if !strings.HasPrefix(trimmed[i:], "<tool_call>") && !strings.HasPrefix(trimmed[i:], "<function=") {
			continue
		}
		calls, ok := parseMarkupRegion(trimmed[i:])
		if !ok || len(calls) == 0 {
			continue
		}
		bestStart, bestCalls = i, calls
	}
	if bestStart < 0 {
		return "", nil, false
	}
	clean := strings.TrimRight(trimmed[:bestStart], " \t\r\n")
	// 剥离夹在正文与标记之间的多余 </think>（compact 模板残留）
	for strings.HasSuffix(clean, "</think>") {
		clean = strings.TrimRight(strings.TrimSuffix(clean, "</think>"), " \t\r\n")
	}
	return clean, bestCalls, true
}

// markupRegionTokens 是工具标记块里的结构标签（参数值在这些标签处终止）。
var markupRegionTokens = []string{
	"</parameter>", "<parameter=", "</function>", "</tool_call>", "<tool_call>", "<function=", "</think>",
}

// parseMarkupRegion 尝试把整段 region 解析为若干工具调用标记块（允许缺失闭合标签、
// 允许裸 <function=…> 不带外层 <tool_call>、允许多余 </think>）。块外夹杂普通正文即失败。
func parseMarkupRegion(region string) ([]*proto.ToolCall, bool) {
	i := 0
	var calls []*proto.ToolCall
	for i < len(region) {
		i = skipMarkupSpace(region, i)
		if i >= len(region) {
			break
		}
		switch {
		case strings.HasPrefix(region[i:], "</think>"):
			i += len("</think>")
		case strings.HasPrefix(region[i:], "<tool_call>"):
			i += len("<tool_call>")
		case strings.HasPrefix(region[i:], "</tool_call>"):
			i += len("</tool_call>")
		case strings.HasPrefix(region[i:], "<function="):
			call, next, ok := parseFunctionBlock(region, i)
			if !ok {
				return nil, false
			}
			calls = append(calls, call)
			i = next
		default:
			return nil, false
		}
	}
	if len(calls) == 0 {
		return nil, false
	}
	return calls, true
}

// parseFunctionBlock 解析从 start 开始的 <function=NAME> 参数块，到 </function>、下一个
// 标记块或 region 结尾结束。缺失 </parameter>/</function> 时按下一个标签隐式闭合。
func parseFunctionBlock(region string, start int) (*proto.ToolCall, int, bool) {
	i := start + len("<function=")
	gt := strings.IndexByte(region[i:], '>')
	if gt < 0 {
		return nil, 0, false // 半截标签（名字可能不完整），不猜测
	}
	name := strings.TrimSpace(region[i : i+gt])
	i += gt + 1
	if name == "" || !isTagName(name) {
		return nil, 0, false
	}
	args := map[string]string{}
	sawBody := false
	for {
		i = skipMarkupSpace(region, i)
		if i >= len(region) {
			break
		}
		if strings.HasPrefix(region[i:], "</think>") {
			i += len("</think>")
			continue
		}
		if strings.HasPrefix(region[i:], "</function>") {
			sawBody = true
			i += len("</function>")
			break
		}
		// 隐式闭合：下一个块开始 / 外层闭合标签，交由外层循环处理
		if strings.HasPrefix(region[i:], "</tool_call>") || strings.HasPrefix(region[i:], "<tool_call>") ||
			strings.HasPrefix(region[i:], "<function=") {
			break
		}
		if !strings.HasPrefix(region[i:], "<parameter=") {
			return nil, 0, false
		}
		p := i + len("<parameter=")
		pgt := strings.IndexByte(region[p:], '>')
		if pgt < 0 {
			return nil, 0, false
		}
		pname := strings.TrimSpace(region[p : p+pgt])
		if pname == "" || strings.ContainsAny(pname, " \t\r\n<>\"") {
			return nil, 0, false
		}
		i = p + pgt + 1
		next := nearestMarkupTag(region, i)
		args[pname] = trimParamValue(region[i:next])
		sawBody = true
		i = next
		if strings.HasPrefix(region[i:], "</parameter>") {
			i += len("</parameter>")
		}
		// 否则下一个标签（<parameter= / </function> / </tool_call> 等）由循环顶部处理
	}
	// 只有 <function=NAME> 没有参数也没有闭合标签 → 不能确定调用是否完整，不补全
	if !sawBody {
		return nil, 0, false
	}
	// 关闭 HTML 转义：shell 命令里的 && / <> 按原文写入 JSON，便于日志与工具端阅读
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(args); err != nil {
		return nil, 0, false
	}
	return &proto.ToolCall{Id: repairCallID(), Name: name, ArgumentsJson: strings.TrimRight(buf.String(), "\n")}, i, true
}

func skipMarkupSpace(s string, i int) int {
	for i < len(s) {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

// nearestMarkupTag 返回 from 之后最近的标记标签位置（无则返回 len(s)）。
func nearestMarkupTag(s string, from int) int {
	for i := from; i < len(s); i++ {
		if s[i] != '<' {
			continue
		}
		for _, tok := range markupRegionTokens {
			if strings.HasPrefix(s[i:], tok) {
				return i
			}
		}
	}
	return len(s)
}

// trimParamValue 去掉 Qwen4 模板在参数值两侧包裹的换行（保留内容自身缩进）。
func trimParamValue(v string) string {
	return strings.Trim(v, "\r\n")
}

// repairCallID 为补全出来的工具调用生成会话内唯一的调用 ID。
func repairCallID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "call_repair_" + hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("call_repair_%d", time.Now().UnixNano())
}

// markupMarkerAtTail 在尾部窗口里找最靠右的工具调用标记，并确认它之后仍是
// 「工具调用标记块」的一部分（或已是全文末尾），而不是标记后还跟着大段普通正文的讲解。
func markupMarkerAtTail(tail string) (string, bool) {
	markers := []string{"<tool_call>", "<function=", "</function>", "</tool_call>"}
	best, bestIdx := "", -1
	for _, m := range markers {
		if idx := strings.LastIndex(tail, m); idx > bestIdx {
			best, bestIdx = m, idx
		}
	}
	if bestIdx < 0 {
		return "", false
	}
	rest := tail[bestIdx+len(best):]
	if strings.TrimSpace(rest) == "" {
		return "trailing_tool_markup", true
	}
	// 标记之后仍是同一工具调用块的组成（闭合标签 / 参数标签 / 嵌套标签）。
	for _, m := range []string{"<parameter=", "</parameter>", "<function=", "</function>", "<tool_call>", "</tool_call>"} {
		if strings.Contains(rest, m) {
			return "trailing_tool_markup", true
		}
	}
	// 半截裸标记：全文末尾停在 <function=NAME（NAME 之后没有正文）。
	if best == "<function=" {
		name := rest
		if k := strings.IndexAny(name, ">\r\n "); k >= 0 {
			name = name[:k]
		}
		if name != "" && isTagName(name) {
			return "trailing_tool_markup", true
		}
	}
	return "", false
}

// stripInlineCode 丢掉一行里的行内代码（成对反引号及其内容）；未成对的尾部
// 反引号之后的内容一并丢掉——那是模型写到一半的行内代码，由末行奇偶判定兜底。
func stripInlineCode(line string) string {
	var b strings.Builder
	in := false
	for _, r := range line {
		if r == '`' {
			in = !in
			continue
		}
		if !in {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(lines[i]); t != "" {
			return t
		}
	}
	return ""
}

func oddBackticks(line string) bool {
	return strings.Count(line, "`")%2 == 1
}

// isTagName 判断工具名/标签名形态（字母数字与 _-.）。
func isTagName(s string) bool {
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '_' || r == '-' || r == '.':
		default:
			return false
		}
	}
	return true
}

// tailSnippet 取尾部短片段供日志/提示定位（截断时避免切在 UTF-8 多字节中间）。
func tailSnippet(s string) string {
	const maxLen = 160
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	out := s[len(s)-maxLen:]
	for len(out) > 0 && out[0]&0xc0 == 0x80 {
		out = out[1:]
	}
	return "..." + out
}

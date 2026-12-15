package main

import (
	"context"
	dsc "dsc-sdk"
	"strings"
	"sync"
	"testing"

	"dsc/proto"
	"dsc/session"
	"google.golang.org/grpc"
)

// 本文件回归「end_turn 且无 tool_use，但正文尾部残留未解析工具调用标记」的早停兜底：
// 模型写出了 <tool_call>/<function= 标记，但服务端解析器没转成 tool_use，DSC 此前按
// 「模型自然结束」静默 completed 收轮（S68：Zig 编译任务里正文停在「…`-lkern<tool_call>
// <function=shell>…」后整轮莫名早停）。修复后：
//  1. 先尝试把残缺标记剥离 + 由程序确定性补全成 tool_use 直接执行（提升低量化模型
//     调用工具的成功率，不依赖模型重发）；
//  2. 补不齐时重试至多 1 次（不设跨轮计数/配置变量，成功就成功、失败就失败）；
//  3. 重试后仍残留则显式报「工具调用解析失败」，以非 completed 的 reason 闭合回合。

// s68UnparsedMarkup 复现 S68 的破损形状：未闭合行内反引号后紧跟工具调用标记，
// 且参数/函数/调用的闭合标签有缺失，标记未被解析成 tool_use。
const s68UnparsedMarkup = "Zig 默认链接缺 kernel32，显式加上 `-lkern</think><tool_call>\n" +
	"<function=shell>\n" +
	"<parameter=command>\n" +
	"cd \"C:/Users/Administrator/Desktop/code\" && zig build-exe snake.zig -O ReleaseSafe -lc kernel32\n" +
	"<parameter=description>\n" +
	"链接 kernel32 编译\n" +
	"</tool_call>"

// unrepairableMarkupTail 无法补全的残留形状：只有孤立反引号/只有闭合标签、没有可解析
// 的 <function=…> 块。
const unrepairableMarkupTail = "Zig 默认链接缺 kernel32，显式加上 `-lkern"

// scriptedLLM 按调用序号返回脚本化响应（超出后重复最后一条）；Chat/ChatStream 同源。
type scriptedLLM struct {
	proto.LLMServiceClient

	mu        sync.Mutex
	calls     int
	responses []*proto.ChatResponse
}

func (m *scriptedLLM) next() *proto.ChatResponse {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls++
	if len(m.responses) == 0 {
		return &proto.ChatResponse{FinishReason: "stop"}
	}
	idx := m.calls - 1
	if idx >= len(m.responses) {
		idx = len(m.responses) - 1
	}
	return m.responses[idx]
}

func (m *scriptedLLM) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls
}

func (m *scriptedLLM) Chat(ctx context.Context, in *proto.ChatRequest, opts ...grpc.CallOption) (*proto.ChatResponse, error) {
	return m.next(), nil
}

func (m *scriptedLLM) ChatStream(ctx context.Context, in *proto.ChatRequest, opts ...grpc.CallOption) (grpc.ServerStreamingClient[proto.ChatStreamResponse], error) {
	resp := m.next()
	return &scriptedStream{resp: &proto.ChatStreamResponse{
		Content:      resp.Content,
		FinishReason: resp.FinishReason,
		ToolCalls:    resp.ToolCalls,
	}}, nil
}

func TestTrailingUnreadToolMarkup(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    bool
		kind    string
	}{
		{"s68 未闭合反引号后紧跟工具标记", s68UnparsedMarkup, true, "trailing_tool_markup"},
		{"裸 function 块（尾部闭合标记）", "先看看运行环境：\n<function=shell>\n<parameter=command>\nls\n</parameter>\n</function>\n</tool_call>", true, "trailing_tool_markup"},
		{"半截 tool_call 开头", "需要执行命令：<tool_call>\n<function=shell", true, "trailing_tool_markup"},
		{"仅剩收尾闭合标记", "执行：\n</function>\n</tool_call>", true, "trailing_tool_markup"},
		{"末行未闭合行内反引号", unrepairableMarkupTail, true, "unclosed_backtick"},
		{"正常纯文本（成对行内 code）", "请运行 `go test ./...` 验证。", false, ""},
		{"围栏代码块里的示例标记不算", "调用格式如下：\n```\n<tool_call>\n<function=shell>\n</function>\n</tool_call>\n```\n以上。", false, ""},
		{"行内 code 里的示例标记不算", "标记写作 `<function=shell>`。", false, ""},
		{"讲解标记后跟正文不算", "说明：<function= 是工具标记的开头，收到后我继续完成任务并给出结论。", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, kind, _ := trailingUnreadToolMarkup(tc.content)
			if got != tc.want {
				t.Fatalf("trailingUnreadToolMarkup(%q) = %v (%s), 期望 %v", tc.content, got, kind, tc.want)
			}
			if got && kind != tc.kind {
				t.Fatalf("命中类型 = %q, 期望 %q", kind, tc.kind)
			}
		})
	}
}

// TestRepairUnreadToolMarkup 回归「剥离 + 程序确定性补全」：残缺工具调用标记被剥离出
// 正文并补齐结构（缺失的 </parameter>/</function>/</tool_call>、裸 <function=…> 外包
// <tool_call>、多余 </think>），解析为可执行的 tool_use；不确定形态一律拒绝补全。
func TestRepairUnreadToolMarkup(t *testing.T) {
	t.Run("s68 形状", func(t *testing.T) {
		clean, calls, ok := repairUnreadToolMarkup(s68UnparsedMarkup)
		if !ok {
			t.Fatal("s68 形状应可补全")
		}
		if clean != "Zig 默认链接缺 kernel32，显式加上 `-lkern" {
			t.Fatalf("剥离后正文 = %q", clean)
		}
		if len(calls) != 1 || calls[0].Name != "shell" {
			t.Fatalf("补全调用 = %+v", calls)
		}
		wantArgs := `{"command":"cd \"C:/Users/Administrator/Desktop/code\" && zig build-exe snake.zig -O ReleaseSafe -lc kernel32","description":"链接 kernel32 编译"}`
		if calls[0].ArgumentsJson != wantArgs {
			t.Fatalf("参数 JSON = %s, 期望 %s", calls[0].ArgumentsJson, wantArgs)
		}
		if calls[0].Id == "" {
			t.Fatal("补全调用缺少 Id")
		}
	})

	cases := []struct {
		name      string
		content   string
		wantClean string
		wantName  string
		wantArgs  string
	}{
		{"完整结构原样解析", "完成。\n<tool_call>\n<function=get_time>\n</function>\n</tool_call>", "完成。", "get_time", "{}"},
		{"裸 function 块补外层 tool_call", "看看：\n<function=shell>\n<parameter=command>\nls\n</parameter>\n</function>\n</tool_call>", "看看：", "shell", `{"command":"ls"}`},
		{"缺失全部闭合标签", "开始\n<tool_call>\n<function=shell>\n<parameter=command>\nls -la", "开始", "shell", `{"command":"ls -la"}`},
		{"参数间隐式闭合", "开始\n<function=shell>\n<parameter=command>\necho hi\n<parameter=description>\n打印\n</tool_call>", "开始", "shell", `{"command":"echo hi","description":"打印"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clean, calls, ok := repairUnreadToolMarkup(tc.content)
			if !ok {
				t.Fatalf("repairUnreadToolMarkup(%q) 失败", tc.content)
			}
			if clean != tc.wantClean {
				t.Fatalf("clean = %q, 期望 %q", clean, tc.wantClean)
			}
			if len(calls) != 1 || calls[0].Name != tc.wantName || calls[0].ArgumentsJson != tc.wantArgs {
				t.Fatalf("calls = %+v, 期望 %s %s", calls, tc.wantName, tc.wantArgs)
			}
		})
	}

	reject := []struct {
		name    string
		content string
	}{
		{"仅剩闭合标签", "执行：\n</function>\n</tool_call>"},
		{"末行孤立反引号", unrepairableMarkupTail},
		{"半截 function 标签缺少 >", "继续\n<tool_call>\n<function=shell"},
		{"裸 function 无参数无闭合", "继续\n<function=shell>"},
		{"块内夹杂正文", "说明 <tool_call> 然后继续写正文"},
	}
	for _, tc := range reject {
		t.Run("拒绝/"+tc.name, func(t *testing.T) {
			if _, calls, ok := repairUnreadToolMarkup(tc.content); ok {
				t.Fatalf("repairUnreadToolMarkup(%q) 应拒绝补全，却得到 %+v", tc.content, calls)
			}
		})
	}
}

// TestUnparsedToolMarkupRepairedAndExecuted 回归「残缺标记补全后直接执行」：S68 形状
// 不再早停也不再重试——剥离正文、补齐结构后执行 shell 调用，下一步模型收尾为 completed。
func TestUnparsedToolMarkupRepairedAndExecuted(t *testing.T) {
	a := newTestAgent(t)
	a.llmServiceID = 1
	a.toolServiceID = 1
	llm := &scriptedLLM{responses: []*proto.ChatResponse{
		{Content: s68UnparsedMarkup, FinishReason: "end_turn"},
		{Content: "编译完成，snake.exe 已生成。", FinishReason: "stop"},
	}}
	tools := &recordingToolClient{}
	a.llmClient = llm
	a.toolClient = tools

	var mu sync.Mutex
	var frames []*dsc.RunStreamResponse
	emit := func(f *dsc.RunStreamResponse) {
		mu.Lock()
		frames = append(frames, f)
		mu.Unlock()
	}

	res, err := a.runLoop(context.Background(), "用 zig 编译 snake.zig", nil, emit)
	if err != nil {
		t.Fatalf("runLoop: %v", err)
	}
	if res.Status != "success" {
		t.Fatalf("结果状态 = %s, 期望 success（补全执行后模型自然收尾）", res.Status)
	}
	if got := llm.callCount(); got != 2 {
		t.Fatalf("LLM 调用次数 = %d, 期望 2（补全执行无需重试提示）", got)
	}

	tools.mu.Lock()
	exec := append([]string(nil), tools.execTools...)
	tools.mu.Unlock()
	if len(exec) != 1 || exec[0] != "shell" {
		t.Fatalf("执行过的工具 = %v, 期望 [shell]（补全出的调用直接执行）", exec)
	}

	// 会话中第一条 assistant/message 应是剥离后的干净正文 + 补全出的 tool_use
	var repaired *session.AssistantMessageData
	for _, ev := range a.sess.Events() {
		if d, ok := ev.Data.(*session.AssistantMessageData); ok && d.Step == 1 {
			repaired = d
			break
		}
	}
	if repaired == nil {
		t.Fatal("未找到 step 1 的 assistant/message")
	}
	if strings.Contains(repaired.Content, "<tool_call>") || strings.Contains(repaired.Content, "</think>") {
		t.Fatalf("assistant 正文未剥离残留标记: %q", repaired.Content)
	}
	if len(repaired.ToolCalls) != 1 || repaired.ToolCalls[0].Name != "shell" {
		t.Fatalf("assistant tool_use = %+v", repaired.ToolCalls)
	}
	if !strings.Contains(repaired.ToolCalls[0].ArgumentsJson, "zig build-exe snake.zig") {
		t.Fatalf("补全参数 = %s", repaired.ToolCalls[0].ArgumentsJson)
	}

	// TUI 收到「已自动补全」通知帧，且本轮没有 tool_markup_retry 用户消息
	mu.Lock()
	notified := false
	for _, f := range frames {
		if strings.Contains(f.Output, "已自动补全未解析的工具调用") {
			notified = true
		}
	}
	mu.Unlock()
	if !notified {
		t.Fatal("未输出自动补全通知帧")
	}
	for _, ev := range a.sess.Events() {
		if d, ok := ev.Data.(*session.UserMessageData); ok && d.Source == "tool_markup_retry" {
			t.Fatal("补全成功路径不应注入 tool_markup_retry 提示")
		}
	}
	assertTurnClosed(t, a, "completed")
}

// TestUnparsedToolMarkupRetriesOnceThenSucceeds 回归「补不齐时重试 1 次」：首轮无法
// 补全的残留 → 注入 tool_markup_retry 提示重试一次，第二轮正常纯文本收尾才 completed。
func TestUnparsedToolMarkupRetriesOnceThenSucceeds(t *testing.T) {
	a := newTestAgent(t)
	a.llmServiceID = 1
	a.toolServiceID = 1
	llm := &scriptedLLM{responses: []*proto.ChatResponse{
		{Content: unrepairableMarkupTail, FinishReason: "end_turn"},
		{Content: "好的，直接给出回答。", FinishReason: "stop"},
	}}
	a.llmClient = llm
	a.toolClient = &mockToolClient{}

	var mu sync.Mutex
	var frames []*dsc.RunStreamResponse
	emit := func(f *dsc.RunStreamResponse) {
		mu.Lock()
		frames = append(frames, f)
		mu.Unlock()
	}

	res, err := a.runLoop(context.Background(), "用 zig 编译 snake.zig", nil, emit)
	if err != nil {
		t.Fatalf("runLoop: %v", err)
	}
	if res.Status != "success" {
		t.Fatalf("结果状态 = %s, 期望 success（重试后正常收尾）", res.Status)
	}
	if got := llm.callCount(); got != 2 {
		t.Fatalf("LLM 调用次数 = %d, 期望 2（仅重试 1 次）", got)
	}

	retries := 0
	for _, ev := range a.sess.Events() {
		if d, ok := ev.Data.(*session.UserMessageData); ok && d.Source == "tool_markup_retry" {
			retries++
			if !strings.Contains(d.Content, "未解析的工具调用标记") {
				t.Fatalf("重试提示内容未说明原因: %q", d.Content)
			}
		}
	}
	if retries != 1 {
		t.Fatalf("tool_markup_retry 消息数 = %d, 期望 1", retries)
	}

	mu.Lock()
	notified, errFrame := false, false
	for _, f := range frames {
		if strings.Contains(f.Output, "仅 1 次") && f.Status == "tool" {
			notified = true
		}
		if f.Status == "error" {
			errFrame = true
		}
	}
	mu.Unlock()
	if !notified {
		t.Fatal("未输出重试通知帧")
	}
	if errFrame {
		t.Fatal("重试成功路径不应输出 error 帧")
	}
	assertTurnClosed(t, a, "completed")
}

// TestUnparsedToolMarkupFailsAfterSingleRetry 回归「最多重试 1 次，失败就失败」：
// 模型持续输出无法补全的残留时，调用次数 = 1（初始）+ 1（重试），随后报
// 「工具调用解析失败」，回合以 tool-markup-unparsed 闭合（绝不静默 completed）。
func TestUnparsedToolMarkupFailsAfterSingleRetry(t *testing.T) {
	a := newTestAgent(t)
	a.llmServiceID = 1
	a.toolServiceID = 1
	llm := &scriptedLLM{responses: []*proto.ChatResponse{
		{Content: unrepairableMarkupTail, FinishReason: "end_turn"},
	}}
	a.llmClient = llm
	a.toolClient = &mockToolClient{}

	var mu sync.Mutex
	var frames []*dsc.RunStreamResponse
	emit := func(f *dsc.RunStreamResponse) {
		mu.Lock()
		frames = append(frames, f)
		mu.Unlock()
	}

	res, err := a.runLoop(context.Background(), "用 zig 编译 snake.zig", nil, emit)
	if err != nil {
		t.Fatalf("runLoop 不应返回 Go 错误: %v", err)
	}
	if res.Status != "error" {
		t.Fatalf("结果状态 = %s, 期望 error（工具调用解析失败）", res.Status)
	}
	if got := llm.callCount(); got != 2 {
		t.Fatalf("LLM 调用次数 = %d, 期望 2（初始 1 次 + 重试 1 次）", got)
	}

	mu.Lock()
	errFrame := false
	for _, f := range frames {
		if f.Status == "error" && strings.Contains(f.Error, "工具调用解析失败") {
			errFrame = true
		}
	}
	mu.Unlock()
	if !errFrame {
		t.Fatal("未输出「工具调用解析失败」error 帧")
	}

	for _, ev := range a.sess.Events() {
		if ev.Type == session.TurnEnd {
			if reason := ev.Data.(*session.TurnData).Reason; reason == "completed" {
				t.Fatal("工具标记残留不得静默按 completed 收轮")
			}
		}
	}
	assertTurnClosed(t, a, "tool-markup-unparsed")
}

// TestUnparsedToolMarkupSingleTurnRetriesOnceThenFails 单轮模式同样最多重试 1 次后
// 报错（非流式 emit=nil 路径覆盖），绝不以 completed 静默收轮。
func TestUnparsedToolMarkupSingleTurnRetriesOnceThenFails(t *testing.T) {
	a := newTestAgent(t)
	a.singleTurn = true
	a.llmServiceID = 1
	a.toolServiceID = 1
	llm := &scriptedLLM{responses: []*proto.ChatResponse{
		{Content: unrepairableMarkupTail, FinishReason: "end_turn"},
	}}
	a.llmClient = llm
	a.toolClient = &mockToolClient{}

	res, err := a.runLoop(context.Background(), "用 zig 编译 snake.zig", nil, nil)
	if err != nil {
		t.Fatalf("runLoop 不应返回 Go 错误: %v", err)
	}
	if res.Status != "error" {
		t.Fatalf("结果状态 = %s, 期望 error", res.Status)
	}
	if got := llm.callCount(); got != 2 {
		t.Fatalf("LLM 调用次数 = %d, 期望 2（仅重试 1 次）", got)
	}
	assertTurnClosed(t, a, "tool-markup-unparsed")
}

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"dsc/core"
)

// Send 是页面提交一条输入（普通消息或斜杆命令）。
//
// 普通消息：空闲时开启新一轮流式运行（帧经 dsc:frame 事件推送）；忙碌时实时注入
// 当前回合（对齐 TUI 的运行中注入）。斜杆命令在宿主侧执行，结果作为 system 帧返回。
func (h *Host) Send(ctx context.Context, text string) (SendResult, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return SendResult{}, nil
	}
	h.mu.Lock()
	ready := h.ready
	initErr := h.initErr
	h.mu.Unlock()
	if !ready {
		return SendResult{}, errors.New("宿主尚未就绪，请稍候")
	}
	if initErr != "" {
		return SendResult{}, errors.New(initErr)
	}

	if strings.HasPrefix(text, "/") {
		out, err := h.runSlash(ctx, text)
		if err != nil {
			h.emitSystem("错误: " + err.Error())
			return SendResult{}, nil
		}
		if out != "" {
			h.emitSystem(out)
		}
		return SendResult{}, nil
	}

	refs, failures := h.resolveRefs(text)
	var warns []string
	for _, ref := range refs {
		if strings.HasPrefix(ref, "dsc-img://") && !h.imageInputSupported() {
			warns = append(warns, "⚠️ 图片未随消息发送：当前模型不支持图像输入")
			break
		}
	}
	warns = append(warns, failures...)
	warning := strings.Join(warns, "\n")
	imageCount := 0
	for _, ref := range refs {
		if strings.HasPrefix(ref, "dsc-img://") {
			imageCount++
		}
	}

	h.mu.Lock()
	if h.busy {
		sendText := text
		if len(h.pendingWakeups) > 0 {
			sendText = strings.Join(h.pendingWakeups, "\n\n") + "\n\n" + text
			h.pendingWakeups = nil
		}
		agent := h.agent
		root := h.ctx
		h.mu.Unlock()
		if agent == nil {
			return SendResult{}, errors.New("agent 不可用")
		}
		if err := agent.InjectMessage(root, sendText, refs); err != nil {
			return SendResult{}, fmt.Errorf("注入失败: %w", err)
		}
		return SendResult{Injected: true, Warning: warning, Images: imageCount}, nil
	}
	sendText := text
	if len(h.pendingWakeups) > 0 {
		sendText = strings.Join(h.pendingWakeups, "\n\n") + "\n\n" + text
		h.pendingWakeups = nil
	}
	h.mu.Unlock()

	h.startTurn(sendText, refs, false)
	return SendResult{Warning: warning, Images: imageCount}, nil
}

// startTurn 开启一轮流式运行；忙碌或已关闭时返回 false（不消费输入）。
func (h *Host) startTurn(text string, images []string, wake bool) bool {
	h.mu.Lock()
	if h.closed || h.busy || h.agent == nil {
		h.mu.Unlock()
		return false
	}
	h.turnGen++
	gen := h.turnGen
	h.busy = true
	h.streaming = false
	h.runStart = time.Now()
	h.turnTokens = 0
	h.cacheHit = 0
	h.cacheMiss = 0
	h.lastUsageTurn = 0
	h.lastUsageStep = 0
	h.lastSeenTurn = 0
	h.lastSeenStep = 0
	h.stepStart = time.Time{}
	h.firstTokenAt = time.Time{}
	h.stepSettled = false
	h.decodeTPS = 0
	h.startTPS = 0
	agent := h.agent
	h.mu.Unlock()

	h.emitStateEvent()
	go h.runTurn(agent, gen, text, images, wake)
	return true
}

// isCurrent 报告代次 gen 的回合是否仍是当前回合（被中断/替换后作废）。
func (h *Host) isCurrent(gen int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.turnGen == gen && !h.closed
}

// runTurn 执行一轮 agent.RunStream 并把帧转发给页面。
func (h *Host) runTurn(agent core.Agent, gen int, text string, images []string, wake bool) {
	cctx, cancel := context.WithCancel(h.ctx)
	defer cancel()

	h.mu.Lock()
	if h.turnGen != gen || h.closed {
		h.mu.Unlock()
		return
	}
	h.turnCancel = cancel
	h.mu.Unlock()

	ch, err := agent.RunStream(cctx, text, images)
	if err != nil {
		if h.isCurrent(gen) {
			h.emitFrameEvent(Frame{Status: "error", Error: err.Error(), Wake: wake})
			h.finishTurn(gen)
		}
		return
	}
	if ch == nil {
		if h.isCurrent(gen) {
			h.emitFrameEvent(Frame{Status: "error", Error: "agent 返回了空输出流", Wake: wake})
			h.finishTurn(gen)
		}
		return
	}

	for {
		select {
		case <-cctx.Done():
			if h.isCurrent(gen) {
				h.finishTurn(gen)
			}
			return
		case f, ok := <-ch:
			if !ok {
				if h.isCurrent(gen) {
					h.finishTurn(gen)
				}
				return
			}
			if f == nil || !h.isCurrent(gen) {
				continue
			}
			if terminal := h.forwardFrame(gen, f, wake); terminal {
				return
			}
		}
	}
}

// forwardFrame 处理一帧：更新计量/回合状态，然后以 Frame 事件推给页面。
// 返回 true 表示已到终态帧（success/error），调用方结束读取循环。
func (h *Host) forwardFrame(gen int, f *core.RunStreamResponse, wake bool) bool {
	now := time.Now()
	ft, fs := int(f.Turn), int(f.Step)
	h.mu.Lock()
	// 轮/步编号变化 = 新步开始，重置步计时打点。
	if ft != h.lastSeenTurn || fs != h.lastSeenStep {
		if ft != 0 || fs != 0 {
			h.lastSeenTurn = ft
			h.lastSeenStep = fs
			h.stepStart = now
			h.firstTokenAt = time.Time{}
			h.stepSettled = false
		}
	}
	if ft != 0 {
		h.turn = ft
	}
	if fs != 0 {
		h.step = fs
	}

	terminal := false
	switch f.Status {
	case "step_start":
		if ft != 0 || fs != 0 {
			h.lastSeenTurn = ft
			h.lastSeenStep = fs
		}
		h.stepStart = now
		h.firstTokenAt = time.Time{}
		h.stepSettled = false
	case "todo":
		h.todoArgs = f.ToolArgs
	case "reasoning":
		if h.firstTokenAt.IsZero() {
			h.firstTokenAt = now
		}
		h.streaming = true
	case "streaming":
		if h.firstTokenAt.IsZero() {
			h.firstTokenAt = now
		}
		h.streaming = true
	case "tool":
		if f.Usage != nil {
			h.noteContextUsageLocked(f.Usage)
			h.trackTurnUsageLocked(f.Usage, f.Turn, f.Step)
			h.settleStepMetricsLocked(f.Usage, now)
		}
		if f.ToolName == "todo_write" && f.ToolResult != "" && f.Error == "" && f.ToolArgs != "" {
			h.todoArgs = f.ToolArgs
		}
		if f.ToolName == "job_output" && f.ToolResult != "" && jobOutputTerminal(f.ToolResult) {
			h.pendingWakeups = dropNoticeFor(h.pendingWakeups, jobIDFromToolArgs(f.ToolArgs))
		}
	case "success", "error":
		if f.Status == "success" && f.Usage != nil {
			h.noteContextUsageLocked(f.Usage)
			h.trackTurnUsageLocked(f.Usage, f.Turn, f.Step)
			h.settleStepMetricsLocked(f.Usage, now)
		}
		h.streaming = false
		h.busy = false
		h.turnCancel = nil
		terminal = true
	}

	out := Frame{
		Status:      f.Status,
		Output:      f.Output,
		Error:       f.Error,
		Reasoning:   f.Reasoning,
		ToolName:    f.ToolName,
		ToolArgs:    f.ToolArgs,
		ToolResult:  f.ToolResult,
		ToolView:    f.ToolView,
		Turn:        int(f.Turn),
		Step:        int(f.Step),
		Usage:       usageToDto(f.Usage),
		ContextUsed: h.usedTokens,
		DecodeTPS:   h.decodeTPS,
		StartTPS:    h.startTPS,
		Wake:        wake,
	}
	h.mu.Unlock()

	h.emitFrameEvent(out)
	if terminal {
		if h.turnGen == gen {
			h.emitStateEvent()
			h.tryWakeup()
		}
	}
	return terminal
}

// finishTurn 收尾一轮（仅对当前代生效）：清忙碌状态、广播状态并尝试唤醒排队通知。
func (h *Host) finishTurn(gen int) {
	h.mu.Lock()
	if h.turnGen != gen || h.closed {
		h.mu.Unlock()
		return
	}
	alreadyIdle := !h.busy
	h.busy = false
	h.streaming = false
	h.turnCancel = nil
	h.mu.Unlock()
	if !alreadyIdle {
		h.emitStateEvent()
	}
	h.tryWakeup()
}

// tryWakeup 空闲且队列里有待送达的完成通知时，自动开一轮隐藏输入的唤醒回合。
func (h *Host) tryWakeup() {
	h.mu.Lock()
	if h.closed || h.busy || len(h.pendingWakeups) == 0 {
		h.mu.Unlock()
		return
	}
	text := strings.Join(h.pendingWakeups, "\n\n")
	h.pendingWakeups = nil
	h.mu.Unlock()
	if !h.startTurn(text, nil, true) {
		h.mu.Lock()
		h.pendingWakeups = append([]string{text}, h.pendingWakeups...)
		h.mu.Unlock()
	}
}

// deliverNotice 送达一条后台/定时任务完成通知（对齐 TUI wakeup 语义）：
// 空闲时立即唤醒开一轮；忙碌时注入当前回合，注入失败回落到队列等待下次唤醒。
func (h *Host) deliverNotice(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.pendingWakeups = append(h.pendingWakeups, text)
	var batch string
	busy := h.busy
	if busy {
		batch = strings.Join(h.pendingWakeups, "\n\n")
		h.pendingWakeups = nil
	}
	agent := h.agent
	root := h.ctx
	h.mu.Unlock()

	if busy && batch != "" {
		if agent == nil {
			h.mu.Lock()
			h.pendingWakeups = append([]string{batch}, h.pendingWakeups...)
			h.mu.Unlock()
			return
		}
		if err := agent.InjectMessage(root, batch, nil); err != nil {
			h.mu.Lock()
			h.pendingWakeups = append([]string{batch}, h.pendingWakeups...)
			h.mu.Unlock()
		}
		return
	}
	h.tryWakeup()
}

// ===== 计量（与 TUI 同一口径） =====

func (h *Host) noteContextUsageLocked(u *core.Usage) {
	if u == nil {
		return
	}
	if h.mgr != nil {
		h.mgr.NoteContextUsage(h.sessionID, u, int(u.ContextTokens))
		if v := h.mgr.ContextTokens(h.sessionID); v > 0 {
			h.usedTokens = v
			return
		}
	}
	if u.PromptTokens > 0 {
		h.usedTokens = int(u.PromptTokens)
	} else if u.TotalTokens > 0 {
		h.usedTokens = int(u.TotalTokens)
	}
}

func (h *Host) trackTurnUsageLocked(u *core.Usage, turn, step int32) {
	if u == nil {
		return
	}
	if turn != 0 && (turn != int32(h.lastUsageTurn) || step != int32(h.lastUsageStep)) {
		if u.CompletionTokens > 0 {
			h.turnTokens += int(u.CompletionTokens)
		}
		h.lastUsageTurn = int(turn)
		h.lastUsageStep = int(step)
	}
	if u.PromptTokens > 0 || u.CacheReadInputTokens > 0 {
		h.cacheHit = int(u.CacheReadInputTokens)
		miss := int(u.PromptTokens - u.CacheReadInputTokens)
		if miss < 0 {
			miss = 0
		}
		h.cacheMiss = miss
	}
}

// minReliableMetricWindow 速率结算的最小可信窗口（对齐 TUI）：突发帧批不结算。
const minReliableMetricWindow = 250 * time.Millisecond

func (h *Host) settleStepMetricsLocked(u *core.Usage, now time.Time) {
	if u == nil || u.CompletionTokens <= 0 || h.stepSettled {
		return
	}
	if h.stepStart.IsZero() || h.firstTokenAt.IsZero() {
		return
	}
	total := now.Sub(h.stepStart).Seconds()
	if total < minReliableMetricWindow.Seconds() {
		return
	}
	decode := now.Sub(h.firstTokenAt).Seconds()
	if decode < minReliableMetricWindow.Seconds() {
		decode = total
	}
	if decode <= 0 || total <= 0 {
		return
	}
	h.stepSettled = true
	h.decodeTPS = float64(u.CompletionTokens) / decode
	if total >= decode {
		h.startTPS = float64(u.CompletionTokens) / total
	} else {
		h.startTPS = h.decodeTPS
	}
}

func usageToDto(u *core.Usage) *UsageDto {
	if u == nil {
		return nil
	}
	return &UsageDto{
		PromptTokens:             int(u.PromptTokens),
		CompletionTokens:         int(u.CompletionTokens),
		TotalTokens:              int(u.TotalTokens),
		CacheReadInputTokens:     int(u.CacheReadInputTokens),
		CacheCreationInputTokens: int(u.CacheCreationInputTokens),
		ContextTokens:            int(u.ContextTokens),
	}
}

// ===== 唤醒通知辅助（对齐 TUI wakeup.go） =====

func jobIDFromToolArgs(argsJSON string) string {
	var p struct {
		JobID string `json:"job_id"`
	}
	if json.Unmarshal([]byte(argsJSON), &p) != nil {
		return ""
	}
	return p.JobID
}

func jobOutputTerminal(result string) bool {
	for _, s := range []string{"[status: completed]", "[status: failed]", "[status: killed]"} {
		if strings.Contains(result, s) {
			return true
		}
	}
	return false
}

func dropNoticeFor(notices []string, jobID string) []string {
	if jobID == "" || len(notices) == 0 {
		return notices
	}
	kept := notices[:0]
	for _, n := range notices {
		if strings.Contains(n, "job "+jobID+" ") || strings.Contains(n, "job "+jobID+"\n") {
			continue
		}
		kept = append(kept, n)
	}
	return kept
}

// ===== @ 引用解析（对齐 TUI image_ref.go 的语义：图片→dsc-img，文本→dsc-txt） =====

var imageExtMIME = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".gif":  "image/gif",
	".webp": "image/webp",
}

const (
	defaultTextRefCapBytes = 1 << 20
	minTextRefCapBytes     = 1 << 16
	maxTextRefCapBytes     = 1 << 24
	textRefBudgetFraction  = 0.25
	textRefBytesPerToken   = 4
)

func (h *Host) imageInputSupported() bool {
	h.mu.Lock()
	mgr := h.mgr
	h.mu.Unlock()
	if mgr == nil {
		return true
	}
	return mgr.SupportsImageInput()
}

func (h *Host) textRefCapBytes() int64 {
	h.mu.Lock()
	w := h.contextWindow
	h.mu.Unlock()
	if w <= 0 {
		return defaultTextRefCapBytes
	}
	n := int(float64(w)*textRefBudgetFraction*textRefBytesPerToken + 0.5)
	if n < minTextRefCapBytes {
		n = minTextRefCapBytes
	}
	if n > maxTextRefCapBytes {
		n = maxTextRefCapBytes
	}
	return int64(n)
}

func (h *Host) resolveRefs(line string) (refs, failures []string) {
	wsRoot := h.workspaceRoot
	capBytes := h.textRefCapBytes()
	for _, p := range refPaths(line, wsRoot) {
		if ref, err := saveImageAttachment(p); err == nil {
			refs = append(refs, ref)
			continue
		} else if isImageExt(p) {
			failures = append(failures, "⚠️ 图片未解析: @"+p+"（"+err.Error()+"）")
			continue
		}
		if ref, err := saveTextAttachment(p, capBytes); err == nil {
			refs = append(refs, ref)
		}
	}
	return refs, failures
}

func pathExt(p string) string {
	_, f := core.PSplit(p)
	if i := strings.LastIndexByte(f, '.'); i >= 0 {
		return strings.ToLower(f[i:])
	}
	return ""
}

func isImageExt(p string) bool {
	_, ok := imageExtMIME[pathExt(p)]
	return ok
}

func refPaths(line, wsRoot string) []string {
	var paths []string
	seen := map[string]bool{}
	for _, tok := range splitRefTokens(line) {
		ref := strings.TrimSpace(strings.TrimPrefix(tok, "@"))
		ref = strings.Trim(ref, "\"'`，。！？,;")
		if ref == "" {
			continue
		}
		p := resolveRefPath(wsRoot, ref)
		if seen[p] {
			continue
		}
		seen[p] = true
		paths = append(paths, p)
	}
	return paths
}

func splitRefTokens(line string) []string {
	var toks []string
	for i := 0; i < len(line); i++ {
		if line[i] != '@' {
			continue
		}
		var b strings.Builder
		j := i + 1
		for j < len(line) {
			ch := line[j]
			if ch == '\\' && j+1 < len(line) && (line[j+1] == ' ' || line[j+1] == '\t') {
				b.WriteByte(line[j+1])
				j += 2
				continue
			}
			if isRefDelim(line[j:]) {
				break
			}
			b.WriteByte(ch)
			j++
		}
		if tok := strings.TrimRight(b.String(), "，。！？,;.!?)]}"); tok != "" {
			toks = append(toks, "@"+tok)
		}
		i = j - 1
	}
	return toks
}

func isRefDelim(s string) bool {
	switch s[0] {
	case ' ', '\t', '\n', '\r', '\f', ',', ';', '!', '?':
		return true
	}
	r, _ := utf8.DecodeRuneInString(s)
	switch r {
	case '，', '。', '！', '？', '；', '：':
		return true
	}
	return false
}

func resolveRefPath(wsRoot, ref string) string {
	if strings.HasPrefix(ref, "/workspace") || strings.HasPrefix(ref, "\\workspace") {
		rel := strings.TrimPrefix(strings.TrimPrefix(ref, "/workspace"), "\\workspace")
		rel = strings.TrimPrefix(rel, "/")
		rel = strings.ReplaceAll(rel, `\\`, "/")
		rel = strings.ReplaceAll(rel, "\\", "/")
		if wsRoot != "" {
			return core.PJoin(wsRoot, rel)
		}
		return core.PClean(rel)
	}
	if len(ref) > 0 && (ref[0] == '/' || (len(ref) > 1 && ref[1] == ':')) {
		return core.PClean(ref)
	}
	if wsRoot != "" {
		return core.PJoin(wsRoot, ref)
	}
	if abs, err := core.PAbs(ref); err == nil {
		return abs
	}
	return core.PClean(ref)
}

func saveImageAttachment(path string) (string, error) {
	if _, ok := imageExtMIME[pathExt(path)]; !ok {
		return "", os.ErrInvalid
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "", os.ErrNotExist
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return core.SaveImageAttachment(data)
}

func saveTextAttachment(path string, capBytes int64) (string, error) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return "", os.ErrNotExist
	}
	if info.Size() > capBytes {
		return "", os.ErrPermission
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return "", os.ErrInvalid
	}
	return core.SaveTextAttachment(data)
}

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"dsc/core"
	"dsc/session"
	"dsc/userquestions"

	"github.com/egoist/mygo"
)

// pendingAsk 是一次待回答的用户提问（审批 / 计划评审 / 工具提问共用）。
type pendingAsk struct {
	id     string
	answer chan *userquestions.Answer
	errCh  chan error
	done   bool
}

// Host 是页面通过 mygo 绑定的服务对象（服务名 Dsc）。
//
// 所有导出方法都会成为页面可调用的 RPC：返回类型必须只含纯数据 DTO（见 types.go）。
// 宿主内部状态（manager / agent / 流式回合 / 提问）都在锁内维护，事件经包级
// mygo.NewEvent 声明的 dsc:* 事件广播给页面。
type Host struct {
	win *mygo.Window

	mu sync.Mutex

	execDir         string
	dataDir         string
	configPath      string
	projectID       string
	registry        *projectRegistry
	probe           *probeCache
	legacyLayout    bool
	legacyDefaultID string
	switching       bool
	switchMu        sync.Mutex
	regMu           sync.Mutex
	workspaceRoot   string
	mode            string
	llmModel        string
	contextWindow   int
	historyLimit    int // 配置文件里的 history_injection（负值不注入、0 默认、N 条）
	historyShows    int
	supportsImages  bool
	plan            bool

	mgr    *core.Manager
	agent  core.Agent
	ctx    context.Context
	cancel context.CancelFunc

	ready   bool
	initErr string

	sessionID string

	// 回合与流式状态。
	busy          bool
	streaming     bool
	turn          int
	step          int
	turnGen       int
	turnCancel    context.CancelFunc
	runStart      time.Time
	stepStart     time.Time
	firstTokenAt  time.Time
	stepSettled   bool
	decodeTPS     float64
	startTPS      float64
	lastUsageTurn int
	lastUsageStep int
	lastSeenTurn  int
	lastSeenStep  int
	cacheHit      int
	cacheMiss     int
	turnTokens    int
	usedTokens    int
	todoArgs      string

	// 后台任务/定时任务完成通知的排队唤醒文本。
	pendingWakeups []string

	asks   map[string]*pendingAsk
	askSeq int

	closed bool
}

// NewHost 创建宿主对象（只初始化内存状态，不碰磁盘/不拉起插件）。
func NewHost() *Host {
	ctx, cancel := context.WithCancel(context.Background())
	return &Host{
		ctx:    ctx,
		cancel: cancel,
		mode:   core.ModeStandard,
		asks:   map[string]*pendingAsk{},
	}
}

// close 释放宿主资源（关闭事件回调里调用；可重复调用）。
func (h *Host) close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	cancel := h.cancel
	turnCancel := h.turnCancel
	mgr := h.mgr
	h.turnCancel = nil
	h.mu.Unlock()

	if turnCancel != nil {
		turnCancel()
	}
	if cancel != nil {
		cancel()
	}
	h.failAllAsks(&userquestions.Error{Code: userquestions.ErrAskAborted, Err: errors.New("窗口已关闭")})
	if mgr != nil {
		mgr.Shutdown()
	}
}

// ===== 事件广播 =====

func (h *Host) emitStateEvent() {
	st := h.State()
	h.mu.Lock()
	w := h.win
	h.mu.Unlock()
	if w != nil {
		if err := eventState.Emit(w, st); err == nil {
			return
		}
	}
	_ = eventState.Broadcast(st)
}

func (h *Host) emitFrameEvent(f Frame) {
	h.mu.Lock()
	w := h.win
	h.mu.Unlock()
	if w != nil {
		if err := eventFrame.Emit(w, f); err == nil {
			return
		}
	}
	_ = eventFrame.Broadcast(f)
}

func (h *Host) emitAskEvent(p AskPrompt) {
	h.mu.Lock()
	w := h.win
	h.mu.Unlock()
	if w != nil {
		if err := eventAsk.Emit(w, p); err == nil {
			return
		}
	}
	_ = eventAsk.Broadcast(p)
}

func (h *Host) emitAskClosedEvent(id, reason string) {
	c := AskClosed{ID: id, Reason: reason}
	h.mu.Lock()
	w := h.win
	h.mu.Unlock()
	if w != nil {
		if err := eventAskClosed.Emit(w, c); err == nil {
			return
		}
	}
	_ = eventAskClosed.Broadcast(c)
}

func (h *Host) emitNoticeEvent(n HostNotice) {
	h.mu.Lock()
	w := h.win
	h.mu.Unlock()
	if w != nil {
		if err := eventNotice.Emit(w, n); err == nil {
			return
		}
	}
	_ = eventNotice.Broadcast(n)
}

// emitSystem 把一条系统消息（斜杆命令结果、错误提示）作为流式帧推给页面。
func (h *Host) emitSystem(text string) {
	if strings.TrimSpace(text) == "" {
		return
	}
	h.emitFrameEvent(Frame{Status: "system", Output: text})
}

// ===== 状态快照与绑定方法 =====

// State 返回宿主状态完整快照（页面启动加载、事件触发时调用）。
func (h *Host) State() HostState {
	h.mu.Lock()
	st := HostState{
		Ready:          h.ready,
		Error:          h.initErr,
		Home:           h.execDir,
		WorkspaceRoot:  h.workspaceRoot,
		ModelName:      h.llmModel,
		Mode:           h.mode,
		ContextWindow:  h.contextWindow,
		UsedTokens:     h.usedTokens,
		SessionID:      h.sessionID,
		Plan:           h.plan,
		HistoryLimit:   h.historyLimit,
		SupportsImages: h.supportsImages,
		Busy:           h.busy,
		Turn:           h.turn,
		Step:           h.step,
	}
	mgr := h.mgr
	sid := h.sessionID
	switching := h.switching
	h.mu.Unlock()

	st.Switching = switching
	st.Projects, st.ActiveProjectID = h.projectsSnapshot()

	if mgr == nil {
		return st
	}
	if w := mgr.ContextWindow(); w > 0 {
		st.ContextWindow = w
	}
	st.Sandbox = sandboxPolicyName(mgr.GetSandboxPolicy())
	st.Approval = core.ApprovalPolicyName(mgr.GetSessionApprovalPolicy(sid))
	st.SupportsImages = mgr.SupportsImageInput()
	st.ReasoningEffort = mgr.ReasoningEffort()
	if v := mgr.ContextTokens(sid); v > 0 {
		st.UsedTokens = v
	}
	if summaries, err := mgr.ListSessions(); err == nil {
		for _, s := range summaries {
			st.Sessions = append(st.Sessions, SessionDto{
				ID:      s.ID,
				Events:  s.Events,
				Preview: s.Preview,
				Current: s.ID == sid,
			})
		}
	}
	modes := mgr.ListModes()
	if len(modes) == 0 {
		modes = []string{core.ModeMinimal, core.ModeStandard, core.ModeCreation}
	}
	for _, m := range modes {
		st.Modes = append(st.Modes, ModeDto{Name: m, Hint: modeHint(m)})
	}
	for _, c := range mgr.Commands() {
		st.Commands = append(st.Commands, CommandDto{Name: c.Name, Summary: c.Summary, Usage: c.Usage})
	}
	return st
}

// History 返回当前会话可显示的历史回放条目（直接读会话存档派生）。
func (h *Host) History() HistoryDto {
	h.mu.Lock()
	mgr := h.mgr
	sid := h.sessionID
	h.mu.Unlock()
	if mgr == nil || sid == "" {
		return HistoryDto{}
	}
	var out HistoryDto
	st, err := session.NewStore(mgr.SessionDir())
	if err != nil {
		return out
	}
	sess, err := st.Load(sid)
	if err != nil || sess == nil {
		return out
	}
	for _, m := range sess.DeriveMessages() {
		switch m.GetRole() {
		case "user", "assistant":
			if strings.TrimSpace(m.GetContent()) != "" {
				out.Messages = append(out.Messages, HistoryMessage{Role: m.GetRole(), Content: m.GetContent()})
			}
			for _, tc := range m.GetToolCalls() {
				out.Messages = append(out.Messages, HistoryMessage{
					Role:     "tool",
					Kind:     core.DebugKindToolCall,
					ToolName: tc.GetName(),
					ToolArgs: tc.GetArgumentsJson(),
				})
			}
		case "tool":
			out.Messages = append(out.Messages, HistoryMessage{
				Role:    "tool",
				Kind:    core.DebugKindToolResult,
				Content: m.GetContent(),
				IsError: toolResultIsError(m.GetContent()),
			})
		}
	}
	out.Initial = len(out.Messages)
	return out
}

// toolResultIsError 判定工具结果是否失败：尾部附 [exit_code: N]，N != 0 即失败。
func toolResultIsError(content string) bool {
	const marker = "[exit_code: "
	i := strings.LastIndex(content, marker)
	if i < 0 {
		return false
	}
	rest := content[i+len(marker):]
	end := strings.IndexByte(rest, ']')
	if end < 0 {
		return false
	}
	return strings.TrimSpace(rest[:end]) != "0"
}

// Interrupt 中断当前回合（对应 TUI Ctrl+C）；返回是否确实有回合被中断。
func (h *Host) Interrupt() bool {
	h.mu.Lock()
	if !h.busy {
		h.mu.Unlock()
		return false
	}
	cancel := h.turnCancel
	h.turnGen++ // 旧代残留帧一律作废
	h.busy = false
	h.streaming = false
	h.turnCancel = nil
	h.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	h.emitFrameEvent(Frame{Status: "error", Error: "已中断当前回合"})
	h.emitStateEvent()
	return true
}

// Answer 提交页面对一次提问的回答。
func (h *Host) Answer(id string, ans AskAnswer) error {
	h.mu.Lock()
	p := h.asks[id]
	if p == nil || p.done {
		h.mu.Unlock()
		return fmt.Errorf("提问 %s 不存在或已关闭", id)
	}
	p.done = true
	delete(h.asks, id)
	h.mu.Unlock()

	out := &userquestions.Answer{Answers: make([]userquestions.AnswerItem, 0, len(ans.Answers))}
	for _, it := range ans.Answers {
		out.Answers = append(out.Answers, userquestions.AnswerItem{
			ID:       it.ID,
			Selected: append([]string(nil), it.Selected...),
			Custom:   it.Custom,
		})
	}
	select {
	case p.answer <- out:
	default:
	}
	return nil
}

// DismissAsk 取消一次待回答的提问（用户关闭弹层）。
func (h *Host) DismissAsk(id string) error {
	h.mu.Lock()
	p := h.asks[id]
	if p == nil || p.done {
		h.mu.Unlock()
		return nil
	}
	p.done = true
	delete(h.asks, id)
	h.mu.Unlock()
	select {
	case p.errCh <- &userquestions.Error{Code: userquestions.ErrCanceled, Err: errors.New("用户取消了提问")}:
	default:
	}
	return nil
}

func (h *Host) failAllAsks(err error) {
	h.mu.Lock()
	list := make([]*pendingAsk, 0, len(h.asks))
	for id, p := range h.asks {
		if !p.done {
			p.done = true
			list = append(list, p)
		}
		delete(h.asks, id)
	}
	h.mu.Unlock()
	for _, p := range list {
		select {
		case p.errCh <- err:
		default:
		}
	}
}

// askProvider 是注册给 Manager 的用户提问通道：把提问推给页面并阻塞等待页面回答。
func (h *Host) askProvider(ctx context.Context, req *userquestions.Request) (*userquestions.Answer, error) {
	if req == nil || len(req.Questions) == 0 {
		return nil, &userquestions.Error{Code: userquestions.ErrEmptyQuestions, Err: errors.New("没有任何问题")}
	}

	h.mu.Lock()
	h.askSeq++
	id := fmt.Sprintf("ask-%d", h.askSeq)
	p := &pendingAsk{
		id:     id,
		answer: make(chan *userquestions.Answer, 1),
		errCh:  make(chan error, 1),
	}
	h.asks[id] = p
	h.mu.Unlock()

	kind := "question"
	prompt := AskPrompt{ID: id, Kind: kind, Questions: make([]AskQuestion, 0, len(req.Questions))}
	for _, q := range req.Questions {
		if q.ID == "approval" || strings.EqualFold(q.Header, "Approval") || (q.Intent != nil && q.Intent.Kind == "plan-review") {
			switch {
			case q.ID == "approval" || strings.EqualFold(q.Header, "Approval"):
				prompt.Kind = "approval"
			default:
				prompt.Kind = "plan-review"
			}
		}
		aq := AskQuestion{
			ID:          q.ID,
			Question:    q.Question,
			Detail:      q.Detail,
			Header:      q.Header,
			MultiSelect: q.MultiSelect,
		}
		for _, o := range q.Options {
			aq.Options = append(aq.Options, AskOption{Label: o.Label, Description: o.Description})
		}
		if q.Intent != nil {
			aq.IntentKind = q.Intent.Kind
			aq.Approve = q.Intent.Approve
		}
		prompt.Questions = append(prompt.Questions, aq)
	}
	h.emitAskEvent(prompt)

	reason := "closed"
	defer func() {
		h.mu.Lock()
		delete(h.asks, id)
		h.mu.Unlock()
		h.emitAskClosedEvent(id, reason)
	}()

	select {
	case ans := <-p.answer:
		reason = "answered"
		return ans, nil
	case e := <-p.errCh:
		reason = "canceled"
		return nil, e
	case <-ctx.Done():
		reason = "aborted"
		return nil, &userquestions.Error{Code: userquestions.ErrAskAborted, Err: ctx.Err()}
	}
}

// ===== 会话 =====

// NewSession 新建一个会话并切换过去。
func (h *Host) NewSession() (string, error) {
	h.mu.Lock()
	mgr := h.mgr
	busy := h.busy
	h.mu.Unlock()
	if mgr == nil {
		return "", errors.New("插件管理器不可用")
	}
	if busy {
		return "", errors.New("当前回合进行中，请先中断再新建会话")
	}
	id, err := mgr.CreateSession()
	if err != nil {
		return "", err
	}
	if err := h.SwitchSession(id); err != nil {
		return "", err
	}
	return id, nil
}

// SwitchSession 切换当前会话。
func (h *Host) SwitchSession(id string) error {
	id = strings.TrimSpace(id)
	h.mu.Lock()
	mgr := h.mgr
	agent := h.agent
	busy := h.busy
	root := h.ctx
	h.mu.Unlock()
	if mgr == nil || agent == nil {
		return errors.New("插件管理器不可用")
	}
	if busy {
		return errors.New("当前回合进行中，请先中断再切换会话")
	}
	if id == "" {
		return errors.New("会话 id 不能为空")
	}
	if !session.ValidID(id) {
		return errors.New("会话 id 非法")
	}
	if err := agent.SwitchSession(root, id); err != nil {
		return fmt.Errorf("切换会话失败: %w", err)
	}
	h.mu.Lock()
	h.sessionID = id
	h.usedTokens = mgr.ContextTokens(id)
	h.todoArgs = ""
	h.mu.Unlock()
	h.rememberSession(id)
	h.emitStateEvent()
	return nil
}

// DeleteSession 删除一个会话（不允许删除当前会话）。
func (h *Host) DeleteSession(id string) error {
	id = strings.TrimSpace(id)
	h.mu.Lock()
	mgr := h.mgr
	sid := h.sessionID
	busy := h.busy
	h.mu.Unlock()
	if mgr == nil {
		return errors.New("插件管理器不可用")
	}
	if busy {
		return errors.New("当前回合进行中，请先中断再删除会话")
	}
	if id == "" {
		return errors.New("会话 id 不能为空")
	}
	if !session.ValidID(id) {
		return errors.New("会话 id 非法")
	}
	if id == sid {
		return errors.New("不能删除当前会话，请先切换到其它会话")
	}
	if err := mgr.DeleteSession(id); err != nil {
		return err
	}
	h.emitStateEvent()
	return nil
}

// ===== 模式 / 策略 / 设置 =====

// SetMode 切换工作模式（preset），并写回配置文件。
func (h *Host) SetMode(mode string) error {
	mode = strings.TrimSpace(mode)
	if mode == "" || strings.ContainsAny(mode, " \t\n") {
		return errors.New("用法: /mode <name>（name 来自 config/presets/<name>.yaml）")
	}
	h.mu.Lock()
	mgr := h.mgr
	h.mu.Unlock()
	if mgr == nil {
		return errors.New("插件管理器不可用")
	}
	if err := mgr.SwitchMode(mode); err != nil {
		return fmt.Errorf("切换模式失败: %w", err)
	}
	h.mu.Lock()
	h.mode = mode
	configPath := h.configPath
	h.mu.Unlock()
	h.emitStateEvent()
	if configPath != "" {
		if err := core.UpdateMode(mode, configPath); err != nil {
			return fmt.Errorf("保存配置失败: %w", err)
		}
	}
	return nil
}

// SetSandbox 切换沙箱策略（read-only / workspace-write / full-access，兼容 on/workspace/off）。
func (h *Host) SetSandbox(policy string) error {
	arg := strings.TrimSpace(strings.ToLower(policy))
	var p core.SandboxPolicy
	switch arg {
	case "", "on", "read-only", "readonly":
		p = core.SandboxReadOnly
	case "workspace", "workspace-write":
		p = core.SandboxWorkspaceWrite
	case "off", "full-access", "full", "full_access":
		p = core.SandboxFullAccess
	default:
		return errors.New("用法: /sandbox read-only | workspace | full-access（on/off 为 read-only/full-access 别名）")
	}
	h.mu.Lock()
	mgr := h.mgr
	h.mu.Unlock()
	if mgr == nil {
		return errors.New("插件管理器不可用")
	}
	mgr.SetSandboxPolicy(p)
	h.emitStateEvent()
	return nil
}

// SetApproval 切换当前会话审批策略（ask / never，兼容 on/off）。
func (h *Host) SetApproval(policy string) error {
	arg := strings.TrimSpace(strings.ToLower(policy))
	var p core.ApprovalPolicy
	switch arg {
	case "", "on", "ask":
		p = core.ApprovalAsk
	case "off", "never":
		p = core.ApprovalNever
	default:
		return errors.New("用法: /approval ask | never（on/off 为 ask/never 别名）")
	}
	h.mu.Lock()
	mgr := h.mgr
	sid := h.sessionID
	h.mu.Unlock()
	if mgr == nil {
		return errors.New("插件管理器不可用")
	}
	mgr.SetSessionApprovalPolicy(sid, p)
	h.emitStateEvent()
	return nil
}

// SetReasoningEffort 切换思考强度（DSC_REASONING_EFFORT：none/minimal/low/medium/
// high/max，空串恢复默认）：写回 config.yaml 并热重载活动 LLM 插件，即时生效。
func (h *Host) SetReasoningEffort(effort string) error {
	h.mu.Lock()
	mgr := h.mgr
	busy := h.busy
	h.mu.Unlock()
	if mgr == nil {
		return errors.New("插件管理器不可用")
	}
	if busy {
		return errors.New("当前回合运行中，请等待本轮结束后再切换思考强度")
	}
	if err := mgr.SetReasoningEffort(effort); err != nil {
		return err
	}
	h.emitStateEvent()
	return nil
}

// SetPlan 进入/退出 plan 模式。
func (h *Host) SetPlan(on bool) error {
	h.mu.Lock()
	agent := h.agent
	root := h.ctx
	h.mu.Unlock()
	if agent == nil {
		return errors.New("agent 不可用")
	}
	if err := agent.SetPlanMode(root, on); err != nil {
		if on {
			return fmt.Errorf("进入 plan 模式失败: %w", err)
		}
		return fmt.Errorf("退出 plan 模式失败: %w", err)
	}
	h.mu.Lock()
	h.plan = on
	h.mu.Unlock()
	h.emitStateEvent()
	return nil
}

// SetHistoryLimit 设置从存档恢复的历史注入条数（负值不注入、0 默认不限制、N 最近 N 条），
// 并持久化到配置。
func (h *Host) SetHistoryLimit(count int) error {
	h.mu.Lock()
	agent := h.agent
	mgr := h.mgr
	root := h.ctx
	h.mu.Unlock()
	if agent == nil {
		return errors.New("agent 不可用")
	}
	if err := agent.SetHistoryInjection(root, count); err != nil {
		return fmt.Errorf("设置失败: %w", err)
	}
	persistNote := ""
	if mgr != nil {
		if err := mgr.SetHistoryInjectionConfig(count); err != nil {
			persistNote = fmt.Sprintf("\n（已生效，但持久化到配置失败: %v）", err)
		}
	}
	h.mu.Lock()
	h.historyLimit = count
	h.mu.Unlock()
	h.emitStateEvent()
	if persistNote != "" {
		return errors.New(strings.TrimSpace(persistNote))
	}
	return nil
}

// ===== 插件命令 / 帮助 =====

// RunCommand 执行插件声明的斜杆命令（按声明分发）。
func (h *Host) RunCommand(ctx context.Context, name, args string) (CommandResultDto, error) {
	h.mu.Lock()
	mgr := h.mgr
	h.mu.Unlock()
	if mgr == nil {
		return CommandResultDto{}, errors.New("插件管理器不可用")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	text, err := mgr.RunCommand(cctx, name, args)
	if err != nil {
		return CommandResultDto{Name: name, Text: text}, err
	}
	return CommandResultDto{Name: name, Text: text}, nil
}

// PickImage 打开系统文件选择框挑选一张图片（png/jpg/jpeg/gif/webp），
// 返回所选文件的绝对路径；用户取消时返回空串。页面据此在输入框插入 `@路径`。
func (h *Host) PickImage() (string, error) {
	h.mu.Lock()
	w := h.win
	h.mu.Unlock()
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent: w,
		Title:  "选择图片",
		Filters: []mygo.FileFilter{{
			Name:       "图片",
			Extensions: []string{"png", "jpg", "jpeg", "gif", "webp"},
			MIMETypes:  []string{"image/png", "image/jpeg", "image/gif", "image/webp"},
		}},
	})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil
	}
	return paths[0], nil
}

// Help 返回页面 /help 的内置帮助文本。
func (h *Host) Help() HelpDto {
	h.mu.Lock()
	mgr := h.mgr
	h.mu.Unlock()
	modes := []string{core.ModeMinimal, core.ModeStandard, core.ModeCreation}
	if mgr != nil {
		if ms := mgr.ListModes(); len(ms) > 0 {
			modes = ms
		}
	}
	lines := []string{
		"对话与输入:",
		"  Enter        发送消息（Shift+Enter 换行）",
		"  @             选择图片插入引用（也可把图片文件直接拖入窗口）",
		"  @路径         手动引用图片或文本文件（内容自动写入附件库）",
		"  会话进行中继续发送消息会实时注入当前回合",
		"  回合进行中可点击停止按钮中断当前回合",
		"",
		"斜杆命令:",
		"  /help        显示本帮助",
		"  /clear       清空当前屏幕显示（不删会话记录）",
		"  /skills      列出内置与外置技能",
		"  /sessions    列出会话；/session <id|new|default>、/session delete <id>",
		"  /export      导出当前会话为 Markdown",
		"  /plan on|off 进入/退出 plan 模式",
		"  /config [name|list]  查看或切换配置档",
		"  /plugins     插件列表；/plugin <list|install|remove|upgrade|load|unload|help>",
		"  /crons       列出定时任务；/cron add [--notify] <cron(5 段)> <prompt>、remove、on/off、notify",
		"  /jobs [list|output <id>|kill <id> [reason]]  后台任务管理",
		"  /sandbox read-only | workspace | full-access",
		"  /approval ask | never",
		"  /settings history <N|off|unlimited>",
		"  /quit 或 /exit 退出应用",
		"",
		"模式（来自 config/presets/<name>.yaml）:",
	}
	for _, m := range modes {
		lines = append(lines, "  /mode "+m+"  "+modeHint(m))
	}
	return HelpDto{Text: strings.Join(lines, "\n")}
}

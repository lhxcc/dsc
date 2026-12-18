package main

// 桌面宿主与页面之间的数据契约（DTO）。
//
// 全部字段显式打 json 标签：mygo generate 以这些标签生成 TypeScript 接口，
// 页面侧的类型完全由此驱动。边界上只放纯数据（不带方法、通道、函数），
// 宿主内部类型（core/jobs/cron/userquestions 等）在 host 层转换后送出。

// HostState 是宿主当前状态的完整快照；页面加载、切换会话/模式/策略、
// 回合结束后都会拿到一份最新快照。
type HostState struct {
	Ready         bool   `json:"ready"`
	Error         string `json:"error,omitempty"`
	Home          string `json:"home"`
	WorkspaceRoot string `json:"workspaceRoot"`
	ModelName     string `json:"modelName"`
	// ReasoningEffort 是活动 LLM 插件当前生效的思考强度（DSC_REASONING_EFFORT）：
	// none/minimal/low/medium/high/max，空串表示未设置（插件默认）。
	ReasoningEffort string       `json:"reasoningEffort"`
	Mode            string       `json:"mode"`
	ContextWindow   int          `json:"contextWindow"`
	UsedTokens      int          `json:"usedTokens"`
	SessionID       string       `json:"sessionId"`
	Sessions        []SessionDto `json:"sessions"`
	ActiveProjectID string       `json:"activeProjectId"`
	Projects        []ProjectDto `json:"projects"`
	Switching       bool         `json:"switching"`
	Modes           []ModeDto    `json:"modes"`
	Sandbox         string       `json:"sandbox"`
	Approval        string       `json:"approval"`
	Plan            bool         `json:"plan"`
	HistoryLimit    int          `json:"historyLimit"`
	SupportsImages  bool         `json:"supportsImages"`
	Busy            bool         `json:"busy"`
	Turn            int          `json:"turn"`
	Step            int          `json:"step"`
	Commands        []CommandDto `json:"commands"`
}

// SessionDto 是一个会话的摘要（对齐核心 SessionSummary）。
type SessionDto struct {
	ID      string `json:"id"`
	Events  int    `json:"events"`
	Preview string `json:"preview,omitempty"`
	Current bool   `json:"current"`
}

// ProjectDto 是一个项目的展示快照。Available 实时反映 Path 是否仍是可用目录，
// 失效项目在页面上提供「重新定位 / 移除」而不是静默消失。
type ProjectDto struct {
	ID           string `json:"id"`
	Path         string `json:"path"`
	Name         string `json:"name"`
	Pinned       bool   `json:"pinned"`
	LastOpenedAt int64  `json:"lastOpenedAt"`
	Current      bool   `json:"current"`
	Available    bool   `json:"available"`
}

// ModeDto 是一个可切换的工作模式（preset）及其中文提示。
type ModeDto struct {
	Name string `json:"name"`
	Hint string `json:"hint"`
}

// CommandDto 是插件声明的斜杆命令（只按声明分发，不认插件名）。
type CommandDto struct {
	Name    string `json:"name"`
	Summary string `json:"summary,omitempty"`
	Usage   string `json:"usage,omitempty"`
}

// Frame 是转发给页面的流式帧（由 core.RunStreamResponse 投影而来，
// 附带宿主回读后的上下文占用）。
type Frame struct {
	Status      string    `json:"status"`
	Output      string    `json:"output,omitempty"`
	Error       string    `json:"error,omitempty"`
	Reasoning   string    `json:"reasoning,omitempty"`
	ToolName    string    `json:"toolName,omitempty"`
	ToolArgs    string    `json:"toolArgs,omitempty"`
	ToolResult  string    `json:"toolResult,omitempty"`
	ToolView    string    `json:"toolView,omitempty"`
	Turn        int       `json:"turn,omitempty"`
	Step        int       `json:"step,omitempty"`
	Usage       *UsageDto `json:"usage,omitempty"`
	ContextUsed int       `json:"contextUsed,omitempty"`
	// DecodeTPS/StartTPS 是宿主按本步用时结算的速率读数（词元/秒）：
	// 每秒 = 输出词元 ÷ 解码时长（首 token → 结算），初速 = 输出词元 ÷ 全程时长。
	DecodeTPS float64 `json:"decodeTps,omitempty"`
	StartTPS  float64 `json:"startTps,omitempty"`
	// Wake 标记本帧来自「后台任务/定时任务完成唤醒」开的隐藏轮：
	// 页面不渲染用户气泡，只渲染模型输出。
	Wake bool `json:"wake,omitempty"`
}

// UsageDto 是一次 LLM 调用的 token 用量（对齐 core.Usage）。
type UsageDto struct {
	PromptTokens             int `json:"promptTokens"`
	CompletionTokens         int `json:"completionTokens"`
	TotalTokens              int `json:"totalTokens"`
	CacheReadInputTokens     int `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int `json:"cacheCreationInputTokens"`
	ContextTokens            int `json:"contextTokens"`
}

// SendResult 是一次用户提交的结果：忙碌时消息被实时注入当前回合，
// Warning 非空时页面应在用户气泡下追加系统提示。
type SendResult struct {
	Injected bool   `json:"injected"`
	Warning  string `json:"warning,omitempty"`
	Images   int    `json:"images"`
}

// HistoryMessage 是历史回放中的一条（对齐 core.AgentDebugMessage 的可显示子集）。
type HistoryMessage struct {
	Role     string `json:"role"`
	Content  string `json:"content"`
	Kind     string `json:"kind,omitempty"`
	ToolName string `json:"toolName,omitempty"`
	ToolArgs string `json:"toolArgs,omitempty"`
	IsError  bool   `json:"isError,omitempty"`
}

// HistoryDto 是当前会话的可显示历史。
type HistoryDto struct {
	Messages []HistoryMessage `json:"messages"`
	Initial  int              `json:"initial"`
}

// AskOption 是提问的一个可选项。
type AskOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// AskQuestion 是提交给用户的一个问题。
type AskQuestion struct {
	ID          string      `json:"id"`
	Question    string      `json:"question"`
	Detail      string      `json:"detail,omitempty"`
	Header      string      `json:"header,omitempty"`
	Options     []AskOption `json:"options"`
	MultiSelect bool        `json:"multiSelect"`
	IntentKind  string      `json:"intentKind,omitempty"`
	Approve     string      `json:"approve,omitempty"`
}

// AskPrompt 是一次待回答的提问（审批/计划评审/工具提问共用同一通道）。
type AskPrompt struct {
	ID        string        `json:"id"`
	Kind      string        `json:"kind"` // "approval" | "plan-review" | "question"
	Questions []AskQuestion `json:"questions"`
}

// AskAnswerItem 是一个问题的回答。
type AskAnswerItem struct {
	ID       string   `json:"id"`
	Selected []string `json:"selected"`
	Custom   string   `json:"custom,omitempty"`
}

// AskAnswer 是一次提问的完整回答。
type AskAnswer struct {
	Answers []AskAnswerItem `json:"answers"`
}

// AskClosed 表示一次提问已被宿主撤销（回合被中断/超时），页面应关闭覆盖层。
type AskClosed struct {
	ID     string `json:"id"`
	Reason string `json:"reason,omitempty"`
}

// HostNotice 是宿主推给页面的瞬时提示（后台任务/定时任务完成等）。
type HostNotice struct {
	Kind  string `json:"kind"` // "job" | "cron" | "info"
	Title string `json:"title"`
	Text  string `json:"text,omitempty"`
}

// PluginDto 是插件管理列表中的一行。
type PluginDto struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	State   string `json:"state"`
	Enabled bool   `json:"enabled"`
}

// PluginAdminResult 是插件管理子命令的执行结果。
type PluginAdminResult struct {
	Sub     string      `json:"sub"`
	Text    string      `json:"text,omitempty"`
	Plugins []PluginDto `json:"plugins"`
	Count   int         `json:"count"`
	Note    string      `json:"note,omitempty"`
}

// JobDto 是后台任务快照（时间以 RFC3339 字符串送出，零值留空）。
type JobDto struct {
	ID               string `json:"id"`
	Kind             string `json:"kind"`
	Label            string `json:"label"`
	OutputLimitBytes int    `json:"outputLimitBytes"`
	Owner            string `json:"owner"`
	Status           string `json:"status"`
	Detail           string `json:"detail,omitempty"`
	StartedAt        string `json:"startedAt,omitempty"`
	FinishedAt       string `json:"finishedAt,omitempty"`
	Reported         bool   `json:"reported"`
	Awaited          bool   `json:"awaited"`
}

// JobReadDto 是一次 job_output 读取结果。
type JobReadDto struct {
	Text         string `json:"text,omitempty"`
	Partial      string `json:"partial,omitempty"`
	PartialBytes int64  `json:"partialBytes"`
	Streaming    bool   `json:"streaming"`
	Tailable     bool   `json:"tailable"`
	LastActivity string `json:"lastActivity,omitempty"`
	Snapshot     JobDto `json:"snapshot"`
}

// KillResultDto 是取消后台任务的结果。
type KillResultDto struct {
	Message string `json:"message"`
	Killed  bool   `json:"killed"`
}

// CronDto 是一个定时任务。
type CronDto struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Cron          string `json:"cron"`
	Prompt        string `json:"prompt"`
	Enabled       bool   `json:"enabled"`
	Notify        bool   `json:"notify"`
	MaxIterations int    `json:"maxIterations"`
	CreatedAt     string `json:"createdAt,omitempty"`
	LastRunAt     string `json:"lastRunAt,omitempty"`
	LastStatus    string `json:"lastStatus,omitempty"`
	LastOutput    string `json:"lastOutput,omitempty"`
	LastError     string `json:"lastError,omitempty"`
}

// SkillDto 是一个技能条目。
type SkillDto struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// SkillSection 是内置/外置技能分组。
type SkillSection struct {
	Title string     `json:"title"`
	Items []SkillDto `json:"items"`
}

// SkillsDto 是技能列表。
type SkillsDto struct {
	Sections []SkillSection `json:"sections"`
	Total    int            `json:"total"`
}

// ConfigProfileDto 是一个可切换的配置档。
type ConfigProfileDto struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Modified string `json:"modified"`
	Active   bool   `json:"active"`
}

// ConfigProfilesDto 是配置档列表。
type ConfigProfilesDto struct {
	Profiles []ConfigProfileDto `json:"profiles"`
}

// ConfigSwitchDto 是切换配置档的结果。
type ConfigSwitchDto struct {
	Name    string `json:"name"`
	Backup  string `json:"backup,omitempty"`
	Message string `json:"message,omitempty"`
}

// HelpDto 是页面 /help 的内置帮助文本。
type HelpDto struct {
	Text string `json:"text"`
}

// CommandResultDto 是插件斜杆命令的执行结果。
type CommandResultDto struct {
	Name string `json:"name"`
	Text string `json:"text,omitempty"`
}

// Package boot 收集 DSC 宿主启动期的共享装配逻辑：LLM 环境变量分组读取、
// 上下文窗口/输出预算探测、配置加载、工作区根解析、插件发现与合并配置注入。
//
// 主程序（TUI / -input）与桌面宿主（desktop/）共用本包，保证两个入口对
// 「窗口怎么定、模型名怎么解析、插件怎么合并、哪些 env 注入插件」口径一致。
// 本包不做 os.Exit 或交互 I/O：失败一律返回 error，由调用方决定如何呈现。
package boot

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"dsc/core"
	"gopkg.in/yaml.v3"
)

// DefaultContextWindow 未配置且探测失败时使用的默认上下文窗口大小：128K（按 1024 计）。
const DefaultContextWindow = 128 * 1024

// EnvGroupPreferDSC 判断某 provider 的一组 LLM env 键（API_KEY/BASE_URL/MODEL）
// 是否任一以 DSC_ 前缀存在；存在则整组采用 DSC_ 前缀（与 sdk.LoadLLMConfig 一致），
// 禁止 DSC_ 与非 DSC_ 变量混用。三者必须作为一个整体决定前缀。
func EnvGroupPreferDSC(env map[string]string, prefix string) bool {
	for _, suf := range []string{"API_KEY", "BASE_URL", "MODEL"} {
		// 键名必须与 GroupEnv 同构：DSC_<PROVIDER>_<SUFFIX>。此前漏了下划线
		//（拼出 DSC_OPENAIAPI_KEY），函数恒为 false——DSC_ 前缀的配置永远读不到，
		// 一律回退旧名（模型名解析因此常年落到兜底值）。
		if v, ok := env["DSC_"+prefix+"_"+suf]; ok && v != "" {
			return true
		}
	}
	return false
}

// GroupEnv 按既定前缀（useDSC）从 env 映射取某 provider 的 suffix 键。
func GroupEnv(env map[string]string, prefix string, useDSC bool, suffix string) string {
	name := prefix + "_" + suffix
	if useDSC {
		name = "DSC_" + name
	}
	return env[name]
}

// OSEnvGroupPreferDSC 同 EnvGroupPreferDSC，但针对进程环境变量。
func OSEnvGroupPreferDSC(prefix string) bool {
	for _, suf := range []string{"API_KEY", "BASE_URL", "MODEL"} {
		if os.Getenv("DSC_"+prefix+"_"+suf) != "" {
			return true
		}
	}
	return false
}

// OSGroupEnv 按既定前缀（useDSC）从进程环境取某 provider 的 suffix 键。
func OSGroupEnv(prefix string, useDSC bool, suffix string) string {
	name := prefix + "_" + suffix
	if useDSC {
		name = "DSC_" + name
	}
	return strings.TrimSpace(os.Getenv(name))
}

// ContextProbePaths 按探测顺序列出会尝试的 URL（相对 base_url），仅供诊断/测试。
//
// 三种形态都要覆盖（实测都遇过）：
//   - llama.cpp / Strata 一族：`/props` 的 `default_generation_settings.n_ctx` 是**运行时**
//     容量，最权威（与 /v1/models 的 meta 冲突时以它为准）；部分版本 /v1/models 干脆不吐 meta；
//   - 标准 OpenAI 兼容：`/v1/models`，容量在 `data[].meta.n_ctx` / `max_model_len`；
//   - 不带 /v1 的网关/内网服务：`/models`（base 已经含 /v1 时 `/v1/models` 会 404）。
//
// 顺序按「权威性」排：props 先。宁可多拉一次几百 KB 的 /props，也不要因为 models 那份
// meta 缺失/陈旧而把整个进程按一半容量跑（现场：服务开 256K，DSC 报 128K）。
func ContextProbePaths(baseURL string) []string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range []string{"/props", "/v1/props", "/v1/models", "/models"} {
		u := base + p
		if seen[u] {
			continue
		}
		seen[u] = true
		out = append(out, u)
	}
	return out
}

// ProbeContextWindow 探测服务端的上下文窗口容量，返回 0 表示「服务端没说」。
//
// 字段按「谁最可信」排：llama.cpp 家族给 `meta.n_ctx`（真实运行时的 n_ctx，最准），
// vLLM 给 `max_model_len`；网关/代理（LiteLLM、各类 OpenAI 兼容层）常见的写法是
// `context_length`、`max_input_tokens`、`context_window`。多认几种是因为这条探测是
// 「配置不得超过服务容量」这条规则的唯一信息来源——云端没有探测值时只能靠 4xx 事后教，
// 那要白烧一次请求。
//
// 多个 model 条目时取**最大**的非零值：网关常把别名/小模型一起列出来，取第一条
// （data[0]）会拿到错的容量。
// reachable 语义：服务端对这一轮探测给出了**有意义的应答**（任意 HTTP 状态码）。
// 区分它是为了「该不该重试」：连不上/5xx 值得再试，服务端活着却说不出容量就没必要等
// （实测：一个网关没有 /props、/models 也不吐 n_ctx，重试只让每次启动多花 3.5 秒）。
func ProbeContextWindow(baseURL string) (window int, reachable bool) {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		return 0, false
	}
	// ① 运行时属性先：/props 给的是**当前调度设置**，优先于 /v1/models 里可能陈旧的 meta。
	for _, p := range []string{"/props", "/v1/props"} {
		v, ok := ProbeWindowAt(base + p)
		reachable = reachable || ok
		if v > 0 {
			return v, true
		}
	}
	// ② 模型表兜底：同一份数据的两个入口（带不带 /v1），各自内部取最大。
	best := 0
	for _, p := range []string{"/v1/models", "/models"} {
		v, ok := ProbeWindowAt(base + p)
		reachable = reachable || ok
		if v > best {
			best = v
		}
	}
	return best, reachable
}

// ProbeWindowAt 从单个 URL 读容量；第二返回值表示服务端是否给出了应答
// （2xx/4xx 都算——它活着，只是这条路径不带容量）。
func ProbeWindowAt(u string) (window int, answered bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, false // 连不上：值得重试
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return 0, false // 服务端自己有事：值得重试
	}
	if resp.StatusCode != http.StatusOK {
		return 0, true // 活着但这条路径没有：重试无益
	}
	// /props 的响应可能带完整 chat_template（实测 230KB），只解码需要的字段。
	var payload struct {
		// OpenAI 风格：/v1/models、/models
		Data []struct {
			Meta struct {
				Nctx int `json:"n_ctx"`
			} `json:"meta"`
			MaxModelLen    int `json:"max_model_len"`
			ContextLength  int `json:"context_length"`
			MaxInputTokens int `json:"max_input_tokens"`
			ContextWindow  int `json:"context_window"`
			Nctx           int `json:"n_ctx"`
		} `json:"data"`
		// llama.cpp 风格：/props
		Nctx                      int `json:"n_ctx"`
		DefaultGenerationSettings struct {
			Nctx int `json:"n_ctx"`
		} `json:"default_generation_settings"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return 0, true
	}
	best := 0
	for _, v := range []int{
		payload.Nctx,
		payload.DefaultGenerationSettings.Nctx,
	} {
		if v > best {
			best = v
		}
	}
	for _, d := range payload.Data {
		for _, v := range []int{
			d.Meta.Nctx, d.Nctx, d.MaxModelLen, d.ContextLength, d.MaxInputTokens, d.ContextWindow,
		} {
			if v > best {
				best = v
			}
		}
	}
	return best, true
}

// ProbeContextWindowWithRetry 反复探测：本地服务在「模型加载中」「正在生成占满 slot」
// 时会回 503 或直接超时，一次失败就退回 128K 等于让整个进程按一半容量工作——实测过
// 用户的服务开着 256K，DSC 却报 128K（他自己从界面上看出不对）。
//
// 只对本地/内网端点重试：云端探测失败基本就是「没有这项信息」，白等几秒没有意义。
func ProbeContextWindowWithRetry(baseURL string) (window int, attempts int) {
	w, reachable := ProbeContextWindow(baseURL)
	if w > 0 || reachable {
		// 拿到容量，或者服务端活着却明确说不出容量：两种情况重试都没有意义。
		return w, 1
	}
	if !LooksLikeLocalEndpoint(baseURL) {
		return 0, 1
	}
	attempts = 1
	for _, delay := range []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second} {
		time.Sleep(delay)
		attempts++
		w, reachable = ProbeContextWindow(baseURL)
		if w > 0 || reachable {
			return w, attempts
		}
	}
	return 0, attempts
}

// LooksLikeLocalEndpoint 判断 base_url 是否指向本机/内网（决定探测失败要不要重试）。
// 解析失败时按「本地」处理：宁可多等两秒，也不要因为一个怪 URL 少算一半容量。
func LooksLikeLocalEndpoint(baseURL string) bool {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Host == "" {
		return true
	}
	host := u.Hostname()
	if host == "localhost" || strings.HasSuffix(host, ".local") {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false // 域名：可能是云端，不重试
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// ActiveLLMProviderGroup 把 provider 后缀映射成 env 组名（openai → OPENAI）。
func ActiveLLMProviderGroup(provider string) string {
	return strings.ToUpper(strings.TrimSpace(provider))
}

// ActiveLLMFlavor 决定探测走哪种 wire 格式：anthropic 兼容口把 max_tokens 当 required。
func ActiveLLMFlavor(provider string) string {
	if strings.Contains(strings.ToLower(provider), "anthropic") {
		return "anthropic"
	}
	return "openai"
}

// ActiveLLMEndpointValue 取当前 provider 组的某个 env（DSC_ 前缀优先、旧名回退）；
// 目标组没配时借另一组——同一 llama.cpp 端口上 OpenAI/Anthropic 两组同源。
func ActiveLLMEndpointValue(env map[string]string, provider, suffix string) string {
	group := ActiveLLMProviderGroup(provider)
	if v := GroupEnv(env, group, EnvGroupPreferDSC(env, group), suffix); v != "" {
		return v
	}
	for _, other := range []string{"OPENAI", "ANTHROPIC"} {
		if other == group {
			continue
		}
		if v := GroupEnv(env, other, EnvGroupPreferDSC(env, other), suffix); v != "" {
			return v
		}
	}
	return ""
}

// ActiveLLMBaseURL 取当前 provider 的 base_url。
func ActiveLLMBaseURL(env map[string]string, provider string) string {
	return ActiveLLMEndpointValue(env, provider, "BASE_URL")
}

// ActiveLLMAPIKey 取当前 provider 的 api_key。
func ActiveLLMAPIKey(env map[string]string, provider string) string {
	return ActiveLLMEndpointValue(env, provider, "API_KEY")
}

// ExplicitMaxOutputTokens 取用户在 LLM 插件 env 里显式写的输出上限。
//
// 只看 env 里有没有这个键（含接口专属名与旧名）：一旦显式，宿主既不探也不填——
// 请求级参数优先于插件 env，宿主填了等于把用户的值顶掉。**写 0 也算显式**（0 是
// 「禁用该字段」的表达，不是「没写」）。
func ExplicitMaxOutputTokens(cfg *core.Config, provider string) (string, bool) {
	if cfg == nil {
		return "", false
	}
	group := ActiveLLMProviderGroup(provider)
	// 接口专属名优先于通用名（与插件侧取值顺序一致）。
	keys := []string{"DSC_" + group + "_MAX_OUTPUT_TOKENS", group + "_MAX_OUTPUT_TOKENS", "DSC_MAX_OUTPUT_TOKENS"}
	for _, e := range cfg.Plugins {
		if e.Type != "llm" {
			continue
		}
		for _, k := range keys {
			if v, ok := e.Env[k]; ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v), true
			}
		}
	}
	return "", false
}

// maxTokensRangeRE / maxTokensUpperRE 从服务端 400 报文里挖出 max_tokens 上限。
//
// 两种写法都见过：DeepSeek 官网页给区间（`valid range of max_tokens is [1, 393216]`），
// 网关/自建服务常写 `max_tokens must be less than or equal to 8192`。
var (
	// 区间写法：`valid range of max_tokens is [1, 393216]`
	maxTokensRangeRE = regexp.MustCompile(`(?i)\[\s*[0-9]+\s*,\s*([0-9]{2,10})\s*\]`)
	// 上限写法：`maximum value is 65535` / `must be less than or equal to 8192`
	maxTokensUpperRE = regexp.MustCompile(`(?i)(?:≤|<=|less than or equal to|at most|maximum(?: value)?(?: is)?|must be)[^0-9]{0,12}([0-9]{2,10})`)
)

// MaxTokensLimitFromError 从 400 报文里取 max_tokens 上限（0 = 报文没说）。
func MaxTokensLimitFromError(body string) int {
	// 先定位 max_tokens 再只看它后面的一小段：报文里常同时出现「请求值」与「上下文长度」
	// 两个数字（`max_tokens: -1 is invalid, maximum value is 65535`），全局撒网会抓错。
	idx := strings.Index(strings.ToLower(body), "max_tokens")
	if idx < 0 {
		return 0
	}
	window := body[idx:]
	if len(window) > 160 {
		window = window[:160]
	}
	for _, re := range []*regexp.Regexp{maxTokensRangeRE, maxTokensUpperRE} {
		if m := re.FindStringSubmatch(window); len(m) == 2 {
			if v, err := strconv.Atoi(m[1]); err == nil && v > 0 {
				return v
			}
		}
	}
	return 0
}

// ProbeMaxOutputBudget 探测「服务端真正接受的 max_tokens 上限」。
//
// 为什么必须探：anthropic 兼容口把 max_tokens 当 required，缺席时服务端自填保守默认
// （laamaafung 填 4096），一轮长回答就被腰斩；可按窗口值硬填又会被云端 400 拒
// （DeepSeek 官网页：`valid range of max_tokens is [1, 393216]`）。两种错都只能靠
// 问一次来避开。
//
// 手法：短 prompt + `max_tokens = n_ctx` + `stream=true`，**拿到状态码就断开**——只要
// 结论，不要生成内容（探测不许变成一次真生成）。结论三档：
//   - 2xx            → 服务端接受窗口值（本地 llama.cpp 会按上下文自行钳制）；
//   - 4xx 报文明说上限 → 就用那个数（云端常见）；
//   - 4xx 没给数字     → 退到 n_ctx/4（用户口径：宁可保守，也别每轮撞一次 400）。
func ProbeMaxOutputBudget(baseURL, flavor, model, apiKey string, nCtx int) (int, string) {
	if nCtx <= 0 || strings.TrimSpace(baseURL) == "" || strings.TrimSpace(model) == "" {
		return 0, "unavailable"
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	var endpoint string
	var payload map[string]any
	anthropic := strings.EqualFold(flavor, "anthropic")
	if anthropic {
		if strings.HasSuffix(base, "/v1") {
			endpoint = base + "/messages"
		} else {
			endpoint = base + "/v1/messages"
		}
		payload = map[string]any{
			"model":      model,
			"max_tokens": nCtx,
			"stream":     true,
			"messages":   []map[string]any{{"role": "user", "content": "ok"}},
		}
	} else {
		if strings.HasSuffix(base, "/v1") {
			endpoint = base + "/chat/completions"
		} else {
			endpoint = base + "/v1/chat/completions"
		}
		payload = map[string]any{
			"model":      model,
			"max_tokens": nCtx,
			"stream":     true,
			"messages":   []map[string]any{{"role": "user", "content": "ok"}},
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, "unavailable"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, "unavailable"
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if anthropic {
		if apiKey != "" {
			req.Header.Set("x-api-key", apiKey)
		}
		req.Header.Set("anthropic-version", "2023-06-01")
	} else if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "unreachable"
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		// 2xx：服务端接受了这个 max_tokens。立刻断开，不读生成内容。
		return nCtx, "accepted"
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return 0, "unauthorized"
	case resp.StatusCode == http.StatusNotFound:
		return 0, "endpoint-missing"
	}
	if limit := MaxTokensLimitFromError(string(raw)); limit > 0 {
		return limit, "server-range"
	}
	return nCtx / 4, "quarter-fallback"
}

// EndpointForLog 只保留 scheme://host，供日志展示：base_url 里可能带 token/query，
// 原样打出来会把凭据写进日志。
func EndpointForLog(baseURL string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Host == "" {
		return "(unparsable base_url)"
	}
	return u.Scheme + "://" + u.Host
}

// ResolveContextWindow 决定实际使用的上下文窗口，返回（窗口, 来源, 是否被服务端钳制）。
//
// **服务端能提供的容量是上限，配置只能往下调**：
//   - 配置写大了（云端常被宣传成 1M，或用户图省事在 128K 后面补个 0）时，按服务端实测
//     容量截断——否则每轮都要靠 provider 的 4xx 教一遍，白白烧掉一次请求与一段重试；
//   - 配置写小了（用 32K 省成本）时保留配置值：那是用户的刻意选择，不该被抬高；
//   - 探测不到（云端一律如此）时配置优先，再退回默认 128K。
//
// 三个来源的优先级因此是「配置与实测取小，再退默认」，而不是早先的「配置优先、实测只填空」。
func ResolveContextWindow(configured, probed, def int) (window int, source string, clamped bool) {
	switch {
	case configured > 0:
		window, source = configured, "config"
	case probed > 0:
		window, source = probed, "probe"
	default:
		window, source = def, "default"
	}
	if probed > 0 && window > probed {
		window, source, clamped = probed, "probe-clamped", true
	}
	return window, source, clamped
}

// LoadConfig 读取并解析一份 YAML 配置（config.yaml 或 preset）。
func LoadConfig(path string) (*core.Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg core.Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

// ResolveWorkspaceRoot 解析统一 workspace 根：
// 仅当配置提供绝对路径时以其覆盖（用戶显式指定工作区）；
// 否则以显式设置的 DSC_WORKSPACE_ROOT 环境变量为根（插件侧 builtin_tools 的
// 回退读取同一变量，宿主与插件对「统一根」来源一致）；
// 再否則默認以啟動目錄 cwd 為根——在哪个目录启动 dsc，就以哪个目录为工作区
// （对齐 REX/Claude Code 的「以启动目录为工作区」直觉）。相對路徑配置不再
// 參與決定根（避免 ./workspace 把根推到子目錄）。
//
// 返回值一律正斜杆（POSIX 语义）：workspace 根是「路径传播的出入口」——它会被注入
// 各插件进程、拼进工具结果与沙箱提示、进而进入模型上下文；Windows 上 os.Getwd()
// 给出的是反斜杆路径，若原样透传，模型会照抄反斜杆去写路径，跨平台行为即漂移。
func ResolveWorkspaceRoot(cwd, cfgRoot string) string {
	if filepath.IsAbs(cfgRoot) {
		return core.PClean(cfgRoot)
	}
	if env := os.Getenv("DSC_WORKSPACE_ROOT"); env != "" {
		return core.PClean(env)
	}
	if cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		}
	}
	return core.PClean(cwd)
}

// SandboxPolicyEnv 返回注入各插件进程的沙箱策略档名（DSC_SANDBOX_POLICY）：
// 与 Manager 读取 DSC_SANDBOX 的缺省解析一致，未配置时回退 workspace-write。
func SandboxPolicyEnv() string {
	switch core.ParseSandboxPolicy(os.Getenv("DSC_SANDBOX")) {
	case core.SandboxReadOnly:
		return "read-only"
	case core.SandboxFullAccess:
		return "full-access"
	default:
		return "workspace-write"
	}
}

// ExecutableDir 获取可執行文件所在目錄的絕對路徑（正斜杆）。
func ExecutableDir() (string, error) {
	exePath, err := os.Executable()
	if err != nil {
		return "", err
	}
	return core.PDir(exePath), nil
}

// StatBinaryPath 根據 execDir 与可能的相對/絕對 binaryPath，返回用於 os.Stat 檢查的絕對路徑。
func StatBinaryPath(execDir, cfgPath string, defaultRel string) string {
	p := cfgPath
	if p == "" {
		p = core.PJoin(execDir, defaultRel)
	} else {
		if !filepath.IsAbs(p) {
			p = core.PJoin(execDir, p)
		}
	}
	return p
}

// FindPluginBinary 按搜索顺序（可写根优先、随包根回退）解析相对插件二进制路径
// （形如 ./plugins/<dir>/<bin>），返回首个存在文件的绝对路径；都不存在时回退最后一个
// 根下的路径，供调用方在错误信息中展示“预期位置”。绝对路径原样返回。
func FindPluginBinary(dirs []string, rel string) string {
	slash := strings.ReplaceAll(rel, `\\`, "/")
	slash = strings.ReplaceAll(slash, "\\", "/")
	if slash == "" {
		return rel
	}
	if strings.HasPrefix(slash, "/") || (len(slash) >= 2 && slash[1] == ':') {
		return rel // 已是绝对路径（Unix / Windows 盘符）
	}
	p := core.PClean(strings.TrimPrefix(strings.TrimPrefix(slash, "./"), "/"))
	p = strings.TrimPrefix(p, "plugins/")
	if p == "" {
		return rel
	}
	lastRoot := ""
	for _, root := range dirs {
		if root == "" {
			continue
		}
		lastRoot = root
		cand := core.PJoin(root, p)
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	if lastRoot != "" {
		return core.PJoin(lastRoot, p)
	}
	return rel
}

// LoadBinaryPath 返回用於傳遞給插件管理器的路徑（通常是配置文件中的相對路徑或默認相對路徑）。
func LoadBinaryPath(cfgPath string, defaultRel string) string {
	if cfgPath != "" {
		return cfgPath
	}
	return defaultRel
}

// PTCEnvEnabled 是否由环境变量 DSC_PTC 显式开启 PTC 呈现（判定与 agent 侧 ptcEnabled 一致）。
func PTCEnvEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("DSC_PTC"))) {
	case "1", "true", "on", "ptc", "yes":
		return true
	}
	return false
}

// HistoryInjectionCount 返回应下发给 agent 的 DSC_HISTORY_INJECTION 值。
//
// config 与 agent 共用 DSC 的三值语义，原值透传、不翻译：负值=不注入恢复历史、
// 0=未定义（按默认 = 不限制）、N>0=只注入恢复历史中最近 N 条。0 也照常下发——
// 两边对 0 的理解一致，没有需要转换的地方。
func HistoryInjectionCount(cfg *core.Config) (int, bool) {
	if cfg == nil {
		return 0, false
	}
	return cfg.HistoryInjection, true
}

// ModelExt 返回当前平台插件二进制扩展名。
func ModelExt() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

# DSC 源码研读 Roadmap（面向插件与 harness 设计理解）

> 目标：读完本项目 Go 源码后，能**独立开发新插件（tool / llm / agent / policy / dsc）**，并理解其背后的 "DeepSeek Harness（DSH / cordis）" 设计思想。
> 用法：按阶段顺序读，每站给出 **作用 / 重点 / 关联**，不要跳读前两阶段（契约与心智模型决定后面所有理解）。
> 仓库内已有一份更偏"产品分析"的 `docs/dsc-project-analysis.md`、一份 DSH 对照 `docs/cordis-alignment.md`、一份实战指南 `docs/plugin-development-guide.md`——本 roadmap 是它们的**阅读顺序编排版**，读完本篇再去翻那三份会事半功倍。

---

## 0. 一句话定位

- DSC = **DeepSeek Harness 哲学的 Go 全栈重写**：DSH 用 TypeScript + cordis（同进程插件），DSC 用 Go + **go-plugin/gRPC（独立子进程插件）**。
- 核心口号：**一切皆插件**。LLM、Agent、Tool、Policy、通用 dsc 五类能力都是独立子进程，由宿主（host）统一发现、装配、聚合、仲裁。
- 隔离方式差异：DSH 用内核级沙箱（bwrap/Landlock）；DSC 用**工具级拦截 + 进程隔离**（跨平台、Windows 兼容）。
- 规模（参考 `dsc-project-analysis.md`）：约 11.1 万行 Go（含测试），20 个插件，主体模块测试全绿，七端交叉编译通过。

**先记住四个词，后面反复出现：**
`宿主(host)` · `插件(plugin)` · `契约(contract=proto)` · `能力边界(Provides/Requires)` · `互通(broker/interconnect)`

---

## 1. 建立心智模型（先读这段，再碰代码）

### 1.1 宿主 vs 插件
- **宿主**（`main.go` → `core.Manager`）：活在父进程，负责拉起/杀死插件子进程、把多个插件的同类能力**聚合**成一个对模型可见的入口、跑工具流水线、维护事件总线与会话。
- **插件**：每个插件是一个**独立可执行文件**（构建产物放到 `plugins/<type>-<name>/`）。它不 import `core`，只依赖 `dsc-sdk` + `dsc/proto`。宿主通过 gRPC 调它。

### 1.2 五类插件契约（proto 里的 5 个 service）
| 类型 | proto Service | 宿主聚合点 | 典型插件 |
|---|---|---|---|
| `tool` | `ToolService` | `core/manager.go` 聚合进 ToolRegistry | tool-filesystem、tool-ssh、tool-pdf |
| `llm` | `LLMService` | `core/llm_router.go` 聚合成 primary+fallback | llm-openai、llm-anthropic、llm-ollama |
| `agent` | `AgentService` | 宿主反向注册聚合服务后注入 | agent-react-loop |
| `policy` | `PolicyService` | `core/tool_pipeline.go` 桥接三槽位 | （示例需自写） |
| `dsc` | 无独立 RPC；按 `PluginInfo.services` 机械桥接 | 混合体（压缩/技能/超时/外置/提醒） | dsc-system、dsc-billion-context |

> **正交服务**是 DSH 的设计精髓：`TypeDsc` 一个插件可同时挂 tool+policy+hook；但 `TypeTool` 调 `sdk.Policy` 不会注册、`TypePolicy` 无 `SetInterconnect`——这是当前"类型与服务只正交了一半"的限制（详见 `dsc-project-analysis.md` §4.3）。**开发前先想清楚你的能力该归哪一类。**

### 1.3 生命周期状态机（先建立这张图）
`PENDING → SPAWNED → CONNECTING → READY → ACTIVE → UNLOADING → DISPOSED`（外加 `FAILED`）。
- 进程式插件比 DSH 多出 `SPAWNED/CONNECTING/READY` 三个细过程态（拉起→握手→拿到业务对象各阶段都可观测）。
- 迁移有白名单（`core/lifecycle.go` 的 `coreStateTransitions`），非法迁移会告警——读它你就懂"插件在哪一刻能对外服务"。

### 1.4 互通（interconnect / broker）—— DSC 多进程版的核心机制
同进程里 DSH 用 `ctx` 直接取其他插件服务；DSC 用两种机制替代：
1. **`SetInterconnect`**（`ToolService`/`PluginHookService`）：宿主把聚合的 LLM/Tool/Notify/Agent 的 **serviceID** 通过 broker 传给插件，插件 `broker.Dial` 复用宿主能力（避开 env 在子进程 spawn 时快照的时序坑）。
2. **`AgentBroker`**（`AgentService.RegisterServices`）：agent 经此拿到 LLM/Tool/UserQuestions 服务 ID，再 `Dial` 建连。

> 🚫 **反模式警示（务必先记牢，来自 `cordis-alignment.md` 第 9 节）**：
> - 不要在 `core/` 硬编码插件名 → 用 `Provides/Requires` 能力边界或 config 显式字段。
> - 不要用 env 传"运行期"状态 → 用 RPC（`ListContext`）或事件（`agent/pre-step`）。
> - 不要把通用能力绑死在某个 Service → 提升到 `PluginHookService`（所有类型都能注册）。

---

## 1.5 深度补充：go-plugin 机制详解与 gRPC 封装（底层基石）

> 为什么单独讲这块：整个"插件 = 独立子进程"的模型，底层全靠 HashiCorp 的 **go-plugin**。DSC 没有用 upstream，而是 vendored 了一份 fork 在本仓库 `plugin/`（`go.mod` 里 `replace github.com/hashicorp/go-plugin => ./plugin`，版本 v1.8.0，module path 仍是 `github.com/hashicorp/go-plugin`）。你写的 `sdk.Serve()` 本质上就是 `plugin.Serve()` 的一层薄封装。**在读 `core/manager.go`（宿主怎么拉起插件）和 `sdk/sdk.go`（`Serve` 怎么收口）之前，先把这一节通读一遍**，否则那些 `Broker()`、`Dispense`、`GRPCServer` 调用会像天书。

### A. 三个必须先建立的认知

1. **术语对照**：go-plugin 里"宿主(host)"叫作 **Client**，"插件二进制(plugin)"叫作 **Server**。注意反直觉——宿主是 client，插件是 server，因为插件把"实现"serve 出来等宿主来调。
2. **Magic Cookie 握手（仅 UX，非安全）**：宿主和插件共用一份 `HandshakeConfig{ProtocolVersion, MagicCookieKey, MagicCookieValue}`。插件二进制被直接 `./plugin` 运行时，因为环境变量 MagicCookie 不存在，会打印 "This binary is a plugin. These are not meant to be executed directly." 并退出，防止用户误把插件当主程序跑。
3. **stdout 协议握手行（进程发现的唯一通道）**：插件启动后，go-plugin 把 stdout"劫持"成一条控制通道。插件 serve 起来后向 stdout 打印一行：
   ```
   CORE_PROTOCOL_VERSION|APP_PROTOCOL_VERSION|NETWORK|ADDRESS|PROTO|SERVERCERT[|MULTIPLEX]
   ```
   例如 `1|1|unix|/tmp/plugin123456|grpc|` 或带 mTLS 证书、带 multiplex 标志。`plugin.Serve` 末尾 `fmt.Printf("%s\n", protocolLine)` 就是这行。宿主读 stdout 这一行，就知道该 dial 哪个 unix socket、用哪种协议。**所以插件的业务日志绝不能走 stdout——go-plugin 用 hclog 接管，业务日志走 stderr 或经 GRPCStdio 回流。**

### B. 两个核心接口：`Plugin` 与 `GRPCPlugin`

`plugin/plugin.go` 定义了插件必须实现的接口。net/rpc 版本已可忽略（DSC 全用 gRPC），重点看 gRPC 版：

```go
// plugin/plugin.go
type GRPCPlugin interface {
    // GRPCServer 把你的实现注册到给定的 *grpc.Server。
    // 与 net/rpc 不同，gRPC 插件是单例，这个方法只调用一次。
    GRPCServer(*GRPCBroker, *grpc.Server) error

    // GRPCClient 返回一个"实现了你自定义接口"的客户端包装体。
    // 返回的 ctx 会在插件进程退出时被取消。
    GRPCClient(context.Context, *GRPCBroker, *grpc.ClientConn) (interface{}, error)
}
```

要点：`GRPCServer` 只调一次，你在这里 `proto.RegisterXxxServer(s, &myImpl{...})`；`GRPCClient` 每次 `Dispense` 调一次，你在这里 `return &myGRPCClient{client: proto.NewXxxClient(c)}`，让宿主拿到的对象"看起来像本地接口、实际是远程调用"。

### C. 最小端到端样例（来自 `plugin/examples/grpc/`）

仓库自带一个 KV 样例，把"宿主↔插件"全链路跑通了。三段核心代码：

**(1) 共享接口 + 插件声明**（`plugin/examples/grpc/shared/interface.go`）：

```go
type KV interface {
    Put(key string, value []byte) error
    Get(key string) ([]byte, error)
}

type KVGRPCPlugin struct {
    plugin.Plugin          // 嵌入以继承 net/rpc 的空实现
    Impl          KV       // 真正的 Go 实现，只在 Go 插件里用
}

func (p *KVGRPCPlugin) GRPCServer(b *plugin.GRPCBroker, s *grpc.Server) error {
    proto.RegisterKVServer(s, &GRPCServer{Impl: p.Impl})
    return nil
}

func (p *KVGRPCPlugin) GRPCClient(ctx context.Context, b *plugin.GRPCBroker, c *grpc.ClientConn) (interface{}, error) {
    return &GRPCClient{client: proto.NewKVClient(c)}, nil
}
```

**(2) gRPC 两端的"翻译层"**（`plugin/examples/grpc/shared/grpc.go`）：

```go
// 宿主侧拿到的就是这个 GRPCClient，调用 Put 实际是发 gRPC
type GRPCClient struct{ client proto.KVClient }
func (m *GRPCClient) Put(key string, value []byte) error {
    _, err := m.client.Put(context.Background(), &proto.PutRequest{Key: key, Value: value})
    return err
}

// 插件侧：把 gRPC 请求转交给真正的 Impl
type GRPCServer struct{ Impl KV }
func (m *GRPCServer) Put(ctx context.Context, req *proto.PutRequest) (*proto.Empty, error) {
    return &proto.Empty{}, m.Impl.Put(req.Key, req.Value)
}
```

**(3) 宿主拉起插件**：

```go
client := plugin.NewClient(&plugin.ClientConfig{
    HandshakeConfig: shared.Handshake,
    Plugins:         shared.PluginMap,
    Cmd:             exec.Command("./plugin/kv"),
    AllowedProtocols: []plugin.Protocol{plugin.ProtocolGRPC},
})
defer client.Kill()
raw, _ := client.Client().Dispense("kv_grpc")
kv := raw.(shared.KV)   // 像本地接口一样调用，实则跨进程
kv.Put("foo", []byte("bar"))
```

> 这就是 DSC 全部插件机制的"原子形态"。`tool-ssh`、`agent-react-loop` 无非是把 `KV` 换成 `ToolService`/`AgentService`，把 `proto.RegisterKVServer` 换成 `proto.RegisterToolServiceServer`，其余骨架完全一致。

### D. go-plugin 如何封装 gRPC（你最关心的部分）

整条封装链分 **服务端** 与 **客户端** 两段，所有魔法都在 `plugin/grpc_server.go` 与 `plugin/grpc_client.go`。

**服务端（`plugin.Serve` → `GRPCServer.Init`）：**

1. `plugin.Serve`（`plugin/server.go`）先建一个 **unix domain socket** 监听（Windows 上退化成 `127.0.0.1:随机端口` TCP，因为 Windows 不支持 unix socket）。
2. 若宿主用 **AutoMTLS**，插件读到 `PLUGIN_CLIENT_CERT` 环境变量后，会自签一张证书，通过协议握手行把 leaf cert 回传给宿主——于是插件↔宿主之间的 gRPC 是 **mTLS 加密** 的（本地进程也防旁听）。
3. 打印协议握手行到 stdout 通知宿主地址。
4. `GRPCServer.Init` 创建一个 `grpc.NewServer`，并 **强制挂载 5 个内置服务**（这是 DSC fork 的关键差异，见 §F）：
   - `grpc_health_v1` 健康检查（服务名 `"core"`，宿主 `Ping()` 就查它）
   - gRPC Reflection（调试用）
   - **`GRPCBroker`**（`core.RegisterGRPCBrokerServer`）—— 多连接复用的核心，详见 §E
   - **`GRPCController`**（DSC 扩展：宿主发 `Shutdown` RPC 让插件优雅退出）
   - **`GRPCStdio`**（把插件自己的 stdout/stderr 回灌给宿主日志）
5. 最后遍历 `Plugins` map，对每一项调 `GRPCPlugin.GRPCServer(broker, server)`—— **你写的 `proto.RegisterXxxServer` 就在这里被执行**。

**客户端（`NewClient` → `newGRPCClient` → `Dispense`）：**

1. 宿主读 stdout 握手行，拿到 unix socket 地址，`newGRPCClient` 用自定义 dialer 连上去（`dialGRPCConn`，默认 `insecure` 或 mTLS）。
2. 立刻建一个 **`GRPCBroker`**（见 §E），并启动 stdio client 把插件的日志拉回来。
3. 宿主调用 `client.Dispense("kv_grpc")` → 在 Plugins map 里找到 `KVGRPCPlugin` → 断言为 `GRPCPlugin` → 调它的 `GRPCClient(ctx, broker, conn)` → 返回那个"像本地接口"的包装体。
4. 之后宿主所有 `kv.Put(...)` 都透明变成 gRPC 调用，错误/panic 由三层 recover（SDK/宿主执行层/远程边界）兜住。

### E. GRPCBroker —— DSC 多进程"互通"机制的真正支点

为什么需要 broker？因为 **一个 unix socket 只能 serve 一个 gRPC server**（插件的主服务，比如 `ToolService`）。但 DSC 的插件经常要"反向"连回宿主的 **聚合服务**（例如 tool 插件经 `SetInterconnect` 拿宿主聚合后的 LLM 服务来用）。这需要额外的连接，而宿主不可能为每个反向服务都再 spawn 一个 socket。

`GRPCBroker` 的解法：**在已建立的单条 gRPC 连接上，开一条双向流（`StartStream`），所有"额外连接"的连接信息（监听地址）都通过这条流传递**，对端收到后各自 dial 真实地址。核心 API：

```go
// 宿主侧：在自己的 broker 上开一个服务，把连接信息推给插件
broker.AcceptAndServe(id, func(opts []grpc.ServerOption) *grpc.Server {
    s := grpc.NewServer(opts...)
    proto.RegisterLLMServiceServer(s, aggregatedLLM)  // 宿主聚合后的 LLM
    return s
})

// 插件侧：拿到宿主的 serviceID 后 Dial 回去
conn, _ := broker.Dial(id)
llmClient := proto.NewLLMServiceClient(conn)
```

要点：

- `NextId()` 分配全局唯一 id；`Accept(id)`/`Dial(id)` 成对出现，通过 `ConnInfo{ServiceId, Network, Address}` 在流上握手。**连接信息是一次性发送**：接收方在 `DefaultConnTimeout`（5s，可用 `PLUGIN_BROKER_CONN_TIMEOUT` 环境变量放大）内没 Dial 取走就会被丢弃，之后永久等不到。这解释了 §4.3 里"拖到首次 Run 才 Dial broker → 5s 超时"的坑。
- broker 上的每个额外服务同样被放大到 **64MiB** 收发上限（见 §F），因为聚合的 LLM/Tool 服务也会收到整份消息列表。
- DSC 扩展 `StopService(id)`：宿主卸载插件时，能单独 `GracefulStop` 某个 per-plugin 服务，避免僵尸连接。
- **Multiplexing 模式**（`GRPCServerMuxer` + knock/ack 握手）：可让多个 gRPC 服务共享同一个 listener，进一步减少 socket 数。

> 一句话记住：**宿主 ↔ 插件的"主服务"走 unix socket；宿主 ↔ 插件的"反向聚合服务"走 broker 流的子连接。** DSC 的 `SetInterconnect` / `AgentBroker` 全是 broker 的子连接在撑。

### F. DSC 对 go-plugin 的定制清单（fork 专属）

README 第 302 行提到 "定製版 go-plugin ... 含宿主掛載聚合服務必需的 `GRPCClient.Broker()` 擴展"。完整差异如下：

| 定制点 | 文件 | 作用 |
|---|---|---|
| `GRPCClient.Broker()` 方法 | `plugin/grpc_client.go` | 宿主拿到 broker，才能 `AcceptAndServe` 挂载聚合服务（SetInterconnect 的底层） |
| 收发包上限 64 MiB | `plugin/constants.go:27` `MaxGRPCMessageSize = 64 << 20` | gRPC 默认仅 4 MiB；OnEvent/agent chat 会承载整份消息列表，超限会被静默丢弃 |
| GRPCController（Shutdown RPC） | `plugin/grpc_controller.go` + `server.go` 信号处理 | 宿主发 `Shutdown` → 插件 `GracefulStop`，替代 `os.Exit` 让 `OnStop` 的 defer 跑完 |
| GRPCStdio 服务 | `plugin/grpc_stdio.go` | 插件 stdout/stderr 回流宿主日志 |
| `StopService(id)` | `plugin/grpc_broker.go` | 卸载插件时回收宿主侧 per-plugin 服务，防僵尸连接 |
| 信号处理 | `plugin/server.go` | `SIGTERM/SIGHUP/SIGQUIT`→`GracefulStop`；`SIGINT` 吃掉（生命周期由宿主管） |
| 宿主看门狗 | `sdk/host_watchdog.go` + `SDK.Serve` | `DSC_HOST_PID`：宿主崩则插件自杀，防孤儿进程 |
| broker 连接超时 env | `plugin/grpc_broker.go` | `PLUGIN_BROKER_CONN_TIMEOUT`，边缘场景（加载超大模型挤占通道）放大窗口 |
| AutoMTLS | `plugin/server.go` | 插件读到 `PLUGIN_CLIENT_CERT` 自签证书，建立本地加密通道 |

### G. 回到 DSC SDK：封装全貌（最省力的一眼）

作为插件作者，你 **永远不需要直接碰 go-plugin**。看 `sdk/sdk.go` 的 `Serve`：

```go
func (s *SDK) Serve() {
    if err := s.validate(); err != nil { /* os.Exit(2) */ }
    startHostWatchdog()                 // DSC_HOST_PID 看门狗
    // onStart / onStop 钩子 ...
    plugin.Serve(&plugin.ServeConfig{
        HandshakeConfig: core.Handshake,
        Plugins:         s.plugins(),       // 返回 ONE 个 sdkPlugin 条目
        GRPCServer:      plugin.DefaultGRPCServer,
    })
}
```

`s.plugins()` 返回 **仅一个** `plugin.Plugin` 条目（一个 `sdkPlugin`，它实现 `GRPCPlugin`）。该条目的 `GRPCServer(broker, s)` 会 **按插件类型，把最多 5 个 proto 服务注册进同一个 gRPC server**：

- `tool` 类型：`RegisterToolServiceServer` + `RegisterPluginHookServiceServer` + `RegisterPluginMetadataServer`（`sdk/tool.go`）
- `policy` 类型：`+ RegisterPolicyServiceServer`（`sdk/policy.go`）
- `llm` / `agent` / `dsc` 类型同理（见 `sdk/llm.go` / `agent.go` / `dsc.go`）

所以你写 `sdk.New(cfg).Tool(...).Hook(...).Serve()`，SDK 已经替你完成了 §B~§D 的全部 boilerplate。**掌握 go-plugin 的意义在于排障**：当插件"起不来 / broker 超时 / 消息超限"时，你能定位是握手、是 broker 连接窗口、还是 64MiB 限制。

### H. 故障排查速查（把 §4.3 的坑对到 go-plugin 机制）

| 现象 | 根因（go-plugin 视角） | 对策 |
|---|---|---|
| `This binary is a plugin...` | 直接 `./plugin` 跑，magic cookie 未设 | 必须经宿主 `LoadFromConfig` 启动 |
| broker 5s 超时 / 收不到服务 | `DefaultConnTimeout` 窗口内未 `Dial`；或加载超大模型挤占通道 | `RegisterServices` 立即 eager connect；`PLUGIN_BROKER_CONN_TIMEOUT` 调大 |
| `transport: received message larger than max` | 单条消息超 64MiB（或 broker 上的额外服务忘了放大） | 检查 OnEvent payload；确认聚合服务也在 broker 上 |
| `plugin received signal, graceful stopping` 日志 | 宿主发 `SIGTERM`/`SIGHUP`/`SIGQUIT` 触发优雅退出 | 正常，无需处理 |
| 插件进程变孤儿 | 宿主被强杀，看门狗未生效 | 确认 `DSC_HOST_PID` 已注入、看门狗 goroutine 在跑 |

### I. 本教程推荐阅读顺序

1. `plugin/docs/extensive-go-plugin-tutorial.md` —— 仓库自带，最系统的官方教程（RPC→gRPC 渐进）。
2. `plugin/examples/grpc/shared/interface.go` + `grpc.go` —— 最小可运行样例，对照 §C 读。
3. `plugin/plugin.go` —— `Plugin`/`GRPCPlugin` 接口定义（§B）。
4. `plugin/grpc_server.go` + `grpc_client.go` —— gRPC 封装两端（§D）。
5. `plugin/grpc_broker.go` —— 互通机制核心（§E）。
6. 回到 `sdk/sdk.go` 的 `Serve` 与 `sdk/tool.go` 的 `GRPCServer` 注册 —— 看 DSC 如何把上面一切收口（§G）。

---

## 2. 阅读路线（6 个阶段，由契约到实现、由宿主到插件）

### 阶段一：契约层（proto）—— 先读"接口"，不看实现
| 文件 | 重点 | 关联 |
|---|---|---|
| `proto/dsc.proto` | 5 个 service：`DSCPluginService`(Name/Version/Execute/HealthCheck)、`AgentService`、`LLMService`、`ToolService`、`PolicyService`、`PluginHookService`、`PluginNotifyService`、`UserQuestionsService`；关键 message：`Tool`(含 capabilities/hidden/scopes/management)、`ToolCall`、`Message`(含稳定 `id`)、`Usage`(含 cache 字段与 `context_tokens`)、`PolicyEvent`/`PolicyDecision`、`BeforeTool`/`AfterTool`/`OnEvent` | 这是**插件与宿主之间的全部约定**，所有 SDK 方法都是它的封装。先通读注释，注释本身就是在讲设计意图。 |

**读 proto 时要回答的问题**：
- 为什么 `Tool` 有 `capabilities`/`scopes`/`hidden`/`management` 四套标签？（审批粒度、目录预算、能力门控）
- `Message.id` 为什么强调"稳定、不随派生范围变化"？（压缩/历史注入会让列表下标平移，`id` 才是跨请求指认某条消息的唯一键）
- `Usage.context_tokens` 为何"宿主与 agent 同源"？（避免两处各算一遍导致误裁剪）

### 阶段二：宿主装配（启动链路）—— 看宿主怎么把一切拼起来
| 文件 | 重点 | 关联 |
|---|---|---|
| `main.go` | `main()` 主干 9 步：目录契约注入 → 解析参数 → 日志扇出 → 读 preset+config → `NewManager` → `assembleMerged` 合并插件集 → `LoadFromConfig`（失败则"备份坏版→还原→重建"一次）→ 启动 MCP/热重载/cron/admin → 进入 `runInputMode`/`tui.Run` → `Shutdown` | 启动期的"配置自愈""插件目录自愈"逻辑都在这 |
| `main_assemble.go` | `assembleMerged`：LLM/agent 从 config 或目录发现；tool/policy/dsc 按"preset 优先、config 补缺"去重 | 理解"插件从哪来" |
| `setup.go` | 首次 `dsc setup` 的目录与默认配置生成 | 目录契约（`DSC_*_DIR`） |
| `core/config.go` 与 `config/presets/*.yaml` | preset（如 `standard.yaml`/`ptc.yaml`）如何决定默认插件集 | 不用改代码即可换模式 |

**本阶段目标**：能画出"用户输入 → main → Manager → 各插件"的启动时序草图。

### 阶段三：插件运行时与生命周期（宿主侧最重的一块）
| 文件 | 重点 | 关联 |
|---|---|---|
| `core/lifecycle.go` | 状态机定义 + 合法迁移表（已读，先建立图） | 阶段 1.3 |
| `core/manager.go` | **宿主核心大文件**。重点找这些函数：`NewManager`、`LoadFromConfig`、`LoadPlugin`/`UnloadPlugin`、`loadPluginWithBroker`、`SwitchMode`、`HotReload`、`ListContext`(聚合 system prompt 片段)、`RegisterServices` 时序、`Shutdown` | 20+ 个插件在跑的装配真相都在这；不要逐行读，按函数名"跳读" |
| `core/grpc_*.go`（`grpc_llm.go`/`grpc_tool.go` 等） | 宿主侧对插件 gRPC 客户端的封装、三层 recover | `AGENTS.md` 第 3 条"返回子集适配器必须字段保真"的守门处 |
| `core/capability_deps.go` + `core/inject.go` | `findProviderByCapabilityLocked` 扫描 `PluginInfo.Capabilities` 匹配 `Requires`；多 provider fail-loud；`Requires` 编码为 `requires/<type>/<cap>` 键 | DSH inject 模型的多进程版 |
| `core/hot_reload_watch.go` + `hot_reload_version.go` | `<name>-v<semver>` 版本化二进制；fsnotify + 轮询；准备阶段无锁、交换阶段短临界区；失败指数退避 | "热重载"为何不碰旧实例 |

**本阶段目标**：理解"宿主如何把 N 个插件的同类能力聚合成 1 个对模型可见的入口"，以及"插件什么时候才真正 ACTIVE"。

### 阶段四：SDK（**插件作者视角，最重要**——反复读）
这一层决定了你写插件时的全部 API。顺序建议：

| 文件 | 重点 | 关联 |
|---|---|---|
| `sdk/sdk.go`（已读） | `Config`(Name/Version/Type/Requires/Provides/Commands)、`Type*` 五类、`SDK` 构建器、`New/Tool/ToolProvider/LLM/Agent/Policy/Hook/OnEvent/Context/BeforeTool/AfterTool/SetInterconnect/AgentBroker/OnStart/OnStop`、`Serve()`（含宿主看门狗、OnStop 走 return 而非 os.Exit 才不漏 defer）、`validate()`、`declaredServices()` | 插件入口的"总目录" |
| `sdk/tool.go`（已读） | `Tool` 结构体全部字段：`Name/Description/Schema/Handler/ViewFn/ImagesFn/Context/ContextFn/Capabilities/Hidden/Scopes/Management/ApprovalFn`；`ExecuteTool` 的 panic recover、UTF-8 净化、`WithCallInfo`(把 session_id 注入 ctx)、`SetInterconnect` 里立即 Dial 并缓存客户端 | 写 tool 插件的"字段字典" |
| `sdk/hook.go` | `Hook{OnEvent, ContextFn, BeforeTool, AfterTool}` 与 DSH `ctx.on()`/`systemPrompt.section()`/`tools/pre-execute`/`tools/post-execute` 的逐一对应 | 读它你就懂"钩子=统一扩展入口" |
| `sdk/policy.go` | `PolicyServiceServer` 实现要点：pre-execute deny 拦截、execute 槽 TimeoutSpec、post-execute replace 与 notice | 写策略插件 |
| `sdk/agent.go` + `sdk/agent_broker.go` | `core.Agent` 接口方法清单、`AgentBroker` 隔离封装（插件不 import core）、`RegisterServices` 时序 | 写 agent 插件 |
| `sdk/interconnect.go` | `InterconnectHandler` 与 `ic.LLM()/Tool()/Notify()/Agent()`：插件如何调用宿主聚合能力 | 阶段 1.4 |
| `sdk/view.go` | `CardView`/`TableView`/`PlainView`/`ViewBadge`/`ViewField`：结构化视图 spec | 让工具结果在 TUI 里统一渲染 |
| `sdk/command.go` | 声明式斜杆命令 `Command{Name, Description, Handler}`：命令名不写在宿主里，卸载插件=命令消失 | 扩展 UI 行为 |
| `sdk/activity.go` + `sdk/host_watchdog.go` | `TouchActivity`/`AppendOutput`（后台任务续命看门狗的数据源）、`DSC_HOST_PID` 看门狗（宿主崩则插件自杀防孤儿进程） | 长耗时工具必读 |
| `sdk/session.go` + `sdk/tokenmeter.go` + `sdk/compaction.go` | 插件侧会话目录 `SessionDir()`、TokenMeter 投影（**唯一口径**，别自己另算）、`SnapRetainStart`（安全切点） | agent/压缩插件必读 |

**本阶段目标**：合上代码，能凭记忆写出 `sdk.New(...).Tool(...).Hook(...).Serve()` 的最小骨架，并说清每个方法对应 DSH 的哪个概念。

### 阶段五：宿主聚合与横切（理解"请求是怎么被处理的"）
| 文件 | 重点 | 关联 |
|---|---|---|
| `core/tool_pipeline.go` | 工具流水线**三阶段**：`tools/pre-execute → tools/execute → tools/post-execute → tools/result`；pre 可 veto、execute 挂 `TimeoutSpec` 看门狗、post 可改写结果/发 notice；三层 panic recover | DSH `tools/*` waterfall |
| `core/notify.go` | `BeforeTool`/`AfterTool` 宿主侧桥接、`dispatchEventToPlugins`（跨进程按 `eventDispatchMode` 分发，waterfall 语义由宿主串联 `result_json` 实现）、`PluginNotifyService.Notify` | 阶段 1.4 的宿主实现 |
| `core/eventbus.go` | `Emit/Serial/Bail/Waterfall/Parallel` 五种分发模式；listener panic 一律 recover | DSH EventsService |
| `core/agent_events.go` | `eventDispatchMode` 映射表（**模式由事件名决定，listener 不感知**） | 新增事件时必须在此登记 |
| `core/sandbox.go` | 三档沙箱 `read-only/workspace-write/full-access`；写能力由工具**自声明** token（`writes-unknown`/`writes-path:<arg>`/`read-only-when:<arg>=<value>`），fail-closed | 工具级隔离真相 |
| `core/approval.go` | 全局/会话策略 `ask|never`；声明式审批 `ApprovalRequester`/`ApprovalFn`；审计写会话日志 | 权限边界 |
| `core/run_code.go` + `coderuntime/` | PTC（程序化工具呈现）：用严格 Lua 一把过组合多步工具；`-mode ptc` 折叠为唯一工具 | 高级编排 |
| `core/workflow.go` + `core/subagent.go` + `jobs/` | 多 Agent 编排（Lua 扇出 parallel/pipeline）、子代理、后台任务注册表 | 任务并发 |

**本阶段目标**：能完整描述"模型要调一个工具 → 经过哪些钩子/策略/沙箱/审批 → 结果怎么回到模型"的全链路。

### 阶段六：会话与持久化（事件溯源）
| 文件 | 重点 | 关联 |
|---|---|---|
| `session/session.go` | `Session` = append-only `events` + `surfaceNodes` 投影；surface 事件（进模型历史）vs log-only；不变量：surface node 0 必须是 `system/message`，违反即 panic；`DeriveMessages`（history_injection 三态、TOON 化工具结果） | 理解"会话即日志" |
| `session/persist.go` | JSONL 持久化，`.tmp + rename` 原子替换；增量 append + 校验失败回退全量 | 崩溃安全 |
| `session/store.go` | 多会话按项目路径生成 key；`/session new|list|switch|delete` | 项目级隔离 |
| `session/fork.go` | `Store.Fork` 分配 id 并落盘（曾被修复的缺陷点） | 分支会话 |
| `session/plan.go`/`goal.go`/`todo.go` | plan/goal/todo 由事件折叠恢复 | 领域状态 |

**本阶段目标**：理解"会话历史为何用事件溯源而非直接存消息数组"，以及它如何支撑压缩、fork、注入。

### 阶段七：挑 4 个插件精读（把前面所有概念落地）
| 插件 | 为什么选它 | 读什么 |
|---|---|---|
| `plugins/tool-ssh/main.go`（**已读，0.3k 行，最小范本**） | 展示一个完整 tool 插件的最小形态：schema/handler/view/provides；长耗时输出如何 `TouchActivity`+`AppendOutput` 续命；连接态如何经 session_id 隔离 | 直接照抄它的 `main()` 骨架写你的第一个工具 |
| `plugins/agent-react-loop/main.go` + 配套 `message_guard.go`/`plan_goal.go`/`truncation_guard.go` | 契约最宽：实现 `AgentService` 全部 RPC + broker 反向调 LLM/Tool + 事件订阅 + 会话历史 + 流式帧；覆盖 SDK 全部常见用法 | 配合 `docs/plugin-development-guide.md` 精读 |
| `plugins/llm-openai/main.go` | LLM 插件范本：流式、工具调用、usage 与 cache 命中、`DSC_REASONING_EFFORT` 跨 provider 映射 | 写新模型接入 |
| `plugins/dsc-system/main.go` + `compaction-basic.go` | 混合能力：同时挂 tool+policy+hook，压缩后端如何经 `agent/pre-step` 事件接管（非 Service 调用） | 理解"能力边界"真正落地形态 |

---

## 3. DeepSeek Harness 设计哲学（DSH ↔ DSC 对照速查）

把 `docs/cordis-alignment.md` 浓缩成一张表，开发新能力前先查"DSH 有没有现成等价物可复用"：

| DSH Cordis 概念 | DSC 等价 | 位置 |
|---|---|---|
| `ctx`（统一入口） | `sdk.SDK` | `sdk/sdk.go` |
| `EventsService` + 5 种分发 | `EventBus.Emit/Serial/Bail/Waterfall/Parallel` + `eventDispatchMode` 表 | `core/eventbus.go` / `core/agent_events.go` |
| `ctx.on('agent/pre-step')` | `Hook.OnEvent` + `dispatchEventToPlugins`（**跨进程**，无 `next()`，宿主串联 `result_json`） | `sdk/hook.go` / `core/notify.go` |
| `Plugin.Base.provide/inject` | `Config.Provides` / `Config.Requires` → `findProviderByCapabilityLocked` | `sdk/sdk.go` / `core/capability_deps.go` |
| `ctx.systemPrompt.section({text})` | `Hook.ContextFn` → `ListContext` 聚合（**按名排序**，无 order 字段） | `sdk/hook.go` / `core/manager.go` |
| `tools/pre-execute/execute/post-execute/result` | `EventToolPreExecute/Execute/PostExecute/Result` + `BeforeTool`/`AfterTool` | `core/tool_pipeline.go` |
| `ScopedLayers` + `fiber` | **无**（多进程天然隔离，替代 fiber scope） | — |
| Cordis fiber 加载/卸载 | `LoadFromConfig`/`UnloadPlugin`/`HotReload` | `core/manager.go` |

**DSH 哲学的 4 条工程约束（落到 DSC 就是 `AGENTS.md` 的几条红线）：**
1. **能力边界而非硬编码**：插件自描述 `Provides/Requires`，宿主扫描匹配，禁止在 `core/` 写插件名。
2. **事件驱动而非直接调用**：宿主 `EventBus` 五种分发，跨进程经 `PluginHookService.OnEvent`。
3. **失败不牵连**：插件 panic 三层 recover（SDK/宿主执行层/远程边界），热重载失败不碰旧实例。
4. **确定性前缀**：进入模型请求的有序产物（工具目录、ListContext 等）必须**按名升序显式排序**，否则提示前缀缓存失效（`AGENTS.md` 第 6 条）。

**最关键的架构差异（务必内化）**：DSH 同进程、`next()` 闭包可跨 listener 传；DSC 多进程、`next()` 无法跨进程，所以**洋葱模型由宿主侧把上一个插件的 `result_json` 透传给下一个**实现。插件侧 `Hook.OnEvent` 只返回 `(resultJSON, err)`，不感知 `next`。

---

## 4. 动手开发新插件（实战路线图）

### 4.1 选类型（决策）
- 只想给模型加一个/一组工具 → `tool`（最简单，从 `tool-ssh` 抄）。
- 接入新大模型 → `llm`（实现 `Chat`/`ChatStream` + `HealthCheck`，从 `llm-openai` 抄）。
- 写自定义 Agent 循环 → `agent`（最宽契约，从 `agent-react-loop` 抄）。
- 做超时/审批/改写等横切裁决 → `policy`（只实现 `PolicyService.OnEvent` 一个 RPC）。
- 既要工具又要钩子/策略/能力 → `dsc`（混合体，从 `dsc-system` 抄）。

### 4.2 最小清单（来自 `docs/plugin-development-guide.md` §11，7 步）
1. `plugins/<name>/go.mod`，`require dsc-sdk`（本地 replace 到仓库 `sdk/`）。
2. `main()` 里 `dsc.New(dsc.Config{Name, Version, Type, Provides?, Requires?})`。
3. 按类型注册：`sdk.Tool`/`ToolProvider`/`Hook`/`LLM`/`Agent`/`Policy`。
4. 需要宿主能力 → 用 `sdk.SetInterconnect` 或 `sdk.AgentBroker` 取客户端（**绝不用 env 传 serviceID**）。
5. 工具写好 `Description`（输入格式/何时不该用/出错如何应对）+ `Capabilities`（`read-only`/`writes-path:<arg>`/`writes-unknown`）。
6. 要贡献 system prompt → `Hook.ContextFn`；要改工具行为 → `BeforeTool`/`AfterTool`/`OnEvent`。
7. `sdk.Serve()` 交给 SDK 组装 gRPC + go-plugin 握手；加测试后 `gofmt -w .` + 交叉编译。

### 4.3 常见坑（开发前先扫一遍）
| 坑 | 症状 | 正确做法 |
|---|---|---|
| 拖到首次 Run 才 Dial broker | 5s 握手超时，插件收不到服务 | `RegisterServices` 里立即 eager connect |
| 每次调用重新 Dial | 句柄泄漏/失败 | 缓存 `*grpc.ClientConn`，加锁复用 |
| serviceID 塞 env | 动态加载后状态不同步 | 经 `RegisterServices`/`SetUserQuestionsService` 注入 |
| 事件不校验会话 | 串会话写日志 | 比对 `payload.Session` 与 `sess.ID()` |
| 自己估算 token | 与服务端口径分叉、误裁剪 | 只读 `dsc.TokenMeter` |
| 压缩切点随意 | 切断 `tool_call` 与结果 → 端点 422 | 用 `dsc.SnapRetainStart` |
| 工具结果只转 `Content` | 结构化视图在宿主层静默丢失 | 同时透传 `ViewJson` |
| panic 不 recover | 宿主进程退出 | 依赖 SDK/宿主/远程边界三层 recover |
| 遍历 map 拼工具名/片段 | prompt 前缀漂移、缓存失效 | 按名升序显式排序 |

---

## 5. 关键文件速查索引

| 主题 | 文件 |
|---|---|
| 契约 | `proto/dsc.proto`、`proto/metadata/metadata.proto` |
| 宿主入口/组装 | `main.go`、`main_assemble.go`、`setup.go` |
| 插件管理/生命周期 | `core/manager.go`、`core/lifecycle.go`、`core/grpc_*.go` |
| 能力依赖/注入 | `core/capability_deps.go`、`core/inject.go` |
| 事件/钩子/互通 | `core/eventbus.go`、`core/agent_events.go`、`core/notify.go`、`core/lua_hooks.go` |
| 工具流水线/审批/沙箱 | `core/tool_pipeline.go`、`core/remote_tool.go`、`core/approval.go`、`core/sandbox.go` |
| 编排/后台 | `core/run_code.go`、`coderuntime/`、`core/workflow.go`、`core/subagent.go`、`jobs/` |
| 会话 | `session/session.go`、`persist.go`、`store.go`、`fork.go`、`goal.go`、`plan.go`、`todo.go` |
| go-plugin 机制（fork 底层） | `plugin/plugin.go`、`grpc_server.go`、`grpc_client.go`、`grpc_broker.go`、`server.go`、`constants.go`、`grpc_controller.go`、`grpc_stdio.go`、`docs/extensive-go-plugin-tutorial.md`、`examples/grpc/shared/` |
| SDK | `sdk/sdk.go`、`tool.go`、`hook.go`、`agent.go`、`policy.go`、`view.go`、`interconnect.go`、`command.go`、`activity.go` |
| 插件范本 | `plugins/tool-ssh/`（最小）、`plugins/agent-react-loop/`（最宽）、`plugins/llm-openai/`（LLM）、`plugins/dsc-system/`（混合） |
| 官方背景文档 | `docs/dsc-project-analysis.md`、`docs/cordis-alignment.md`、`docs/plugin-development-guide.md`、`docs/A_Programming_Paradigm_for_Spatiotemporal_Composability.md` |

---

## 6. 建议的阅读节奏

1. **第 1 天**：阶段 0+1（心智模型）→ 阶段二（proto 通读注释）。输出：能口述"宿主/插件/契约/能力边界/互通"五个词。
2. **第 2 天**：阶段三（manager.go 跳读 + lifecycle + capability_deps）→ 阶段四（SDK 全部文件通读）。输出：能默写 SDK 最小骨架。
3. **第 3 天**：阶段五（流水线/事件/沙箱/审批）→ 阶段六（session 事件溯源）。输出：能画"一次工具调用"全链路图。
4. **第 4 天**：阶段七（4 个插件精读，重点 `tool-ssh` + `agent-react-loop`）。输出：照 `tool-ssh` 抄出一个自己的空工具插件并能 `go build`。
5. **第 5 天起**：按 §4 动手写第一个真实插件（建议从一个 `tool` 开始），遇到问题回查 §3 对照表与 §4.3 常见坑。

> 配套阅读：`docs/plugin-development-guide.md` 是 `agent-react-loop` 的逐行实战，建议在阶段七第 1 个插件精读时同步看；`docs/dsc-project-analysis.md` 是产品级完整体检，建议通读完代码后当作"总复习"翻一遍。
> 底层机制：`plugin/` 是本仓库 vendored 的 fork 版 go-plugin，`docs/source-reading-roadmap.md` 的 **§1.5** 用最小 KV 样例 + gRPC 封装链路 + DSC 定制清单，完整讲清"插件=独立进程"如何靠 go-plugin/gRPC 落地，以及宿主↔插件互通的 broker 机制——读 `core/manager.go` 与 `sdk/sdk.go` 前务必先过一遍 §1.5。

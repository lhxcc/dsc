module dsc-desktop

go 1.27.3

require (
	dsc v0.0.0
	github.com/egoist/mygo v1.0.0-beta.10
	github.com/hashicorp/go-hclog v1.6.3
	gopkg.in/yaml.v3 v3.0.1
)

require (
	github.com/ebitengine/purego v0.11.1 // indirect
	github.com/fatih/color v1.18.0 // indirect
	github.com/fsnotify/fsnotify v1.10.1 // indirect
	github.com/gabriel-vasile/mimetype v1.4.13 // indirect
	github.com/go-playground/locales v0.14.1 // indirect
	github.com/go-playground/universal-translator v0.18.1 // indirect
	github.com/go-playground/validator/v10 v10.30.3 // indirect
	github.com/golang/protobuf v1.5.4 // indirect
	github.com/hashicorp/go-plugin v1.8.0 // indirect
	github.com/hashicorp/go-version v1.9.0 // indirect
	github.com/hashicorp/yamux v0.1.2 // indirect
	github.com/klauspost/cpuid/v2 v2.2.7 // indirect
	github.com/leodido/go-urn v1.4.0 // indirect
	github.com/mattn/go-colorable v0.1.14 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/oklog/run v1.1.0 // indirect
	github.com/robfig/cron/v3 v3.0.1 // indirect
	github.com/toon-format/toon-go v0.0.0 // indirect
	github.com/wippyai/go-lua v1.5.17 // indirect
	github.com/zeebo/blake3 v0.2.4 // indirect
	golang.org/x/crypto v0.57.0 // indirect
	golang.org/x/image v0.46.0 // indirect
	golang.org/x/net v0.59.0 // indirect
	golang.org/x/sys v0.48.0 // indirect
	golang.org/x/text v0.43.0 // indirect
	golang.org/x/time v0.15.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260526163538-3dc84a4a5aaa // indirect
	google.golang.org/grpc v1.83.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

replace dsc => ../

// 以下 replace 与根模块（../go.mod）保持一致：dsc 作为依赖模块时，其自身
// 的 replace 不会传递给本模块，本地定制版依赖必须在这里再声明一次。

// 定制版 go-plugin（../plugin，含宿主挂载聚合服务必需的 Broker 扩展）
replace github.com/hashicorp/go-plugin => ../plugin

replace github.com/anthropics/anthropic-sdk-go => ../libs/anthropic-sdk-go

replace github.com/sashabaranov/go-openai => ../libs/go-openai

replace github.com/ollama/ollama => ../libs/ollama

replace github.com/robfig/cron/v3 => ../libs/cron

replace github.com/toon-format/toon-go => ../libs/toon-go

replace github.com/valyala/fasttemplate => ../libs/fasttemplate

replace github.com/valyala/bytebufferpool => ../libs/bytebufferpool

replace github.com/wippyai/go-lua => ../libs/go-lua

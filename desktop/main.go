// DSC 桌面版入口：宿主进程（Go）与页面（Web 前端）经 mygo 绑定通信。
//
// 桌面版复用 dsc/boot 的启动装配、dsc/core 的 Manager、dsc/tui 的辅助能力；
// 本包只做「页面可调的操作面 + 事件广播」，界面渲染全部在前端完成。
package main

import (
	"fmt"
	"os"

	"github.com/egoist/mygo"
)

// 事件类型全部在包级声明：mygo.NewEvent 必须在 App.Run 之前完成注册，
// `mygo generate` 依赖它们生成类型化客户端（src/mygo.ts）。
var (
	// eventState 广播宿主状态快照（初始化完成、回合开始/结束、切换会话/模式/策略等）。
	eventState = mygo.NewEvent[HostState]("dsc:state")
	// eventFrame 广播流式帧（正文/思考/工具调用/工具结果/用量/轮步编号）。
	eventFrame = mygo.NewEvent[Frame]("dsc:frame")
	// eventAsk 广播一条待回答的提问（审批 / 计划评审 / 工具提问）。
	eventAsk = mygo.NewEvent[AskPrompt]("dsc:ask")
	// eventAskClosed 广播提问已关闭（已回答 / 被撤销 / 被中断）。
	eventAskClosed = mygo.NewEvent[AskClosed]("dsc:ask-closed")
	// eventNotice 广播瞬时提示（后台任务 / 定时任务完成等）。
	eventNotice = mygo.NewEvent[HostNotice]("dsc:notice")
)

func main() {
	h := NewHost()

	// 服务以 Dsc 为名绑定：页面侧调用 Dsc.state()、Dsc.send(...) 等。
	mygo.BindAs("Dsc", h)

	mygo.App.SetName("DSC-Desktop")
	mygo.App.SetVersion("3.1.2")

	mygo.App.OnBeforeQuit(func(_ *mygo.QuitEvent) {
		h.close()
	})

	mygo.App.WhenReady(func() {
		w := mygo.NewWindow(mygo.WindowOptions{
			Title:           "DSC",
			Width:           1280,
			Height:          840,
			MinWidth:        920,
			MinHeight:       600,
			URL:             "/",
			StateKey:        "main",
			BackgroundColor: "light-dark(#f9f7f2, #14120f)",
		})
		h.mu.Lock()
		h.win = w
		h.mu.Unlock()
		// 装配（探测服务端、拉起插件子进程）可能耗时数秒：放后台 goroutine，
		// 不阻塞窗口事件循环；页面先渲染加载态，随后由 dsc:state 事件点亮。
		go h.start()
	})

	if err := mygo.App.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "dsc desktop:", err)
		os.Exit(1)
	}
}

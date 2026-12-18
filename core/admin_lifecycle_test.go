package core

import (
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// adminGet 访问管理 API 的 /plugins/list，返回状态码；连接失败时返回 error。
func adminGet(addr string) (*http.Response, error) {
	client := &http.Client{Timeout: 2 * time.Second}
	return client.Get("http://" + addr + "/plugins/list")
}

// TestAdminServerStopsOnShutdown 回归「重建宿主时 admin server 泄漏」：
// StartAdmin 必须保存 server/listener，Shutdown 后旧地址不可再访问；
// 重复 StartAdmin 也应先停旧实例，而不是叠加监听。
func TestAdminServerStopsOnShutdown(t *testing.T) {
	m := NewManager(&ManagerConfig{ExecDir: t.TempDir()})

	addr1 := m.StartAdmin("127.0.0.1:0")
	if addr1 == "" || strings.HasSuffix(addr1, ":0") {
		t.Fatalf("StartAdmin 应返回实际监听地址，got %q", addr1)
	}
	resp, err := adminGet(addr1)
	if err != nil {
		t.Fatalf("启动后应可访问 %s: %v", addr1, err)
	}
	resp.Body.Close()

	// 重复启动：旧实例被关闭，新实例可用（端口由系统分配，可能复用同一端口，
	// 因此这里只断言新地址可访问，旧地址在 Shutdown 后统一校验）。
	addr2 := m.StartAdmin("127.0.0.1:0")
	if resp, err := adminGet(addr2); err != nil {
		t.Fatalf("重复 StartAdmin 后应可访问 %s: %v", addr2, err)
	} else {
		resp.Body.Close()
	}

	m.Shutdown()
	for _, addr := range []string{addr1, addr2} {
		if resp, err := adminGet(addr); err == nil {
			resp.Body.Close()
			t.Fatalf("Shutdown 后 %s 仍在监听（admin server 未关闭）", addr)
		}
	}
}

// TestAdminPortConflictIncrements 回归「端口被占用时自增重试」：
// 占用起始端口后，StartAdmin 应落到下一个可用端口且可正常访问。
func TestAdminPortConflictIncrements(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("占用端口失败: %v", err)
	}
	defer occupied.Close()
	busyAddr := occupied.Addr().String()

	m := NewManager(&ManagerConfig{ExecDir: t.TempDir()})
	defer m.Shutdown()

	addr := m.StartAdmin(busyAddr)
	if addr == busyAddr {
		t.Fatalf("端口冲突时应自增到其它端口，got %q", addr)
	}
	resp, err := adminGet(addr)
	if err != nil {
		t.Fatalf("自增后的端口应可访问 %s: %v", addr, err)
	}
	resp.Body.Close()
}

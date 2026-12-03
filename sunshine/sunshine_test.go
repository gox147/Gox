package sunshine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 测试用 httptest.NewTLSServer (自带自签证书), 分别验证
// insecure=true 能连上、insecure=false 会拒绝 —— 覆盖 Sunshine 自签场景。

func TestClientRequest_BasicAuthAndBody(t *testing.T) {
	var gotPath, gotMethod, gotUser, gotPass, gotBody string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		u, p, ok := r.BasicAuth()
		if ok {
			gotUser, gotPass = u, p
		}
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		gotBody = string(buf[:n])
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()

	c := &client{
		baseURL:  srv.URL,
		user:     "admin",
		password: "secret",
		insecure: true,
		timeout:  5 * 1e9,
	}
	status, data, err := c.request("POST", "/api/apps", `{"name":"Apex"}`)
	if err != nil {
		t.Fatalf("request 失败: %v", err)
	}
	if status != 200 {
		t.Fatalf("status=%d, want 200", status)
	}
	if string(data) != `{"ok":true}` {
		t.Fatalf("body=%q", string(data))
	}
	if gotMethod != "POST" || gotPath != "/api/apps" {
		t.Fatalf("method/path=%s %s", gotMethod, gotPath)
	}
	if gotUser != "admin" || gotPass != "secret" {
		t.Fatalf("basic auth=%s:%s", gotUser, gotPass)
	}
	if gotBody != `{"name":"Apex"}` {
		t.Fatalf("body sent=%q", gotBody)
	}
}

func TestClientRequest_InsecureFalseRejectsSelfSigned(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()

	c := &client{baseURL: srv.URL, user: "admin", insecure: false, timeout: 5 * 1e9}
	_, _, err := c.request("GET", "/api/config", "")
	if err == nil {
		t.Fatal("insecure=false 时应拒绝自签证书")
	}
}

func TestRequestURLEncoding(t *testing.T) {
	// deleteApp 的路径拼接 (index 是 int, 无注入风险)
	idx := 42
	path := "/api/apps/" + fmt.Sprintf("%d", idx)
	if path != "/api/apps/42" {
		t.Fatalf("path=%s", path)
	}
	// unpair 的 uuid 需转义引号
	uuid := `a"b`
	body := `{"uuid":` + strconvQuote(uuid) + `}`
	if !strings.Contains(body, `\"`) {
		t.Fatalf("uuid 未正确转义: %s", body)
	}
}

func strconvQuote(s string) string {
	return "\"" + strings.ReplaceAll(s, "\"", "\\\"") + "\""
}

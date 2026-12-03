// Package sunshine 提供 Gox 的「Sunshine 串流控制面」能力。
//
// 这是 4K60 竞技串流混合架构的控制面部分 (路线三):
//   - Gox 负责控制面: 配对 / 游戏库 / 竞技配置 / 会话管理 / 业务 UI;
//   - Sunshine 负责数据面: GPU 零拷贝抓帧 + NVENC/AMF/QSV 硬编 + UDP/FEC;
//   - Moonlight 负责客户端: 硬解 + 低延迟呈现。
//
// 为什么不用全局 fetch: Sunshine Web UI 用 HTTPS 自签证书 (curl -k),
// 而 stdlib 的 fetch 不支持 InsecureSkipVerify。本模块自带专用 http.Client,
// 支持 Basic Auth + 自签证书跳过, 并复用 Gox 事件循环 (Promise 在主线程 resolve)。
//
// 线程纪律: 网络 I/O 在 goroutine, 结果经 postToLoop 投回主线程 resolve,
// 与 gx/agent 的 captureScreen 同源。
//
// JS 侧模块名: gx/sunshine
package sunshine

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/14752222/Gox/object"
)

const defaultPort = 47990

func init() {
	object.RegisterBuiltinModule("gx/sunshine", func() map[string]object.Value {
		return map[string]object.Value{
			"createClient":       object.NewBuiltin("createClient", jsCreateClient),
			"competitiveConfig":  object.NewBuiltin("competitiveConfig", jsCompetitiveConfig),
			"moonlightLaunchCmd": object.NewBuiltin("moonlightLaunchCmd", jsMoonlightLaunchCmd),
			"version":            object.NewBuiltin("version", func(args ...object.Value) object.Value {
				return object.NewString("gx/sunshine control-plane 1.0")
			}),
		}
	})
}

// ===== 客户端 =====

// client 持有 Sunshine Web UI 的连接参数, 每次调用现建请求 (无状态, 线程安全)。
type client struct {
	baseURL   string // e.g. https://192.168.1.10:47990
	user      string
	password  string
	insecure  bool
	timeout   time.Duration
}

// newClientFromOptions 从 JS options 对象解析连接参数。
func newClientFromOptions(o *object.Object) *client {
	c := &client{
		user:     "admin",
		insecure: true, // Sunshine 默认自签证书, 跳过校验是常态
		timeout:  10 * time.Second,
	}
	host := "127.0.0.1"
	if v, ok := o.GetProperty("host"); ok {
		if s := valueStr(v); s != "" {
			host = s
		}
	}
	port := defaultPort
	if v, ok := o.GetProperty("port"); ok {
		if n := valueInt(v); n > 0 {
			port = n
		}
	}
	// host 可含 scheme (https://...) 或仅主机名
	if strings.Contains(host, "://") {
		c.baseURL = strings.TrimRight(host, "/")
		if !strings.Contains(host, ":") || strings.HasPrefix(host, "https://") {
			// 已带 scheme 且未带端口时补端口
			if strings.Count(strings.TrimPrefix(strings.TrimPrefix(host, "https://"), "http://"), ":") == 0 {
				c.baseURL += ":" + strconv.Itoa(port)
			}
		}
	} else {
		c.baseURL = "https://" + host + ":" + strconv.Itoa(port)
	}
	if v, ok := o.GetProperty("user"); ok {
		if s := valueStr(v); s != "" {
			c.user = s
		}
	}
	if v, ok := o.GetProperty("password"); ok {
		c.password = valueStr(v)
	}
	if v, ok := o.GetProperty("insecure"); ok {
		c.insecure = valueBool(v, true)
	}
	if v, ok := o.GetProperty("timeout"); ok {
		if n := valueInt(v); n > 0 {
			c.timeout = time.Duration(n) * time.Second
		}
	}
	return c
}

// request 执行一次 Sunshine API 调用, 返回 (status, body, err)。
// 运行在 goroutine 中, 不触碰 VM。
func (c *client) request(method, path, body string) (int, []byte, error) {
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: c.insecure}, // #nosec G402 -- Sunshine 自签证书, 用户可选
	}
	cli := &http.Client{Transport: tr, Timeout: c.timeout}
	url := c.baseURL + path
	var rdr io.Reader
	if body != "" {
		rdr = bytes.NewBufferString(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.SetBasicAuth(c.user, c.password)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := cli.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20)) // 上限 16MB, 防日志接口撑爆
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, data, nil
}

// ===== JS 绑定 =====

// jsCreateClient(options) -> client 对象 (方法均返回 Promise<string>, body 原文, JS 侧 JSON.parse)。
func jsCreateClient(args ...object.Value) object.Value {
	var c *client
	if len(args) > 0 {
		if o, ok := args[0].(*object.Object); ok {
			c = newClientFromOptions(o)
		}
	}
	if c == nil {
		c = &client{baseURL: "https://127.0.0.1:47990", user: "admin", insecure: true, timeout: 10 * time.Second}
	}
	cli := c

	obj := object.NewObject()
	obj.SetProperty("baseURL", object.NewString(cli.baseURL))

	bind := func(name, method, path string, hasBody bool) {
		obj.SetProperty(name, object.NewBuiltin(name, func(args ...object.Value) object.Value {
			body := ""
			if hasBody && len(args) > 0 {
				body = valueStr(args[0])
			}
			return apiCall(cli, method, path, body)
		}))
	}

	// 路径含动态段的用闭包单独处理
	bind("apps", "GET", "/api/apps", false)
	bind("addApp", "POST", "/api/apps", true)
	bind("closeApp", "POST", "/api/apps/close", false)
	bind("clients", "GET", "/api/clients/list", false)
	bind("unpairAll", "POST", "/api/clients/unpair-all", false)
	bind("config", "GET", "/api/config", false)
	bind("setConfig", "POST", "/api/config", true)
	bind("logs", "GET", "/api/logs", false)
	bind("restart", "POST", "/api/restart", false)
	bind("pair", "POST", "/api/pin", true)

	// deleteApp(index) — DELETE /api/apps/{index}
	obj.SetProperty("deleteApp", object.NewBuiltin("deleteApp", func(args ...object.Value) object.Value {
		idx := valueInt(arg(args, 0))
		return apiCall(cli, "DELETE", "/api/apps/"+strconv.Itoa(idx), "")
	}))
	// unpair(uuid) — POST /api/clients/unpair, body {"uuid":"..."}
	obj.SetProperty("unpair", object.NewBuiltin("unpair", func(args ...object.Value) object.Value {
		uuid := valueStr(arg(args, 0))
		body := `{"uuid":` + strconv.Quote(uuid) + `}`
		return apiCall(cli, "POST", "/api/clients/unpair", body)
	}))

	return obj
}

// apiCall 执行请求并把结果 (HTTP 状态 + body) 以字符串 resolve。
// 采用与 agent.captureScreen 相同的跨线程纪律。
func apiCall(c *client, method, path, body string) object.Value {
	p := object.NewPromise()
	// pending task 保活: 否则脚本执行完主线程退出, goroutine 里的 HTTP 请求被取消,
	// await 永远等不到结果 (与 stdlib/http.go 的 fetch 同一纪律)。
	token := object.GlobalScheduler().AddPendingTask()
	go func() {
		defer object.GlobalScheduler().FinishPendingTask(token)
		status, data, err := c.request(method, path, body)
		postToLoop(func() {
			if err != nil {
				p.Reject(jsSunError("network-error", "%s %s: %v", method, path, err))
				return
			}
			if status < 200 || status >= 300 {
				p.Reject(jsSunError("http-error", "%s %s: HTTP %d: %s", method, path, status, strings.TrimSpace(string(data))))
				return
			}
			out := object.NewObject()
			out.SetProperty("status", object.NewNumber(float64(status)))
			out.SetProperty("body", object.NewString(string(data)))
			p.Resolve(out)
		})
	}()
	return p
}

// jsCompetitiveConfig 返回 4K60 竞技配置 (供审阅后传给 setConfig / 写入 sunshine.conf)。
// 数值来源: Sunshine 社区实测 (NVENC p1/llhq, GOP=1, 低延迟) + 本项目延迟预算分析。
func jsCompetitiveConfig(args ...object.Value) object.Value {
	// 支持 competitiveConfig({vendor:"nvenc"|"amf"|"qsv"|"vaapi"})
	vendor := "nvenc"
	if len(args) > 0 {
		if o, ok := args[0].(*object.Object); ok {
			if v, ok := o.GetProperty("vendor"); ok {
				if s := valueStr(v); s != "" {
					vendor = strings.ToLower(s)
				}
			}
		}
	}
	encoder := map[string]string{
		"nvenc": "nvenc", "amf": "amfenc", "qsv": "qsv", "vaapi": "vaapi",
	}[vendor]
	if encoder == "" {
		encoder = "nvenc"
	}

	o := object.NewObject()
	// Sunshine /api/config 的键名 (config.toml 风格)
	set := func(k, v string) { o.SetProperty(k, object.NewString(v)) }
	set("encoder", encoder)
	set("preset", "p1")                    // NVENC 最低延迟预设; AMF/QSV 侧忽略或映射
	set("tune", "ull")                     // ultra-low latency
	set("gop_size", "1")                   // 全 I 帧, 免 P/B 参考等待 (竞技关键)
	set("max_bitrate", "80000")            // 4K60 建议 ≥80Mbps (Kbps)
	set("fps", "60")
	set("width", "3840")
	set("height", "2160")
	set("adaptive_bitrate", "true")
	set("min_threads", "4")
	set("encoder_force_hw", "true")
	set("nvenc_fast_sync", "true")         // 减少 GPU 帧队列
	set("audio_buffer_duration", "40")
	// 说明性字段, 便于 UI 展示
	o.SetProperty("_note", object.NewString("按 vendor 调整: AMD 用 amfenc+quality, Intel 用 qsv+veryfast; 4K60 需有线千兆"))
	return o
}

// jsMoonlightLaunchCmd 生成 Moonlight 客户端启动命令 (字符串), 供 Gox 控制面拉起或展示。
// moonlight stream <host> --resolution 3840x2160 --fps 60 --bitrate 80000 --codec h265
func jsMoonlightLaunchCmd(args ...object.Value) object.Value {
	host := "192.168.1.10"
	app := ""
	w, h, fps, bitrate, codec := 3840, 2160, 60, 80000, "h265"
	if len(args) > 0 {
		if o, ok := args[0].(*object.Object); ok {
			if v, ok := o.GetProperty("host"); ok { if s := valueStr(v); s != "" { host = s } }
			if v, ok := o.GetProperty("app"); ok { app = valueStr(v) }
			if v, ok := o.GetProperty("width"); ok { if n := valueInt(v); n > 0 { w = n } }
			if v, ok := o.GetProperty("height"); ok { if n := valueInt(v); n > 0 { h = n } }
			if v, ok := o.GetProperty("fps"); ok { if n := valueInt(v); n > 0 { fps = n } }
			if v, ok := o.GetProperty("bitrate"); ok { if n := valueInt(v); n > 0 { bitrate = n } }
			if v, ok := o.GetProperty("codec"); ok { if s := valueStr(v); s != "" { codec = s } }
		}
	}
	var b strings.Builder
	b.WriteString("moonlight stream ")
	b.WriteString(host)
	if app != "" {
		b.WriteString(" -a ")
		b.WriteString(strconv.Quote(app))
	}
	fmt.Fprintf(&b, " --resolution %dx%d --fps %d --bitrate %d --codec %s", w, h, fps, bitrate, codec)
	return object.NewString(b.String())
}

// ===== 辅助 =====

func postToLoop(fn func()) {
	object.GlobalScheduler().SetTimeout(object.NewBuiltin("__sunshine_post", func(args ...object.Value) object.Value {
		fn()
		return object.UndefinedSingleton
	}), 0)
}

func arg(args []object.Value, i int) object.Value {
	if i < len(args) {
		return args[i]
	}
	return nil
}

func valueStr(v object.Value) string {
	switch x := v.(type) {
	case *object.String:
		return x.Value
	case *object.Number:
		return strconv.FormatFloat(x.Value, 'f', -1, 64)
	case *object.Boolean:
		if x.Value { return "true" }
		return "false"
	case *object.Null:
		return "null"
	case *object.Undefined:
		return "undefined"
	}
	return ""
}

func valueInt(v object.Value) int {
	switch x := v.(type) {
	case *object.Number:
		return int(x.Value)
	case *object.String:
		n, _ := strconv.Atoi(x.Value)
		return n
	case *object.Boolean:
		if x.Value { return 1 }
		return 0
	}
	return 0
}

func valueBool(v object.Value, def bool) bool {
	switch x := v.(type) {
	case *object.Boolean:
		return x.Value
	case *object.Number:
		return x.Value != 0
	case *object.String:
		return strings.EqualFold(x.Value, "true") || x.Value == "1"
	}
	return def
}

func jsSunError(code, format string, a ...interface{}) object.Value {
	o := object.NewObject()
	o.SetProperty("errCode", object.NewString(code))
	o.SetProperty("errMsg", object.NewString(fmt.Sprintf(format, a...)))
	return o
}

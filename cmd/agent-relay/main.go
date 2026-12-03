// Package main 是一个极简 WebSocket 信令中继, 用于演示 gx/agent 被控端。
//
// 端点:
//
//	/agent  被控端连接 (定时上报截屏帧, 接收控制指令)
//	/view   控制端连接 (收截屏帧, 发控制指令)
//
// 仅用于本地开发演示 —— 没有认证、没有 TLS、没有访问控制,
// 不要暴露到公网。生产部署请放在带鉴权与 wss 的网关之后。
//
// 性能优化要点 (游戏串流低延迟):
//   - 每个连接独立写 goroutine + 有界队列: 慢客户端不会阻塞其他订阅者;
//   - 视频帧队列满时丢弃最旧帧 (延迟优先, 宁可丢帧也不堆积);
//   - 控制指令走独立高优先级队列, 不被视频帧淹没;
//   - 写超时防止半开连接挂死写线程。
package main

import (
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	videoQueueSize    = 2 // 视频帧队列: 极短, 避免延迟累积
	controlQueueSize  = 32
	writeTimeout      = 5 * time.Second
	priorityThreshold = 4096 // 小于此的消息视为控制指令
)

// client 是一个订阅者。写入完全异步: broadcast 只做非阻塞入队。
// frame 携带原始消息类型, 保证二进制视频帧不被降级成文本帧。
type frame struct {
	typ  int
	data []byte
}

type client struct {
	conn     *websocket.Conn
	role     string
	videoQ   chan frame // 视频帧 (可丢弃)
	controlQ chan frame // 控制指令 (不可丢弃)
	done     chan struct{}
	once     sync.Once
}

func (c *client) close() {
	c.once.Do(func() { close(c.done) })
}

// enqueue 按消息类型选队列。视频帧队列满则丢最旧, 保证延迟有界。
func (c *client) enqueue(f frame, isVideo bool) {
	q := c.controlQ
	if isVideo {
		q = c.videoQ
	}
	select {
	case <-c.done:
		return
	default:
	}
	select {
	case q <- f:
	default:
		if isVideo {
			// 丢弃最旧帧, 给新帧腾位置 —— 宁可丢帧也不堆延迟
			select {
			case <-c.videoQ:
			default:
			}
			select {
			case c.videoQ <- f:
			default:
			}
		}
		// 控制队列满则丢弃: 正常情况下 32 深度足够, 满了说明客户端已失联
	}
}

// writePump 独占该连接的写权限, 按 控制优先 > 视频 的顺序取消息。
func (c *client) writePump() {
	defer c.conn.Close()
	for {
		// 优先排空控制队列 (低延迟输入转发)
		select {
		case <-c.done:
			return
		case f := <-c.controlQ:
			if err := c.write(f); err != nil {
				return
			}
			continue
		default:
		}
		select {
		case <-c.done:
			return
		case f := <-c.controlQ:
			if err := c.write(f); err != nil {
				return
			}
		case f := <-c.videoQ:
			if err := c.write(f); err != nil {
				return
			}
		}
	}
}

func (c *client) write(f frame) error {
	_ = c.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	if err := c.conn.WriteMessage(f.typ, f.data); err != nil {
		log.Printf("[relay] %s 写失败: %v", c.role, err)
		return err
	}
	return nil
}

type hub struct {
	mu      sync.RWMutex
	clients map[*client]bool
}

func newHub() *hub { return &hub{clients: make(map[*client]bool)} }

func (h *hub) add(c *client) {
	h.mu.Lock()
	h.clients[c] = true
	h.mu.Unlock()
	log.Printf("[relay] %s 接入 (clients=%d)", c.role, len(h.clients))
}

func (h *hub) remove(c *client) {
	h.mu.Lock()
	delete(h.clients, c)
	n := len(h.clients)
	h.mu.Unlock()
	c.close()
	log.Printf("[relay] %s 断开 (clients=%d)", c.role, n)
}

// broadcast 非阻塞入队, 不触碰任何 socket —— 关键: 不阻塞调用方 (读循环)。
func (h *hub) broadcast(src *client, toAgents bool, msgType int, msg []byte) {
	// 复制一份: msg 来自 ReadMessage, 生命周期仅限本次回调。
	owned := append([]byte(nil), msg...)
	isVideo := msgType == websocket.BinaryMessage || len(msg) > priorityThreshold
	h.mu.RLock()
	for c := range h.clients {
		if c == src {
			continue
		}
		if toAgents && c.role != "agent" {
			continue
		}
		if !toAgents && c.role != "view" {
			continue
		}
		c.enqueue(frame{typ: msgType, data: owned}, isVideo)
	}
	h.mu.RUnlock()
}

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true }, // 演示用; 生产必须校验 Origin
}

func main() {
	h := newHub()

	serve := func(role string, toAgents bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				log.Printf("[relay] 升级失败: %v", err)
				return
			}
			c := &client{
				conn:     conn,
				role:     role,
				videoQ:   make(chan frame, videoQueueSize),
				controlQ: make(chan frame, controlQueueSize),
				done:     make(chan struct{}),
			}
			h.add(c)
			go c.writePump()
			for {
				msgType, msg, err := conn.ReadMessage()
				if err != nil {
					break
				}
				h.broadcast(c, toAgents, msgType, msg)
			}
			h.remove(c)
		}
	}

	// /view 来的消息转发给 agent; /agent 来的消息转发给 view。
	http.HandleFunc("/agent", serve("agent", false))
	http.HandleFunc("/view", serve("view", true))
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("agent-relay: /agent 被控端, /view 控制端\n"))
	})

	log.Println("[relay] 监听 :9000  (ws://127.0.0.1:9000/agent | /view)")
	log.Fatal(http.ListenAndServe(":9000", nil))
}

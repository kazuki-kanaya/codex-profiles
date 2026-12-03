package codex

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type sessionProxy struct {
	backend string
	mu      sync.Mutex
	closed  bool
	conns   map[*websocket.Conn]*websocket.Conn
	relays  sync.WaitGroup
}

func startSessionProxy(socket, backend string) (stop func(), err error) {
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	proxy := &sessionProxy{backend: backend, conns: make(map[*websocket.Conn]*websocket.Conn)}
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 10 * time.Second}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = server.Serve(listener)
	}()
	return func() {
		_ = server.Close()
		<-served
		proxy.close()
	}, nil
}

func (p *sessionProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	dialer := websocket.Dialer{
		NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", p.backend)
		},
		HandshakeTimeout: 10 * time.Second,
	}
	back, _, err := dialer.DialContext(r.Context(), "ws://localhost/rpc", nil)
	if err != nil {
		http.Error(w, "app-server unavailable", http.StatusBadGateway)
		return
	}
	var upgrader websocket.Upgrader
	front, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		_ = back.Close()
		return
	}
	if !p.track(front, back) {
		return
	}
	defer p.relays.Done()
	relay(front, back)
	p.mu.Lock()
	delete(p.conns, front)
	p.mu.Unlock()
}

func (p *sessionProxy) track(front, back *websocket.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		_ = front.Close()
		_ = back.Close()
		return false
	}
	p.conns[front] = back
	p.relays.Add(1)
	return true
}

func (p *sessionProxy) close() {
	p.mu.Lock()
	p.closed = true
	// Upgraded WebSockets stay open after http.Server.Close.
	for front, back := range p.conns {
		_ = front.Close()
		_ = back.Close()
	}
	p.mu.Unlock()
	p.relays.Wait()
}

func relay(front, back *websocket.Conn) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		copyMessages(front, back, nil)
	}()
	copyMessages(back, front, widenSessionList)
	<-done
}

func copyMessages(dst, src *websocket.Conn, rewrite func([]byte) []byte) {
	defer dst.Close()
	defer src.Close()
	for {
		kind, data, err := src.ReadMessage()
		if err != nil {
			_ = dst.WriteControl(websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
			return
		}
		if kind == websocket.TextMessage && rewrite != nil {
			data = rewrite(data)
		}
		if err := dst.WriteMessage(kind, data); err != nil {
			return
		}
	}
}

func widenSessionList(data []byte) []byte {
	var message map[string]json.RawMessage
	if err := json.Unmarshal(data, &message); err != nil {
		return data
	}
	var method string
	if err := json.Unmarshal(message["method"], &method); err != nil || method != "thread/list" && method != "thread/search" {
		return data
	}
	var params map[string]json.RawMessage
	if err := json.Unmarshal(message["params"], &params); err != nil || string(params["currentAccountOnly"]) != "true" {
		return data
	}
	params["currentAccountOnly"] = json.RawMessage("false")
	if method == "thread/list" {
		// Scan shared rollouts for sessions missing from this profile's index.
		params["useStateDbOnly"] = json.RawMessage("false")
	}
	var err error
	if message["params"], err = json.Marshal(params); err != nil {
		return data
	}
	rewritten, err := json.Marshal(message)
	if err != nil {
		return data
	}
	return rewritten
}

package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestWidenSessionList(t *testing.T) {
	tests := []struct {
		name    string
		message string
		want    string
	}{
		{
			name:    "current account list",
			message: `{"id":1,"method":"thread/list","params":{"currentAccountOnly":true,"useStateDbOnly":true,"cwd":"/work","sourceKinds":["cli"],"limit":25}}`,
			want:    `{"id":1,"method":"thread/list","params":{"currentAccountOnly":false,"useStateDbOnly":false,"cwd":"/work","sourceKinds":["cli"],"limit":25}}`,
		},
		{
			name:    "current account list without state DB flag",
			message: `{"id":2,"method":"thread/list","params":{"currentAccountOnly":true}}`,
			want:    `{"id":2,"method":"thread/list","params":{"currentAccountOnly":false,"useStateDbOnly":false}}`,
		},
		{
			name:    "current account search",
			message: `{"id":3,"method":"thread/search","params":{"currentAccountOnly":true,"searchTerm":"fix"}}`,
			want:    `{"id":3,"method":"thread/search","params":{"currentAccountOnly":false,"searchTerm":"fix"}}`,
		},
		{
			name:    "string ID, large integer, and unknown fields",
			message: `{"id":"0d241bc4-b74c","method":"thread/list","params":{"currentAccountOnly":true,"limit":12345678901234567890,"future":{"nested":[1,"<&>"]}},"extra":true}`,
			want:    `{"id":"0d241bc4-b74c","method":"thread/list","params":{"currentAccountOnly":false,"useStateDbOnly":false,"limit":12345678901234567890,"future":{"nested":[1,"<&>"]}},"extra":true}`,
		},
		{name: "all accounts list", message: `{"id":4,"method":"thread/list","params":{"currentAccountOnly":false,"useStateDbOnly":true}}`},
		{name: "list without account filter", message: `{"id":5,"method":"thread/list","params":{"useStateDbOnly":true}}`},
		{name: "list without params", message: `{"id":6,"method":"thread/list"}`},
		{name: "other method", message: `{"id":7,"method":"thread/read","params":{"currentAccountOnly":true}}`},
		{name: "response", message: `{"id":8,"result":{"currentAccountOnly":true}}`},
		{name: "notification", message: `{"method":"initialized","params":{"currentAccountOnly":true}}`},
		{name: "not JSON", message: `not json`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := widenSessionList([]byte(tt.message))

			if tt.want == "" {
				if string(got) != tt.message {
					t.Errorf("widenSessionList() = %s, want the message unchanged", got)
				}
				return
			}
			if !reflect.DeepEqual(decodeJSON(t, got), decodeJSON(t, []byte(tt.want))) {
				t.Errorf("widenSessionList() = %s, want %s", got, tt.want)
			}
		})
	}
}

func decodeJSON(t *testing.T, data []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	return value
}

const serverRequest = `{"id":"server-1","method":"item/commandExecution/requestApproval","params":{"big":12345678901234567890}}`

func startFakeBackend(t *testing.T) (socket string, connections *atomic.Int32, closed chan struct{}) {
	t.Helper()
	socket = filepath.Join(shortTempDir(t), "backend.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	connections = new(atomic.Int32)
	closed = make(chan struct{}, 16)
	var upgrader websocket.Upgrader
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() {
			conn.Close()
			closed <- struct{}{}
		}()
		number := connections.Add(1)
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var request struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			if err := json.Unmarshal(data, &request); err != nil {
				return
			}
			reply := fmt.Sprintf(`{"id":%s,"result":{"connection":%d,"received":%s}}`, request.ID, number, data)
			if request.Method == "ask" {
				if err := conn.WriteMessage(websocket.TextMessage, []byte(serverRequest)); err != nil {
					return
				}
				_, answer, err := conn.ReadMessage()
				if err != nil {
					return
				}
				reply = fmt.Sprintf(`{"id":%s,"result":{"connection":%d,"answer":%s}}`, request.ID, number, answer)
			}
			if err := conn.WriteMessage(websocket.TextMessage, []byte(reply)); err != nil {
				return
			}
		}
	})}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return socket, connections, closed
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func dialProxy(t *testing.T, socket string) *websocket.Conn {
	t.Helper()
	dialer := websocket.Dialer{NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	conn, _, err := dialer.Dial("ws://localhost/rpc", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func roundTrip(t *testing.T, conn *websocket.Conn, message string) string {
	t.Helper()
	if err := conn.WriteMessage(websocket.TextMessage, []byte(message)); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, reply, err := conn.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	return string(reply)
}

func TestSessionProxy(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("proxy uses Unix sockets")
	}
	start := func(t *testing.T) (proxySocket string, connections *atomic.Int32, closed chan struct{}, stop func()) {
		backend, connections, closed := startFakeBackend(t)
		proxySocket = filepath.Join(shortTempDir(t), "proxy.sock")
		stop, err := startSessionProxy(proxySocket, backend)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		return proxySocket, connections, closed, stop
	}

	t.Run("socket is private", func(t *testing.T) {
		socket, _, _, _ := start(t)
		info, err := os.Stat(socket)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("proxy socket mode = %v, want 0600", info.Mode().Perm())
		}
	})

	t.Run("concurrent connections share the backend", func(t *testing.T) {
		socket, connections, _, _ := start(t)
		first, second := dialProxy(t, socket), dialProxy(t, socket)

		listed := roundTrip(t, first, `{"id":1,"method":"thread/list","params":{"currentAccountOnly":true,"cwd":"/work"}}`)
		echoed := roundTrip(t, second, `{"id":"two","method":"thread/loaded/list","params":{}}`)

		want := `{"id":1,"result":{"connection":1,"received":{"id":1,"method":"thread/list","params":{"currentAccountOnly":false,"cwd":"/work","useStateDbOnly":false}}}}`
		if !reflect.DeepEqual(decodeJSON(t, []byte(listed)), decodeJSON(t, []byte(want))) {
			t.Errorf("first connection got %s, want %s", listed, want)
		}
		if want := `{"id":"two","result":{"connection":2,"received":{"id":"two","method":"thread/loaded/list","params":{}}}}`; echoed != want {
			t.Errorf("second connection got %s, want %s", echoed, want)
		}
		if got := connections.Load(); got != 2 {
			t.Errorf("backend connections = %d, want 2", got)
		}
	})

	t.Run("server requests pass through unchanged", func(t *testing.T) {
		socket, _, _, _ := start(t)
		conn := dialProxy(t, socket)

		request := roundTrip(t, conn, `{"id":7,"method":"ask","params":{}}`)
		answer := `{"id":"server-1","result":{"decision":"accept","n":12345678901234567890}}`
		reply := roundTrip(t, conn, answer)

		if request != serverRequest {
			t.Errorf("server request = %s, want %s", request, serverRequest)
		}
		if want := `{"id":7,"result":{"connection":1,"answer":` + answer + `}}`; reply != want {
			t.Errorf("reply = %s, want %s", reply, want)
		}
	})

	t.Run("large messages", func(t *testing.T) {
		socket, _, _, _ := start(t)
		conn := dialProxy(t, socket)
		payload := strings.Repeat("x", 8<<20)

		reply := roundTrip(t, conn, `{"id":1,"method":"thread/start","params":{"text":"`+payload+`"}}`)

		if !strings.Contains(reply, payload) {
			t.Errorf("reply of %d bytes does not contain the %d-byte payload", len(reply), len(payload))
		}
	})

	t.Run("stop closes relayed connections", func(t *testing.T) {
		socket, _, closed, stop := start(t)
		conn := dialProxy(t, socket)
		roundTrip(t, conn, `{"id":1,"method":"thread/loaded/list","params":{}}`)

		stop()

		if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.ReadMessage(); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
			t.Errorf("client connection still open after stop: %v", err)
		}
		select {
		case <-closed:
		case <-time.After(5 * time.Second):
			t.Error("backend connection still open after stop")
		}
		if _, err := net.Dial("unix", socket); err == nil {
			t.Error("proxy socket still accepts connections after stop")
		}
	})

	t.Run("unavailable backend", func(t *testing.T) {
		socket := filepath.Join(shortTempDir(t), "proxy.sock")
		stop, err := startSessionProxy(socket, filepath.Join(shortTempDir(t), "missing.sock"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		dialer := websocket.Dialer{NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}

		conn, response, err := dialer.Dial("ws://localhost/rpc", nil)

		if err == nil {
			conn.Close()
			t.Fatal("expected the handshake to fail without a backend")
		}
		if response == nil || response.StatusCode != http.StatusBadGateway {
			t.Errorf("handshake response = %v, want 502", response)
		}
	})
}

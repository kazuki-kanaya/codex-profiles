package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// invocation is what the fake codex records about each run.
type invocation struct {
	CodexHome  string
	Args       []string
	SocketMode string
	DirMode    string
	Received   map[string]any
}

// TestFakeCodex stands in for codex when the CLI tests put it on PATH.
func TestFakeCodex(t *testing.T) {
	if os.Getenv("CODEX_PROFILES_TEST_FAKE") == "" {
		return
	}
	run := invocation{CodexHome: os.Getenv("CODEX_HOME"), Args: os.Args[slices.Index(os.Args, "--")+1:]}
	exitCode, _ := strconv.Atoi(os.Getenv("CODEX_PROFILES_TEST_EXIT"))
	switch {
	case slices.Equal(run.Args, []string{"app-server", "daemon", "start"}):
		record(t, run)
		fmt.Fprintln(os.Stderr, `{"stage":"process_spawn","outcome":"succeeded"}`)
		fmt.Print(os.Getenv("CODEX_PROFILES_TEST_DAEMON"))
		exitCode, _ = strconv.Atoi(os.Getenv("CODEX_PROFILES_TEST_DAEMON_EXIT"))
	case len(run.Args) == 3 && run.Args[0] == "--remote" && run.Args[2] == "resume":
		socket := strings.TrimPrefix(run.Args[1], "unix://")
		for path, mode := range map[string]*string{socket: &run.SocketMode, filepath.Dir(socket): &run.DirMode} {
			if info, err := os.Stat(path); err == nil {
				*mode = info.Mode().Perm().String()
			}
		}
		run.Received = listThroughProxy(t, socket)
		record(t, run)
		if ready := os.Getenv("CODEX_PROFILES_TEST_READY"); ready != "" {
			if err := os.WriteFile(ready, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Minute)
		}
	default:
		record(t, run)
	}
	os.Exit(exitCode)
}

// listThroughProxy sends the request of the native session picker and returns
// the parameters the app-server received.
func listThroughProxy(t *testing.T, socket string) map[string]any {
	dialer := websocket.Dialer{NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	conn, _, err := dialer.Dial("ws://localhost/rpc", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	request := `{"id":"list-1","method":"thread/list","params":{"currentAccountOnly":true,"useStateDbOnly":true,"cwd":"/work","limit":25}}`
	if err := conn.WriteMessage(websocket.TextMessage, []byte(request)); err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Result map[string]any `json:"result"`
	}
	if err := conn.ReadJSON(&reply); err != nil {
		t.Fatal(err)
	}
	return reply.Result
}

func record(t *testing.T, run invocation) {
	data, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	log, err := os.OpenFile(os.Getenv("CODEX_PROFILES_TEST_LOG"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	if _, err := log.Write(append(data, '\n')); err != nil {
		t.Fatal(err)
	}
}

// startBackend serves an app-server stand-in that answers each request with
// the parameters it received.
func startBackend(t *testing.T) string {
	dir, err := os.MkdirTemp("", "cp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "backend.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var upgrader websocket.Upgrader
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var request struct {
				ID     json.RawMessage `json:"id"`
				Params json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(data, &request); err != nil {
				return
			}
			reply := fmt.Sprintf(`{"id":%s,"result":%s}`, request.ID, request.Params)
			if err := conn.WriteMessage(websocket.TextMessage, []byte(reply)); err != nil {
				return
			}
		}
	})}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return socket
}

func TestCLIResume(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Codex helper requires a POSIX shell")
	}
	cli := filepath.Join(t.TempDir(), "codex-profiles")
	if output, err := exec.Command("go", "build", "-o", cli, ".").CombinedOutput(); err != nil {
		t.Fatalf("build CLI: %v\n%s", err, output)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	backend := startBackend(t)
	// The native picker's listing, widened to every account; other fields stay as sent.
	widened := map[string]any{"currentAccountOnly": false, "useStateDbOnly": false, "cwd": "/work", "limit": float64(25)}
	picker := []string{"--remote", "unix://PROXY", "resume"}

	tests := []struct {
		name       string
		args       []string
		daemon     string
		daemonExit int
		exit       int
		terminate  bool
		wantExit   int
		wantDaemon bool
		wantLaunch []string
		wantOutput string
	}{
		{name: "native picker", args: []string{"main", "resume"}, wantDaemon: true, wantLaunch: picker},
		{name: "picker exit code", args: []string{"main", "resume"}, exit: 17, wantExit: 17, wantDaemon: true, wantLaunch: picker},
		{name: "terminated picker", args: []string{"main", "resume"}, terminate: true, wantExit: 1, wantDaemon: true, wantLaunch: picker},
		{name: "daemon start failure", args: []string{"main", "resume"}, daemonExit: 3, wantExit: 1, wantDaemon: true, wantOutput: "process_spawn"},
		{name: "daemon output without socket path", args: []string{"main", "resume"}, daemon: `{"status":"started"}`, wantExit: 1, wantDaemon: true},
		{name: "daemon output not JSON", args: []string{"main", "resume"}, daemon: "started", wantExit: 1, wantDaemon: true},
		{name: "daemon relative socket path", args: []string{"main", "resume"}, daemon: `{"socketPath":"app-server-control.sock"}`, wantExit: 1, wantDaemon: true},
		{name: "daemon socket missing", args: []string{"main", "resume"}, daemon: `{"socketPath":"/nonexistent/app-server-control.sock"}`, wantExit: 1, wantDaemon: true},
		{name: "missing profile", args: []string{"other", "resume"}, wantExit: 1},
		{name: "symlinked profile", args: []string{"link", "resume"}, wantExit: 1},
		{name: "resume ID forwarded", args: []string{"main", "resume", "id-c"}, wantLaunch: []string{"resume", "id-c"}},
		{name: "resume --last forwarded", args: []string{"main", "resume", "--last"}, wantLaunch: []string{"resume", "--last"}},
		{name: "other arguments forwarded", args: []string{"main", "exec", "resume"}, exit: 5, wantExit: 5, wantLaunch: []string{"exec", "resume"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			baseDir := filepath.Join(root, "profiles")
			profileDir := filepath.Join(baseDir, "main")
			bin := filepath.Join(root, "bin")
			logPath := filepath.Join(root, "invocations")
			for _, dir := range []string{profileDir, bin} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(profileDir, filepath.Join(baseDir, "link")); err != nil {
				t.Fatal(err)
			}
			// Like the real daemon, report a socket path that links to the socket.
			socketLink := filepath.Join(profileDir, "app-server-control", "app-server-control.sock")
			if err := os.MkdirAll(filepath.Dir(socketLink), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(backend, socketLink); err != nil {
				t.Fatal(err)
			}
			daemon := tt.daemon
			if daemon == "" {
				daemon = `{"status":"alreadyRunning","socketPath":"` + socketLink + `"}` + "\n"
			}
			helper := "#!/bin/sh\nexec \"$CODEX_PROFILES_TEST_BINARY\" -test.run=^TestFakeCodex$ -- \"$@\"\n"
			if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(helper), 0o700); err != nil {
				t.Fatal(err)
			}
			ready := ""
			if tt.terminate {
				ready = filepath.Join(root, "ready")
			}
			command := exec.Command(cli, tt.args...)
			command.Env = append(os.Environ(),
				"HOME="+root,
				"PATH="+bin,
				"CODEX_HOME="+filepath.Join(root, "parent-home"),
				"CODEX_PROFILES_HOME="+baseDir,
				"CODEX_PROFILES_TEST_FAKE=1",
				"CODEX_PROFILES_TEST_BINARY="+binary,
				"CODEX_PROFILES_TEST_LOG="+logPath,
				"CODEX_PROFILES_TEST_DAEMON="+daemon,
				"CODEX_PROFILES_TEST_DAEMON_EXIT="+strconv.Itoa(tt.daemonExit),
				"CODEX_PROFILES_TEST_EXIT="+strconv.Itoa(tt.exit),
				"CODEX_PROFILES_TEST_READY="+ready,
			)
			var output bytes.Buffer
			command.Stdout = &output
			command.Stderr = &output
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			pickerPID := 0
			if tt.terminate {
				pickerPID = waitForPID(t, ready)
				if err := command.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			}

			err := command.Wait()

			exitCode := 0
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				exitCode = exitErr.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if exitCode != tt.wantExit {
				t.Errorf("exit code = %d, want %d; output:\n%s", exitCode, tt.wantExit, output.String())
			}
			if !strings.Contains(output.String(), tt.wantOutput) {
				t.Errorf("output does not contain %q:\n%s", tt.wantOutput, output.String())
			}
			if pickerPID != 0 && syscall.Kill(pickerPID, 0) == nil {
				t.Errorf("picker process %d still running after the CLI exited", pickerPID)
			}
			runs := readInvocations(t, logPath)
			if tt.wantDaemon {
				if len(runs) == 0 || !slices.Equal(runs[0].Args, []string{"app-server", "daemon", "start"}) || runs[0].CodexHome != profileDir {
					t.Fatalf("expected daemon start with CODEX_HOME = %s first, got %+v", profileDir, runs)
				}
				runs = runs[1:]
			}
			switch {
			case tt.wantLaunch == nil:
				if len(runs) != 0 {
					t.Errorf("expected Codex not to be launched, got %+v", runs)
				}
			case len(runs) != 1 || runs[0].CodexHome != profileDir:
				t.Errorf("expected one Codex launch with CODEX_HOME = %s, got %+v", profileDir, runs)
			case tt.wantLaunch[0] != "--remote":
				if !slices.Equal(runs[0].Args, tt.wantLaunch) {
					t.Errorf("Codex arguments = %q, want %q", runs[0].Args, tt.wantLaunch)
				}
			default:
				requirePicker(t, runs[0], widened)
			}
			if _, err := os.Lstat(filepath.Join(baseDir, "other")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("a missing profile was created: %v", err)
			}
		})
	}
}

// requirePicker checks that the native picker ran against a private proxy that
// widened its listing and was removed when the CLI exited.
func requirePicker(t *testing.T, run invocation, widened map[string]any) {
	t.Helper()
	if len(run.Args) != 3 || run.Args[2] != "resume" || !strings.HasPrefix(run.Args[1], "unix:///") {
		t.Fatalf("Codex arguments = %q, want --remote unix://PROXY resume", run.Args)
	}
	if run.SocketMode != "-rw-------" || run.DirMode != "-rwx------" {
		t.Errorf("proxy socket mode = %q in a directory with mode %q, want private", run.SocketMode, run.DirMode)
	}
	if !reflect.DeepEqual(run.Received, widened) {
		t.Errorf("app-server received %v, want %v", run.Received, widened)
	}
	dir := filepath.Dir(strings.TrimPrefix(run.Args[1], "unix://"))
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("proxy directory %s left behind: %v", dir, err)
	}
}

func waitForPID(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			pid, err := strconv.Atoi(string(data))
			if err != nil {
				t.Fatal(err)
			}
			return pid
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("picker did not start")
	return 0
}

func readInvocations(t *testing.T, path string) []invocation {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var runs []invocation
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var run invocation
		if err := json.Unmarshal([]byte(line), &run); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, run)
	}
	return runs
}

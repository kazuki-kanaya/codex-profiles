package codex

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

type appServerReply struct {
	Result string
	Error  string
}

type appServerStart struct {
	CodexHome     string
	SQLiteHome    string
	SQLiteHomeSet bool
	Args          []string
}

type appServerRequest struct {
	ID     *int            `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

func setupAppServer(t *testing.T, replies map[string]appServerReply) (codexHome, logPath string) {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Codex helper requires a POSIX shell")
	}
	root := t.TempDir()
	codexHome = filepath.Join(root, "profile home")
	logPath = filepath.Join(root, "app-server.log")
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	helper := "#!/bin/sh\nCODEX_PROFILES_TEST_MODE=app-server exec \"$CODEX_PROFILES_TEST_BINARY\" -test.run=^TestAppServerProcess$ -- \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(helper), 0o700); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(replies)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("CODEX_PROFILES_TEST_BINARY", binary)
	t.Setenv("CODEX_PROFILES_TEST_MODE", "")
	t.Setenv("CODEX_PROFILES_TEST_LOG", logPath)
	t.Setenv("CODEX_PROFILES_TEST_REPLIES", string(data))
	t.Setenv("CODEX_HOME", filepath.Join(root, "parent-home"))
	t.Setenv("CODEX_SQLITE_HOME", "")
	if err := os.Unsetenv("CODEX_SQLITE_HOME"); err != nil {
		t.Fatal(err)
	}
	return codexHome, logPath
}

func readAppServerLog(t *testing.T, logPath, codexHome string) []appServerRequest {
	t.Helper()
	file, err := os.Open(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	if !scanner.Scan() {
		t.Fatalf("app-server log is empty: %v", scanner.Err())
	}
	var start appServerStart
	if err := json.Unmarshal(scanner.Bytes(), &start); err != nil {
		t.Fatal(err)
	}
	if start.CodexHome != codexHome {
		t.Errorf("CODEX_HOME = %q, want %q", start.CodexHome, codexHome)
	}
	if start.SQLiteHomeSet {
		t.Errorf("CODEX_SQLITE_HOME was set to %q, want it left unset", start.SQLiteHome)
	}
	if !slices.Equal(start.Args, []string{"app-server"}) {
		t.Errorf("Codex arguments = %q, want app-server", start.Args)
	}
	var requests []appServerRequest
	for scanner.Scan() {
		var request appServerRequest
		if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
			t.Fatal(err)
		}
		requests = append(requests, request)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(requests) < 2 || requests[0].Method != "initialize" || requests[1].Method != "initialized" || requests[1].ID != nil {
		t.Errorf("app-server was not initialized first: %+v", requests)
	}
	return requests
}

func TestAppServerProcess(t *testing.T) {
	if os.Getenv("CODEX_PROFILES_TEST_MODE") != "app-server" {
		return
	}
	var replies map[string]appServerReply
	if err := json.Unmarshal([]byte(os.Getenv("CODEX_PROFILES_TEST_REPLIES")), &replies); err != nil {
		t.Fatal(err)
	}
	log, err := os.OpenFile(os.Getenv("CODEX_PROFILES_TEST_LOG"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.Index(os.Args, "--")
	if index < 0 {
		t.Fatal("missing helper arguments")
	}
	start := appServerStart{CodexHome: os.Getenv("CODEX_HOME"), Args: os.Args[index+1:]}
	start.SQLiteHome, start.SQLiteHomeSet = os.LookupEnv("CODEX_SQLITE_HOME")
	if err := json.NewEncoder(log).Encode(start); err != nil {
		t.Fatal(err)
	}

	decoder := json.NewDecoder(os.Stdin)
	for {
		var message json.RawMessage
		if err := decoder.Decode(&message); err != nil {
			os.Exit(0)
		}
		if _, err := fmt.Fprintf(log, "%s\n", message); err != nil {
			t.Fatal(err)
		}
		var request appServerRequest
		if err := json.Unmarshal(message, &request); err != nil {
			t.Fatal(err)
		}
		if request.ID == nil {
			continue
		}
		fmt.Printf("{\"method\":\"thread/started\",\"params\":{}}\n{\"id\":%d,\"result\":{}}\n", *request.ID+1000)
		reply, ok := replies[request.Method]
		switch {
		case !ok:
			fmt.Printf("{\"id\":%d,\"error\":{\"message\":%q}}\n", *request.ID, "unexpected request "+request.Method)
		case reply.Error != "":
			fmt.Printf("{\"id\":%d,\"error\":{\"message\":%q}}\n", *request.ID, reply.Error)
		default:
			fmt.Printf("{\"id\":%d,\"result\":%s}\n", *request.ID, reply.Result)
		}
	}
}

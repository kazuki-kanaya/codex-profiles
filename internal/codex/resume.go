package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
)

func Resume(ctx context.Context, codexHome string) error {
	backend, err := startDaemon(ctx, codexHome)
	if err != nil {
		return err
	}
	// Use /tmp to keep the Unix socket path short.
	dir, err := os.MkdirTemp("/tmp", "codex-profiles-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "proxy.sock")
	stop, err := startSessionProxy(socket, backend)
	if err != nil {
		return err
	}
	defer stop()

	cmd := exec.CommandContext(ctx, "codex", "--remote", "unix://"+socket, "resume")
	cmd.Env = append(os.Environ(), "CODEX_HOME="+codexHome)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer func() {
		signal.Stop(signals)
		close(signals)
	}()
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		for sig := range signals {
			// The terminal sends Ctrl-C to the picker directly.
			if sig == syscall.SIGTERM {
				_ = cmd.Process.Signal(sig)
			}
		}
	}()
	return cmd.Wait()
}

func startDaemon(ctx context.Context, codexHome string) (string, error) {
	cmd := exec.CommandContext(ctx, "codex", "app-server", "daemon", "start")
	cmd.Env = append(os.Environ(), "CODEX_HOME="+codexHome)
	output, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", fmt.Errorf("start app-server daemon: %v\n%s", err, bytes.TrimSpace(exitErr.Stderr))
		}
		return "", fmt.Errorf("start app-server daemon: %w", err)
	}
	var result struct {
		SocketPath string `json:"socketPath"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		return "", fmt.Errorf("read app-server daemon start output: %w", err)
	}
	if !filepath.IsAbs(result.SocketPath) {
		return "", fmt.Errorf("app-server daemon start reported no absolute socket path: %q", result.SocketPath)
	}
	socket, err := filepath.EvalSymlinks(result.SocketPath)
	if err != nil {
		return "", fmt.Errorf("find app-server daemon socket: %w", err)
	}
	return socket, nil
}

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type testRun struct {
	uri  string
	name string
}

type testRunner struct {
	ctx    context.Context
	output io.Writer
	mu     sync.Mutex
	active map[string]bool
}

func (runner *testRunner) start(test testRun, documents map[string]lspDocument) {
	dir := filepath.Dir(fileURIPath(test.uri))
	runner.mu.Lock()
	if runner.active[dir] {
		runner.mu.Unlock()
		runner.notify("window/showMessage", 3, "A Go test is already running in this package.")
		return
	}
	runner.active[dir] = true
	runner.mu.Unlock()

	buffers := make(map[string]string)
	for path, document := range documents {
		if filepath.Dir(path) == dir && strings.HasSuffix(path, ".go") {
			buffers[path] = document.Text
		}
	}
	go func() {
		ctx, cancel := context.WithTimeout(runner.ctx, 2*time.Minute)
		defer cancel()
		log, err := runGoTest(ctx, dir, test.name, buffers)
		runner.mu.Lock()
		delete(runner.active, dir)
		runner.mu.Unlock()
		if runner.ctx.Err() != nil {
			return
		}
		if log != "" {
			runner.notify("window/logMessage", 3, "go test "+test.name+"\n"+log)
		}
		if err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				runner.notify("window/showMessage", 1, test.name+": timed out.")
			} else {
				runner.notify("window/showMessage", 1, test.name+": "+testFailure(log, err))
			}
			return
		}
		switch {
		case strings.Contains(log, "--- SKIP: "+test.name+" ") || strings.Contains(log, "warning: no tests to run"):
			runner.notify("window/showMessage", 3, test.name+": skipped.")
		case strings.Contains(log, "--- PASS: "+test.name+" "):
			runner.notify("window/showMessage", 3, test.name+": passed.")
		default:
			runner.notify("window/showMessage", 3, test.name+": go test completed. See the language server log for output.")
		}
	}()
}

func (runner *testRunner) notify(method string, level int, message string) {
	_ = writeLSPMessage(runner.output, map[string]any{
		"method": method,
		"params": map[string]any{"type": level, "message": message},
	})
}

func runGoTest(ctx context.Context, dir, name string, buffers map[string]string) (string, error) {
	temp, err := os.MkdirTemp("", "zed-go-test-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temp)
	replacements := make(map[string]string)
	for path, text := range buffers {
		if saved, err := os.ReadFile(path); err == nil && string(saved) == text {
			continue
		}
		copyPath := filepath.Join(temp, filepath.Base(path))
		if err := os.WriteFile(copyPath, []byte(text), 0o600); err != nil {
			return "", err
		}
		replacements[path] = copyPath
	}

	args := []string{"test", "-count=1", "-v", "-timeout=90s", "-run", "^" + regexp.QuoteMeta(name) + "$"}
	if len(replacements) != 0 {
		overlay := filepath.Join(temp, "overlay.json")
		data, err := json.Marshal(map[string]any{"Replace": replacements})
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(overlay, data, 0o600); err != nil {
			return "", err
		}
		args = append(args, "-overlay", overlay)
	}
	cmd := exec.CommandContext(ctx, "go", append(args, ".")...)
	cmd.Dir = dir
	cmd.WaitDelay = 2 * time.Second
	var output testOutput
	cmd.Stdout, cmd.Stderr = &output, &output
	err = cmd.Run()
	return strings.TrimSpace(output.buffer.String()), err
}

type testOutput struct {
	buffer bytes.Buffer
}

func (output *testOutput) Write(data []byte) (int, error) {
	const limit = 16 * 1024
	if len(data) >= limit {
		output.buffer.Reset()
		_, _ = output.buffer.Write(data[len(data)-limit:])
	} else {
		if overflow := output.buffer.Len() + len(data) - limit; overflow > 0 {
			output.buffer.Next(overflow)
		}
		_, _ = output.buffer.Write(data)
	}
	return len(data), nil
}

func testFailure(log string, err error) string {
	for _, line := range strings.Split(log, "\n") {
		if line := strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "===") && !strings.HasPrefix(line, "---") && !strings.HasPrefix(line, "FAIL") {
			line := []rune(line)
			if len(line) > 160 {
				return fmt.Sprintf("failed. %s…", string(line[:160]))
			}
			return "failed. " + string(line)
		}
	}
	return "failed. " + err.Error()
}

//go:build linux || darwin

package runner

import (
	"agentflow/internal/domain"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func codexNativeSlice(v any) []any     { x, _ := v.([]any); return x }
func codexNativeString(v any) string   { x, _ := v.(string); return x }
func codexNativeQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

func TestCodexSOPRunnerNativeCLIToolAndResume(t *testing.T) {
	if os.Getenv("AGENTFLOW_TEST_NATIVE_PROVIDERS") != "1" {
		t.Skip("set AGENTFLOW_TEST_NATIVE_PROVIDERS=1 for installed CLI")
	}
	binary, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTFLOW_CODEX_BIN", binary)
	t.Setenv("AGENTFLOW_BROWSER", "off")
	workspace := t.TempDir()
	var mu sync.Mutex
	turn, requests := 1, 0
	originators := map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" || r.Method != "POST" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "bad body", 400)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		requests++
		originators[r.Header.Get("originator")] = true
		if r.Header.Get("Authorization") != "Bearer fake-model-key" {
			t.Error("model key not bound")
		}
		marker := fmt.Sprintf("TOOL_OK_%d", turn)
		verified := false
		for _, raw := range codexNativeSlice(body["input"]) {
			item, _ := raw.(map[string]any)
			if codexNativeString(item["type"]) == "function_call_output" {
				v, _ := json.Marshal(item["output"])
				if strings.Contains(string(v), marker) {
					verified = true
				}
			}
		}
		var item map[string]any
		if !verified {
			tool := ""
			for _, raw := range codexNativeSlice(body["tools"]) {
				candidate, _ := raw.(map[string]any)
				name := codexNativeString(candidate["name"])
				if name == "exec_command" || name == "shell_command" || name == "shell" {
					tool = name
					break
				}
			}
			if tool == "" {
				http.Error(w, "no shell tool", 400)
				t.Error("real CLI has no shell tool")
				return
			}
			script := fmt.Sprintf("import os,pathlib; assert os.getcwd()==%q; assert os.getenv('HOME')!=%q; pathlib.Path('native-artifact.txt').write_text(%q); print(%q)", workspace, os.Getenv("HOME"), marker, marker)
			cmd := "python3 -c " + codexNativeQuote(script)
			args := map[string]any{"cmd": cmd, "max_output_tokens": 1000, "yield_time_ms": 1000}
			if tool == "shell_command" {
				args = map[string]any{"command": cmd, "timeout_ms": 10000, "login": false}
			}
			if tool == "shell" {
				args = map[string]any{"command": []string{"sh", "-c", cmd}, "timeout_ms": 10000}
			}
			a, _ := json.Marshal(args)
			item = map[string]any{"id": fmt.Sprintf("fc_%d", turn), "type": "function_call", "call_id": fmt.Sprintf("call_%d", turn), "name": tool, "arguments": string(a), "status": "completed"}
		} else {
			item = map[string]any{"id": "msg", "type": "message", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": marker, "annotations": []any{}}}}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		emit := func(kind string, fields map[string]any) {
			fields["type"] = kind
			data, _ := json.Marshal(fields)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, data)
		}
		rid := fmt.Sprintf("resp_%d_%d", turn, requests)
		emit("response.created", map[string]any{"response": map[string]any{"id": rid, "status": "in_progress", "output": []any{}}})
		emit("response.output_item.added", map[string]any{"output_index": 0, "item": item})
		if verified {
			emit("response.output_text.delta", map[string]any{"item_id": "msg", "output_index": 0, "content_index": 0, "delta": marker})
		}
		emit("response.output_item.done", map[string]any{"output_index": 0, "item": item})
		emit("response.completed", map[string]any{"response": map[string]any{"id": rid, "object": "response", "status": "completed", "model": "gateway-test-model", "output": []any{item}, "usage": map[string]int{"input_tokens": 10, "output_tokens": 3, "total_tokens": 13}}})
	}))
	defer server.Close()
	session := ""
	var sessionMu sync.Mutex
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/events") {
			var body struct{ Events []domain.RunnerTaskEvent }
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, entry := range body.Events {
				if entry.Type == "observation" {
					var e domain.TelemetryEvent
					if json.Unmarshal([]byte(entry.Data), &e) == nil && e.Name == "agent.initialized" {
						sessionMu.Lock()
						if session != "" && e.SessionID != session {
							t.Error("Runner resume changed native session")
						}
						session = e.SessionID
						sessionMu.Unlock()
					}
				}
			}
		}
		_, _ = w.Write([]byte("{}"))
	}))
	defer platform.Close()
	d, err := New(Config{ServerURL: platform.URL, BootstrapToken: "test", StatePath: filepath.Join(t.TempDir(), "runner.json"), DefaultWorkspaceRoot: workspace, DisableAutoUpdate: true})
	if err != nil {
		t.Fatal(err)
	}
	d.state.RunnerID = "native-codex-runner"
	inv := &domain.RunnerInvocation{InvocationID: "node", DisableBrowser: true, CredentialSource: domain.RuntimeAuthPersonal, CodexAPIKey: "fake-model-key", CodexBaseURL: server.URL + "/v1", CodexContextWindow: 100000, Executor: domain.ExecutorDefinition{Kind: "codex", Binary: binary, Protocol: "jsonl", Model: "gateway-test-model", Args: []string{"exec", "--json", "--skip-git-repo-check", "--sandbox", "danger-full-access", "-c", "features.plugins=false", "-c", `web_search="disabled"`}}, Agent: domain.AgentDefinition{ID: "native-runner"}}
	task := domain.RunnerTask{ID: "native-codex", Provider: "codex", Workspace: workspace, Prompt: "Execute the requested tool and finish.", Invocation: inv}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	for phase := 1; phase <= 2; phase++ {
		mu.Lock()
		turn = phase
		mu.Unlock()
		result, _ := d.executeInvocation(ctx, task)
		sessionMu.Lock()
		id := session
		sessionMu.Unlock()
		want := fmt.Sprintf("TOOL_OK_%d", phase)
		if result.status != domain.RunnerTaskSuccess || result.result != want || id == "" {
			t.Fatalf("phase %d: status=%s result=%q error=%s session=%q", phase, result.status, result.result, result.errMsg, id)
		}
		if data, err := os.ReadFile(filepath.Join(workspace, "native-artifact.txt")); err != nil || string(data) != want {
			t.Fatalf("Runner artifact=%q error=%v", data, err)
		}
		inv.ResumeSessionID = id
	}
	t.Logf("Runner native CLI: %d HTTP requests, native shell and same-session resume, origins=%v", requests, originators)
}

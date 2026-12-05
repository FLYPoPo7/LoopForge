package runtime

import (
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

	"agentflow/internal/domain"
)

// This runs the pinned vendor CLI, rather than a JSONL/app-server imitation.
// It needs no account or network beyond the local fake Responses endpoint.
func TestCodexSOPNativeCLIToolAndResume(t *testing.T) {
	if os.Getenv("AGENTFLOW_TEST_NATIVE_PROVIDERS") != "1" {
		t.Skip("set AGENTFLOW_TEST_NATIVE_PROVIDERS=1 for the installed CLI")
	}
	binary, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	version, err := exec.Command(binary, "--version").Output()
	if err != nil || !strings.Contains(string(version), "0.162.1") {
		t.Fatalf("expected pinned CLI 0.162.1: %s %v", version, err)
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
		for _, raw := range sliceValue(body["input"]) {
			item, _ := raw.(map[string]any)
			if stringValue(item["type"]) == "function_call_output" {
				v, _ := json.Marshal(item["output"])
				if strings.Contains(string(v), marker) {
					verified = true
				}
			}
		}
		var item map[string]any
		if !verified {
			tool := ""
			for _, raw := range sliceValue(body["tools"]) {
				candidate, _ := raw.(map[string]any)
				name := stringValue(candidate["name"])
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
			cmd := "python3 -c " + shellSingleQuote(script)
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
	sandbox := WithSandboxCredentials(&localSandbox{workspace: workspace}, RunCredentials{Codex: ProviderCredential{APIKey: "fake-model-key", BaseURL: server.URL + "/v1"}})
	ex := domain.ExecutorDefinition{Kind: "codex", Binary: binary, Protocol: "jsonl", Model: "gateway-test-model", Args: []string{"exec", "--json", "--skip-git-repo-check", "--sandbox", "danger-full-access", "-c", "features.plugins=false", "-c", `web_search="disabled"`}}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	session := ""
	for phase := 1; phase <= 2; phase++ {
		mu.Lock()
		turn = phase
		mu.Unlock()
		initialized, completed, tools := 0, 0, 0
		output, err := NewExecutorRunner().Run(ctx, sandbox, "native-tool", ex, domain.AgentDefinition{ID: "native-tool"}, domain.AgentAssetBundle{}, "Execute the requested tool and finish.", InvocationOptions{DisableBrowser: true, ResumeSessionID: session, CodexContextWindow: 100000}, func(e domain.TelemetryEvent) {
			if e.Name == "agent.initialized" {
				initialized++
				if session != "" && session != e.SessionID {
					t.Error("resume changed native session")
				}
				session = e.SessionID
			}
			if e.Name == "agent.completed" {
				completed++
			}
			if e.Name == "tool.call" && e.Phase == "finish" && e.Tool != nil && e.Tool.Success != nil && *e.Tool.Success {
				tools++
			}
		})
		want := fmt.Sprintf("TOOL_OK_%d", phase)
		if err != nil || output != want || session == "" || initialized != 1 || completed != 1 || tools == 0 {
			t.Fatalf("phase %d output=%q err=%v initialized=%d completed=%d tools=%d", phase, output, err, initialized, completed, tools)
		}
		if data, err := os.ReadFile(filepath.Join(workspace, "native-artifact.txt")); err != nil || string(data) != want {
			t.Fatalf("artifact=%q err=%v", data, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	t.Logf("pinned CLI: %d real HTTP requests, native tool and same-session resume, origins=%v", requests, originators)
}

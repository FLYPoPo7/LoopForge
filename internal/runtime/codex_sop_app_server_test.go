package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func codexSOPTestCommand(t *testing.T, resume string) (domain.ExecutorDefinition, CommandSpec) {
	t.Helper()
	ex := domain.ExecutorDefinition{Kind: "codex", Binary: "codex", Protocol: "jsonl", Model: "gpt-6.1-sol", Effort: "xhigh", Args: []string{"exec", "--json", "--sandbox", "workspace-write", "--skip-git-repo-check"}}
	prepared, err := NewExecutorRunner().PrepareRemote(t.TempDir(), RemoteInvocation{InvocationID: "node", Executor: ex, Agent: domain.AgentDefinition{ID: "test", Prompt: "role instructions"}, Prompt: "node task\nsecond line", Options: InvocationOptions{ResumeSessionID: resume}, Driver: "docker"})
	if err != nil {
		t.Fatal(err)
	}
	return ex, prepared.Command
}

func TestCodexSOPCommandUsesAppServerAndExistingCredentials(t *testing.T) {
	_, command := codexSOPTestCommand(t, "native-thread")
	joined := strings.Join(command.Argv, " ")
	for _, wrong := range []string{"exec", "--json", "--sandbox", "--skip-git-repo-check", "resume", "native-thread", "node task"} {
		if slices.Contains(command.Argv, wrong) {
			t.Fatalf("exec-only argument leaked to app-server: %v", command.Argv)
		}
	}
	if command.Argv[1] != "app-server" || command.codexSOP.resume != "native-thread" || command.codexSOP.model != "gpt-6.1-sol" || command.codexSOP.sandbox != "danger-full-access" || !strings.Contains(joined, `model_reasoning_effort="xhigh"`) || !strings.Contains(joined, "developer_instructions=") {
		t.Fatalf("incomplete app-server command: %+v", command)
	}
	workspace := t.TempDir()
	bound, err := bindCommand(t.Context(), &localSandbox{workspace: workspace}, workspace, command, RunCredentials{Codex: ProviderCredential{APIKey: "node-user-secret", BaseURL: "https://api.example/v1"}})
	if err != nil {
		t.Fatal(err)
	}
	if bound.environment["CODEX_API_KEY"] != "node-user-secret" || !strings.HasPrefix(bound.environment["CODEX_HOME"], workspace) || !strings.Contains(strings.Join(bound.Argv, " "), "https://api.example/v1") || strings.Contains(strings.Join(bound.Argv, " "), "node-user-secret") {
		t.Fatal("existing credential binding or private HOME changed")
	}
}

type codexSOPHarness struct {
	observer *ProtocolObserver
	reader   *bufio.Reader
	events   *[]domain.TelemetryEvent
}

func newCodexSOPHarness(t *testing.T, resume string) *codexSOPHarness {
	t.Helper()
	ex, command := codexSOPTestCommand(t, resume)
	events := []domain.TelemetryEvent{}
	o := NewProtocolObserver(ex, func(e domain.TelemetryEvent) { events = append(events, e) })
	command, closeInput, err := o.OpenSOPInput(command)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeInput)
	stdin := command.Stdin.(*os.File)
	_ = stdin.SetReadDeadline(time.Now().Add(3 * time.Second))
	h := &codexSOPHarness{o, bufio.NewReader(stdin), &events}
	init := h.read(t, "initialize")
	p := init["params"].(map[string]any)
	info := p["clientInfo"].(map[string]any)
	if info["name"] != CodexApplicationClientInfo()["name"] {
		t.Fatal("LOOP and Main Bot identity differ")
	}
	return h
}
func (h *codexSOPHarness) read(t *testing.T, method string) map[string]any {
	t.Helper()
	line, err := h.reader.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var msg map[string]any
	if json.Unmarshal(line, &msg) != nil || msg["method"] != method {
		t.Fatalf("expected %s, got %s", method, line)
	}
	return msg
}
func (h *codexSOPHarness) send(line string) {
	h.observer.Handle(domain.TelemetryEvent{Name: "process.stdout", Message: line})
}
func (h *codexSOPHarness) start(t *testing.T, resume bool) {
	h.send(`{"id":1,"result":{"userAgent":"agentflow"}}`)
	h.read(t, "initialized")
	method := "thread/start"
	if resume {
		method = "thread/resume"
	}
	req := h.read(t, method)
	params := req["params"].(map[string]any)
	if params["model"] != "gpt-6.1-sol" || params["sandbox"] != "danger-full-access" || params["approvalPolicy"] != "never" {
		t.Fatalf("incorrect thread settings: %v", params)
	}
	if resume && params["threadId"] != "native-thread" {
		t.Fatal("resume thread lost")
	}
	h.send(`{"id":2,"result":{"thread":{"id":"thread-1"}}}`)
	req = h.read(t, "turn/start")
	params = req["params"].(map[string]any)
	if params["input"].([]any)[0].(map[string]any)["text"] != "node task\nsecond line" {
		t.Fatal("task input changed")
	}
	h.send(`{"method":"turn/started","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"inProgress"}}}`)
	h.send(`{"id":3,"result":{"turn":{"id":"turn-1"}}}`)
}
func TestCodexSOPResumeToolsUsageAndCompletion(t *testing.T) {
	h := newCodexSOPHarness(t, "native-thread")
	h.start(t, true)
	h.send(`{"method":"item/started","params":{"threadId":"thread-1","turnId":"turn-1","item":{"id":"tool-1","type":"mcpToolCall","server":"gate","tool":"submit_gate_result","arguments":{"decision":"pass"}}}}`)
	h.send(`{"method":"item/completed","params":{"threadId":"thread-1","turnId":"turn-1","item":{"id":"tool-1","type":"mcpToolCall","server":"gate","tool":"submit_gate_result","status":"completed","error":null}}}`)
	usage := `{"method":"thread/tokenUsage/updated","params":{"threadId":"thread-1","turnId":"turn-1","tokenUsage":{"last":{"inputTokens":10,"outputTokens":3,"cachedInputTokens":2,"totalTokens":13},"total":{"inputTokens":110,"outputTokens":33,"cachedInputTokens":22,"totalTokens":143}}}}`
	h.send(usage)
	h.send(usage)
	h.send(`{"method":"turn/completed","params":{"threadId":"other-thread","turn":{"id":"turn-1","status":"completed"}}}`)
	h.send(`{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"other-turn","status":"completed"}}}`)
	if h.observer.adapter.Finished() {
		t.Fatal("foreign turn finished node")
	}
	h.send(`{"method":"item/completed","params":{"threadId":"thread-1","turnId":"turn-1","item":{"type":"agentMessage","text":"node complete"}}}`)
	done := `{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"completed"}}}`
	h.send(done)
	h.send(done)
	h.observer.Finalize(true)
	if err := h.observer.SOPResultError(); err != nil || h.observer.VisibleOutput() != "node complete" {
		t.Fatalf("output=%q err=%v", h.observer.VisibleOutput(), err)
	}
	completions, tools, usages := 0, 0, 0
	for _, e := range *h.events {
		if e.Source.Adapter != "codex-app-server-v1" {
			t.Fatalf("wrong adapter: %s", e.Source.Adapter)
		}
		if e.Name == "agent.completed" {
			completions++
		}
		if e.Name == "tool.call" && e.Phase == "finish" && e.Tool != nil && e.Tool.Success != nil && *e.Tool.Success {
			tools++
		}
		if e.Name == "usage.final" {
			usages++
			if e.Usage.InputTokens != 10 || e.Usage.OutputTokens != 3 || e.Usage.CacheReadTokens != 2 {
				t.Fatalf("resumed/duplicate usage overcharged: %+v", e.Usage)
			}
		}
	}
	if completions != 1 || tools != 1 || usages != 1 {
		t.Fatalf("completion=%d tools=%d usage=%d", completions, tools, usages)
	}
}
func TestCodexSOPFailuresCannotBecomeSuccess(t *testing.T) {
	for _, tc := range []struct {
		name, frame, want string
		started           bool
	}{
		{"initialize denied", `{"id":1,"error":{"message":"permission denied"}}`, "permission denied", false},
		{"invalid initialize", `{"id":1}`, "no result", false},
		{"failed turn", `{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"failed","error":{"message":"codex_byok_restricted_by_api_credit_promo"}}}}`, "codex_byok_restricted_by_api_credit_promo", true},
		{"unsupported approval", `{"id":"approve-1","method":"item/commandExecution/requestApproval","params":{}}`, "unsupported interaction", true},
		{"premature EOF", "", "before turn/completed", true},
		{"malformed completion", `{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"status":"completed"}}}`, "no turn ID", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCodexSOPHarness(t, "")
			if tc.started {
				h.start(t, false)
				h.send(`{"method":"item/completed","params":{"threadId":"thread-1","turnId":"turn-1","item":{"type":"agentMessage","text":"partial output"}}}`)
			}
			if tc.frame != "" {
				h.send(tc.frame)
			}
			err := h.observer.SOPResultError()
			h.observer.Finalize(true)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !h.observer.adapter.Failed() {
				t.Fatalf("failure lost: %v", err)
			}
		})
	}
}

func TestCodexSOPLocalExecutionRequiresTerminalTurn(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 required")
	}
	t.Setenv("AGENTFLOW_BROWSER", "off")
	for _, mode := range []string{"success", "failed", "eof", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			cli := filepath.Join(t.TempDir(), "codex")
			script := `#!` + python + `
import json,sys,time,pathlib
mode="` + mode + `"
def emit(v): print(json.dumps(v),flush=True)
assert sys.argv[1]=="app-server"
for line in sys.stdin:
 r=json.loads(line); m=r.get("method")
 if m=="initialize":
  assert r["params"]["clientInfo"]["name"]=="agentflow"
  emit({"id":r["id"],"result":{"userAgent":"test"}})
 elif m in ("thread/start","thread/resume"): emit({"id":r["id"],"result":{"thread":{"id":"thread-1"}}})
 elif m=="turn/start":
  emit({"id":r["id"],"result":{"turn":{"id":"turn-1"}}})
  emit({"method":"item/completed","params":{"threadId":"thread-1","turnId":"turn-1","item":{"type":"agentMessage","text":"partial"}}})
  if mode=="eof": sys.exit(0)
  if mode=="cancel": time.sleep(60)
  pathlib.Path("artifact.txt").write_text("delivered")
  emit({"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"completed" if mode=="success" else "failed","error":{"message":"API denied"}}}})
`
			if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AGENTFLOW_CODEX_BIN", cli)
			workspace := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if mode == "cancel" {
				ctx, cancel = context.WithTimeout(t.Context(), 250*time.Millisecond)
				defer cancel()
			}
			output, err := NewExecutorRunner().Run(ctx, &localSandbox{workspace: workspace}, "node", domain.ExecutorDefinition{Kind: "codex", Binary: cli, Protocol: "jsonl"}, domain.AgentDefinition{ID: "test"}, domain.AgentAssetBundle{}, "task", InvocationOptions{DisableBrowser: true}, nil)
			if mode == "success" {
				if err != nil || output != "partial" {
					t.Fatalf("output=%q err=%v", output, err)
				}
				if _, err := os.Stat(filepath.Join(workspace, "artifact.txt")); err != nil {
					t.Fatal(err)
				}
			} else if err == nil {
				t.Fatalf("%s accepted partial output as success: %q", mode, output)
			}
		})
	}
}

// Configuration-capturing sandboxes still complete the native handshake, so
// config tests cannot pass by silently accepting an incomplete app-server turn.
func completeCapturedCodexSOP(command CommandSpec, sink EventSink) (string, error) {
	scanner := bufio.NewScanner(command.Stdin)
	emit := func(value any) {
		data, _ := json.Marshal(value)
		sink(domain.TelemetryEvent{Name: "process.stdout", Message: string(data)})
	}
	for scanner.Scan() {
		var r struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
			return "", err
		}
		switch r.Method {
		case "initialize":
			emit(map[string]any{"id": r.ID, "result": map[string]any{"userAgent": "capture"}})
		case "thread/start", "thread/resume":
			emit(map[string]any{"id": r.ID, "result": map[string]any{"thread": map[string]any{"id": "captured-thread"}}})
		case "turn/start":
			emit(map[string]any{"id": r.ID, "result": map[string]any{"turn": map[string]any{"id": "captured-turn"}}})
			emit(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": "captured-thread", "turn": map[string]any{"id": "captured-turn", "status": "completed"}}})
			return "", nil
		}
	}
	return "", scanner.Err()
}

func TestCodexSOPExecutorConfigMapping(t *testing.T) {
	in := providerInvocation{SOP: true, Executor: domain.ExecutorDefinition{Kind: "codex", Binary: "codex", Args: []string{"exec", "--json", "-c", `web_search="disabled"`, "--model=custom-model", "--sandbox=read-only"}}}
	command, err := providerForKind("codex").Prepare(in)
	if err != nil || command.codexSOP.model != "custom-model" || command.codexSOP.sandbox != "read-only" || !containsArgPair(command.Argv, "-c", `web_search="disabled"`) {
		t.Fatalf("config lost: %+v %v", command, err)
	}
	in.Executor.Args = append(in.Executor.Args, "--output-last-message", "out.txt")
	if _, err := providerForKind("codex").Prepare(in); err == nil || !strings.Contains(err.Error(), "--output-last-message") {
		t.Fatalf("unsupported exec option silently dropped: %v", err)
	}
}

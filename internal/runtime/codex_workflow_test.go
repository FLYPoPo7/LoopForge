package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func codexSOPTestCommand(t *testing.T, resume string) (domain.ExecutorDefinition, CommandSpec) {
	t.Helper()
	ex := domain.ExecutorDefinition{Kind: "codex", Binary: "codex", Protocol: "jsonl", Model: "gpt-6.1-sol", Effort: "xhigh", Args: []string{"exec", "--json", "--sandbox", "workspace-write", "--skip-git-repo-check"}}
	prepared, err := NewExecutorRunner().PrepareRemote(t.TempDir(), RemoteInvocation{InvocationID: "node", Executor: ex, Agent: domain.AgentDefinition{ID: "test", Prompt: "role instructions"}, Prompt: "node task\nsecond line", Options: InvocationOptions{ResumeSessionID: resume, CodexContextWindow: 123456}, Driver: "docker"})
	if err != nil {
		t.Fatal(err)
	}
	return ex, prepared.Command
}

func TestCodexSOPCommandUsesOfficialAppServerAndExistingCredentials(t *testing.T) {
	_, command := codexSOPTestCommand(t, "native-thread")
	joined := strings.Join(command.Argv, " ")
	if command.Argv[1] != "app-server" || command.codexSOP == nil || !command.codexWorkflow || command.codexSOP.resume != "native-thread" || command.codexSOP.sandbox != "danger-full-access" || command.codexSOP.thread["model"] != "gpt-6.1-sol" || !strings.Contains(joined, `model_reasoning_effort="xhigh"`) || !strings.Contains(joined, "developer_instructions=") || !strings.Contains(joined, "model_context_window=123456") {
		t.Fatalf("incomplete official app-server invocation: %+v", command)
	}
	workspace := t.TempDir()
	bound, err := bindCommand(t.Context(), &localSandbox{workspace: workspace}, workspace, command, RunCredentials{Codex: ProviderCredential{APIKey: "node-user-secret", BaseURL: "https://api.example/v1"}})
	if err != nil {
		t.Fatal(err)
	}
	if bound.environment["CODEX_API_KEY"] != "node-user-secret" || !strings.HasPrefix(bound.environment["CODEX_HOME"], workspace) || !strings.Contains(strings.Join(bound.Argv, " "), "https://api.example/v1") || strings.Contains(strings.Join(bound.Argv, " "), "node-user-secret") {
		t.Fatal("credential binding/private HOME lost")
	}
}

func TestCodexSOPFailuresCannotBecomeSuccess(t *testing.T) {
	for _, tc := range []struct{ name, frame, want string }{
		{"failed turn", `{"type":"turn.failed","error":{"message":"API denied"}}`, "API denied"},
		{"premature EOF", "", "before turn.completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex, c := codexSOPTestCommand(t, "")
			o := NewProtocolObserver(ex, nil)
			_, closeInput, err := o.OpenSOPInput(c)
			if err != nil {
				t.Fatal(err)
			}
			defer closeInput()
			o.Handle(domain.TelemetryEvent{Name: "process.stdout", Message: `{"type":"item.completed","item":{"type":"agent_message","text":"partial output"}}`})
			if tc.frame != "" {
				o.Handle(domain.TelemetryEvent{Name: "process.stdout", Message: tc.frame})
			}
			o.Finalize(true)
			if err := o.SOPResultError(); err == nil || !strings.Contains(err.Error(), tc.want) {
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
	for _, mode := range []string{"success", "failed", "eof", "cancel", "exit", "interrupted"} {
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
 elif m in ("thread/start","thread/resume"): emit({"id":r["id"],"result":{"thread":{"id":"thread-1"},"approvalsReviewer":"user","approvalPolicy":{"granular":{}}}})
 elif m=="turn/start":
  emit({"id":r["id"],"result":{"turn":{"id":"turn-1"}}})
  emit({"method":"item/completed","params":{"threadId":"thread-1","turnId":"turn-1","item":{"type":"agentMessage","text":"partial"}}})
  if mode=="eof": sys.exit(0)
  if mode=="exit": sys.exit(7)
  if mode=="cancel": time.sleep(60)
  pathlib.Path("artifact.txt").write_text("delivered")
  emit({"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"completed" if mode=="success" else ("interrupted" if mode=="interrupted" else "failed"),"error":{"message":"API denied"}}}})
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

func TestCodexSOPDockerRetainsInputBeforeExecWrapper(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 required")
	}
	useFakeCommands(t, map[string]string{"docker": "#!" + python + "\n" + `import json,sys,os
assert sys.argv[1:3]==['exec','-i'],sys.argv
for line in sys.stdin:
 r=json.loads(line);m=r.get('method')
 if m=='initialize':print(json.dumps({'id':1,'result':{}}),flush=True)
 elif m=='thread/start':print(json.dumps({'id':2,'result':{'thread':{'id':'docker-thread'},'approvalsReviewer':'user','approvalPolicy':{'granular':{}}}}),flush=True)
 elif m=='turn/start':
  print(json.dumps({'id':3,'result':{'turn':{'id':'docker-turn'}}}),flush=True)
  print(json.dumps({'method':'item/completed','params':{'threadId':'docker-thread','turnId':'docker-turn','item':{'type':'agentMessage','text':'docker-input-ok'}}}),flush=True)
  print(json.dumps({'method':'turn/completed','params':{'threadId':'docker-thread','turn':{'id':'docker-turn','status':'completed'}}}),flush=True)
`})
	workspace := t.TempDir()
	_, command := codexSOPTestCommand(t, "")
	// An explicit binary bypasses unrelated CLI installer probes in this fixture.
	command.Argv[0] = "/fixture/codex"
	command.environment = map[string]string{"HOME": workspace, "CODEX_HOME": filepath.Join(workspace, ".codex")}
	sb := &dockerSandbox{name: "fixture", workspace: workspace}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ex := domain.ExecutorDefinition{Kind: "codex", Protocol: "jsonl"}
	o := NewProtocolObserver(ex, nil)
	command, closeInput, err := o.OpenSOPInput(command)
	if err != nil {
		t.Fatal(err)
	}
	defer closeInput()
	_, err = sb.execOnce(ctx, command, o.Handle)
	o.Finalize(err == nil)
	if err != nil || o.SOPResultError() != nil || o.VisibleOutput() != "docker-input-ok" {
		t.Fatalf("Docker stdin/terminal lost: err=%v protocol=%v output=%q", err, o.SOPResultError(), o.VisibleOutput())
	}
}

func TestCodexSOPResumeToolsUsageAndCompletion(t *testing.T) {
	input := &codexSOPTestInput{}
	c := &codexSOPClient{input: input, threadID: "thread-1", turnID: "turn-1"}
	events := []domain.TelemetryEvent{}
	o := NewProtocolObserver(domain.ExecutorDefinition{Kind: "codex", Protocol: "jsonl"}, func(e domain.TelemetryEvent) { events = append(events, e) })
	o.adapter.codexWorkflow = true
	feed := func(line string) {
		for _, part := range strings.Split(c.translate(line), "\n") {
			if part != "" {
				o.Handle(domain.TelemetryEvent{Name: "process.stdout", Message: part})
			}
		}
	}
	feed(`{"method":"item/started","params":{"threadId":"thread-1","turnId":"turn-1","item":{"id":"gate-1","type":"mcpToolCall","server":"gate","tool":"submit_gate_result","arguments":{"decision":"pass"}}}}`)
	feed(`{"method":"item/completed","params":{"threadId":"thread-1","turnId":"turn-1","item":{"id":"gate-1","type":"mcpToolCall","server":"gate","tool":"submit_gate_result","status":"completed","error":null}}}`)
	usage := `{"method":"thread/tokenUsage/updated","params":{"threadId":"thread-1","tokenUsage":{"last":{"inputTokens":10,"cachedInputTokens":2,"outputTokens":3,"totalTokens":13},"total":{"inputTokens":110,"cachedInputTokens":22,"outputTokens":33,"totalTokens":143}}}}`
	feed(usage)
	feed(usage)
	feed(`{"method":"turn/completed","params":{"threadId":"other-thread","turn":{"id":"turn-1","status":"completed"}}}`)
	feed(`{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"other-turn","status":"completed"}}}`)
	if c.done || o.adapter.Finished() {
		t.Fatal("foreign turn completed node")
	}
	feed(`{"method":"item/completed","params":{"threadId":"thread-1","turnId":"turn-1","item":{"type":"agentMessage","text":"node complete"}}}`)
	done := `{"method":"turn/completed","params":{"threadId":"thread-1","turn":{"id":"turn-1","status":"completed"}}}`
	feed(done)
	feed(done)
	o.Finalize(true)
	completions, tools, usages := 0, 0, 0
	for _, e := range events {
		if e.Name == "agent.completed" {
			completions++
		}
		if e.Name == "tool.call" && e.Phase == "finish" {
			tools++
			if e.Tool == nil || e.Tool.Success == nil || !*e.Tool.Success {
				t.Fatal("gate tool result lost")
			}
		}
		if e.Name == "usage.final" {
			usages++
			if e.Usage.InputTokens != 10 || e.Usage.OutputTokens != 3 || e.Usage.CacheReadTokens != 2 || e.Usage.TotalTokens != 13 {
				t.Fatalf("resume usage double-counted: %+v", e.Usage)
			}
		}
	}
	if o.SOPResultError() != nil || o.VisibleOutput() != "node complete" || completions != 1 || tools != 1 || usages != 1 {
		t.Fatalf("terminal contract: completions=%d tools=%d usages=%d", completions, tools, usages)
	}
}

func TestCodexSOPRejectsMalformedRPCAndCompletion(t *testing.T) {
	for _, line := range []string{`{"id":1}`, `{"method":"turn/completed","params":{"threadId":"thread","turn":{"status":"completed"}}}`} {
		c := &codexSOPClient{input: &codexSOPTestInput{}, threadID: "thread", turnID: "turn"}
		c.translate(line)
		if c.err == nil || !c.done {
			t.Fatalf("malformed packet accepted: %s", line)
		}
	}
}

func completeCapturedCodexSOP(command CommandSpec, sink EventSink) (string, error) {
	command, closeInput, err := PrepareCodexSOPCommand(".", command)
	if err != nil {
		return "", err
	}
	defer closeInput()
	scanner := bufio.NewScanner(command.Stdin)
	emit := func(value any) {
		data, _ := json.Marshal(value)
		for _, line := range strings.Split(CodexSOPOutput(command, string(data)), "\n") {
			if line != "" && sink != nil {
				sink(domain.TelemetryEvent{Name: "process.stdout", Message: line})
			}
		}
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
			emit(map[string]any{"id": r.ID, "result": map[string]any{"thread": map[string]any{"id": "captured-thread"}, "approvalsReviewer": "user", "approvalPolicy": map[string]any{"granular": map[string]bool{}}}})
		case "turn/start":
			emit(map[string]any{"id": r.ID, "result": map[string]any{"turn": map[string]any{"id": "captured-turn"}}})
			emit(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": "captured-thread", "turn": map[string]any{"id": "captured-turn", "status": "completed"}}})
			return "", nil
		}
	}
	return "", scanner.Err()
}

func TestCodexSOPDockerResumeUsesContainerCwdAndPrivateHome(t *testing.T) {
	workspace := t.TempDir()
	_, command := codexSOPTestCommand(t, "same-native-thread")
	command.codexSOP.cwd = "/workspace/source"
	if err := os.MkdirAll(filepath.Join(workspace, "source"), 0700); err != nil {
		t.Fatal(err)
	}
	command.environment = map[string]string{"HOME": "/workspace/.agentflow/private-home/codex", "CODEX_HOME": "/workspace/.agentflow/private-home/codex/.codex"}
	prepared, closeInput, err := PrepareCodexSOPCommand(workspace, command, "docker")
	if err != nil {
		t.Fatal(err)
	}
	defer closeInput()
	reader := bufio.NewReader(prepared.Stdin)
	read := func() map[string]any {
		t.Helper()
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var msg map[string]any
		if json.Unmarshal(line, &msg) != nil {
			t.Fatalf("bad frame: %s", line)
		}
		return msg
	}
	if read()["method"] != "initialize" {
		t.Fatal("missing initialize")
	}
	CodexSOPOutput(prepared, `{"id":1,"result":{}}`)
	read()
	request := read()
	params := request["params"].(map[string]any)
	if request["method"] != "thread/resume" || params["cwd"] != "/workspace/source" || params["threadId"] != "same-native-thread" || prepared.WorkingDir != "/workspace/source" || prepared.environment["CODEX_HOME"] != "/workspace/.agentflow/private-home/codex/.codex" {
		t.Fatalf("Docker paths lost: request=%v workingDir=%s env=%v", request, prepared.WorkingDir, prepared.environment)
	}
}

func TestCodexSOPDockerProfileAndInputFilesStayInWorkspace(t *testing.T) {
	workspace := t.TempDir()
	home := filepath.Join(workspace, ".agentflow", "private-home", "codex", ".codex")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"config.toml": "model='base'\n", "work.config.toml": "model='review'\n"} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(workspace, "schema.json"), []byte(`{"type":"object"}`), 0600); err != nil {
		t.Fatal(err)
	}
	_, command := codexSOPTestCommand(t, "")
	command.codexSOP.profile = "work"
	command.codexSOP.images = []string{"/workspace/image.png"}
	command.codexSOP.outputSchema = "/workspace/schema.json"
	command.environment = map[string]string{"HOME": "/workspace/.agentflow/private-home/codex", "CODEX_HOME": "/workspace/.agentflow/private-home/codex/.codex"}
	prepared, cleanup, err := PrepareCodexSOPCommand(workspace, command, "docker")
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if !strings.HasPrefix(prepared.environment["CODEX_HOME"], "/workspace/") || strings.Contains(prepared.environment["CODEX_HOME"], workspace) || prepared.environment["CODEX_SQLITE_HOME"] != "/workspace/.agentflow/private-home/codex/.codex" {
		t.Fatalf("profile home leaked host paths: %v", prepared.environment)
	}
	reader := bufio.NewReader(prepared.Stdin)
	read := func() map[string]any {
		t.Helper()
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var value map[string]any
		if json.Unmarshal(line, &value) != nil {
			t.Fatal("bad RPC")
		}
		return value
	}
	read()
	CodexSOPOutput(prepared, `{"id":1,"result":{}}`)
	read()
	read()
	CodexSOPOutput(prepared, `{"id":2,"result":{"thread":{"id":"thread"},"approvalsReviewer":"user","approvalPolicy":{"granular":{}}}}`)
	request := read()
	params := request["params"].(map[string]any)
	inputs := params["input"].([]any)
	if request["method"] != "turn/start" || inputs[1].(map[string]any)["path"] != "/workspace/image.png" || params["outputSchema"].(map[string]any)["type"] != "object" {
		t.Fatalf("container file inputs lost: %v", request)
	}
	if data, err := os.ReadFile(filepath.Join(home, "config.toml")); err != nil || string(data) != "model='base'\n" {
		t.Fatalf("base config changed: %s %v", data, err)
	}
}

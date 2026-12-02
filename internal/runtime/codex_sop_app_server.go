package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"

	"agentflow/internal/domain"
)

// CodexApplicationClientInfo is shared by chat and LOOP: both are clients of
// the real app-server protocol, with credentials bound by BindCodex.
func CodexApplicationClientInfo() map[string]string {
	return map[string]string{"name": "agentflow", "title": "AgentFlow", "version": "1"}
}

type codexSOPInvocation struct{ prompt, resume, model, sandbox string }

func prepareCodexSOP(in providerInvocation) (CommandSpec, error) {
	// Executor defaults describe exec. Only global config overrides also belong
	// to app-server; model, sandbox and resume are native RPC parameters below.
	argv := []string{in.Executor.Binary, "app-server"}
	model, sandbox := in.Executor.Model, "workspace-write"
	for i := 0; i < len(in.Executor.Args); i++ {
		arg := in.Executor.Args[i]
		switch {
		case arg == "exec" || arg == "--json" || arg == "--skip-git-repo-check":
		case arg == "resume":
			if i+1 < len(in.Executor.Args) {
				i++
			}
		case arg == "-c" || arg == "--config" || arg == "-p" || arg == "--profile" || arg == "--enable" || arg == "--disable":
			if i+1 >= len(in.Executor.Args) {
				return CommandSpec{}, fmt.Errorf("Codex %s missing value", arg)
			}
			i++
			argv = append(argv, arg, in.Executor.Args[i])
		case strings.HasPrefix(arg, "--config=") || strings.HasPrefix(arg, "--profile=") || strings.HasPrefix(arg, "--enable=") || strings.HasPrefix(arg, "--disable="):
			argv = append(argv, arg)
		case arg == "--model" || arg == "-m" || arg == "--sandbox" || arg == "-s":
			if i+1 >= len(in.Executor.Args) {
				return CommandSpec{}, fmt.Errorf("Codex %s missing value", arg)
			}
			i++
			if arg == "--model" || arg == "-m" {
				model = in.Executor.Args[i]
			} else {
				sandbox = in.Executor.Args[i]
			}
		case strings.HasPrefix(arg, "--model="):
			model = strings.TrimPrefix(arg, "--model=")
		case strings.HasPrefix(arg, "--sandbox="):
			sandbox = strings.TrimPrefix(arg, "--sandbox=")
		default:
			return CommandSpec{}, fmt.Errorf("Codex LOOP app-server does not support executor argument %q", arg)
		}
	}
	argv = append(argv, in.Compiled.Args...)
	if effort := strings.TrimSpace(in.Executor.Effort); effort != "" && !codexHasReasoningEffort(argv) {
		argv = append(argv, "-c", "model_reasoning_effort="+strconv.Quote(effort))
	}
	if in.Driver == "docker" || in.Driver == "bwrap" {
		sandbox = "danger-full-access"
	}
	// A trailing flag leaves the existing credential/isolation config insertion
	// point valid without putting the task (possibly very large) on argv.
	argv = append(argv, "--stdio")
	return CommandSpec{Argv: argv, Provider: "codex", CredentialBindings: []CredentialBinding{BindCodex, BindGit, BindMCP}, PrivateHome: true,
		codexSOP: &codexSOPInvocation{prompt: in.Prompt, resume: strings.TrimSpace(in.Options.ResumeSessionID), model: model, sandbox: sandbox}}, nil
}

// One process serves one node turn. Only the stdout consumer mutates protocol
// state. A separate writer avoids blocking that consumer on a server request.
type codexSOPStream struct {
	adapter                     *protocolAdapter
	invocation                  codexSOPInvocation
	input                       *os.File
	writes                      chan []byte
	stopped                     chan struct{}
	once                        sync.Once
	nextID                      int
	pending                     map[string]string
	threadID, turnID, turnError string
	turnPending, turnAccepted   bool
	usage                       domain.TokenUsage
	usageTotal                  map[string]any
}

func (a *protocolAdapter) openCodexSOPInput(command CommandSpec) (CommandSpec, func(), error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return command, nil, fmt.Errorf("open Codex app-server stdin: %w", err)
	}
	s := &codexSOPStream{adapter: a, invocation: *command.codexSOP, input: writer, writes: make(chan []byte, 16), stopped: make(chan struct{}), pending: map[string]string{}}
	a.codexStream = s
	a.adapterID = "codex-app-server-v1"
	command.Stdin = reader
	go func() {
		for {
			select {
			case <-s.stopped:
				return
			case data := <-s.writes:
				if _, err := writer.Write(data); err != nil {
					return
				}
			}
		}
	}()
	s.request("initialize", map[string]any{"clientInfo": CodexApplicationClientInfo()})
	return command, func() { s.stop(); _ = reader.Close() }, nil
}

func (s *codexSOPStream) stop() { s.once.Do(func() { close(s.stopped); _ = s.input.Close() }) }
func (s *codexSOPStream) write(value any) {
	data, _ := json.Marshal(value)
	select {
	case <-s.stopped:
	case s.writes <- append(data, '\n'):
	}
}
func (s *codexSOPStream) request(method string, params any) {
	s.nextID++
	s.pending[strconv.Itoa(s.nextID)] = method
	s.write(map[string]any{"id": s.nextID, "method": method, "params": params})
}
func (s *codexSOPStream) finish(message string, failed bool) {
	if s.adapter.Finished() {
		return
	}
	if failed {
		s.adapter.emit(domain.TelemetryEvent{Category: "error", Name: "model.error", Phase: "finish", Level: "error", Message: message, SessionID: s.threadID, Error: &domain.ErrorObservation{Type: "provider", Message: message}})
	} else {
		s.adapter.emit(domain.TelemetryEvent{Category: "usage", Name: "usage.final", Phase: "finish", SessionID: s.threadID, Usage: &s.usage})
	}
	s.adapter.recordResult(message, failed)
	level := "info"
	if failed {
		level = "error"
	}
	s.adapter.emit(domain.TelemetryEvent{Category: "lifecycle", Name: "agent.completed", Phase: "finish", Level: level, Message: message, SessionID: s.threadID})
	s.stop()
}
func (a *protocolAdapter) finishCodexStream() {
	if s := a.codexStream; s != nil && !a.Finished() {
		s.finish(firstNonEmpty(s.turnError, "Codex app-server exited before turn/completed"), true)
	}
}

func (s *codexSOPStream) handle(line string) {
	if s.adapter.Finished() {
		return
	}
	var msg struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params map[string]any  `json:"params"`
		Result map[string]any  `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(line), &msg) != nil {
		// Keep plain diagnostics visible; they never count as a completed turn.
		s.adapter.emit(domain.TelemetryEvent{Category: "process", Name: "process.stdout", Message: line})
		return
	}
	if msg.Method != "" {
		if len(msg.ID) > 0 {
			s.write(map[string]any{"id": msg.ID, "error": map[string]any{"code": -32601, "message": "LOOP does not support interactive app-server requests"}})
			s.finish("Codex app-server requested unsupported interaction: "+msg.Method, true)
			return
		}
		s.notification(msg.Method, msg.Params)
		return
	}
	method, ok := s.pending[string(msg.ID)]
	if !ok {
		return
	}
	delete(s.pending, string(msg.ID))
	if msg.Error != nil {
		message := firstNonEmpty(msg.Error.Message, "unknown RPC error")
		s.finish("Codex app-server "+method+": "+message, true)
		return
	}
	if msg.Result == nil {
		s.finish("Codex app-server "+method+" returned no result", true)
		return
	}
	switch method {
	case "initialize":
		s.write(map[string]any{"method": "initialized", "params": map[string]any{}})
		params := map[string]any{"sandbox": s.invocation.sandbox, "approvalPolicy": "never", "config": map[string]any{"bypass_hook_trust": true}}
		if s.invocation.model != "" {
			params["model"] = s.invocation.model
		}
		if s.invocation.resume != "" {
			params["threadId"] = s.invocation.resume
			s.request("thread/resume", params)
		} else {
			s.request("thread/start", params)
		}
	case "thread/start", "thread/resume":
		thread, _ := msg.Result["thread"].(map[string]any)
		s.threadID = strings.TrimSpace(stringValue(thread["id"]))
		if s.threadID == "" {
			s.finish("Codex app-server "+method+" returned no thread ID", true)
			return
		}
		s.adapter.emit(domain.TelemetryEvent{Category: "lifecycle", Name: "agent.initialized", Phase: "start", SessionID: s.threadID, Message: "codex thread initialized"})
		s.turnPending = true
		s.request("turn/start", map[string]any{"threadId": s.threadID, "input": []map[string]any{{"type": "text", "text": s.invocation.prompt, "text_elements": []any{}}}})
	case "turn/start":
		turn, _ := msg.Result["turn"].(map[string]any)
		id := stringValue(turn["id"])
		if id == "" || (s.turnID != "" && s.turnID != id) {
			s.finish("Codex app-server turn/start returned an invalid turn ID", true)
			return
		}
		s.turnID = id
		s.turnAccepted = true
	}
}

func (s *codexSOPStream) notification(method string, p map[string]any) {
	if !s.turnPending || s.threadID == "" {
		return
	}
	if id := stringValue(p["threadId"]); id != "" && id != s.threadID {
		return
	}
	turn, _ := p["turn"].(map[string]any)
	id := firstNonEmpty(stringValue(p["turnId"]), stringValue(turn["id"]))
	if method == "turn/started" && s.turnID == "" {
		s.turnID = id
	}
	if method == "turn/completed" && s.turnAccepted && s.turnID == "" {
		s.turnID = id
	}
	if id != "" && id != s.turnID {
		return
	}
	switch method {
	case "turn/started":
		s.adapter.emit(domain.TelemetryEvent{Category: "model", Name: "model.request", Phase: "start", SessionID: s.threadID, Message: "model generation started"})
	case "item/started", "item/completed":
		item, _ := p["item"].(map[string]any)
		s.item(item, method == "item/completed")
	case "thread/tokenUsage/updated":
		s.collectUsage(p)
	case "error":
		retry, _ := p["willRetry"].(bool)
		if !retry {
			e, _ := p["error"].(map[string]any)
			s.turnError = stringValue(e["message"])
		}
	case "turn/completed":
		if id == "" {
			s.finish("Codex app-server turn/completed returned no turn ID", true)
			return
		}
		status := stringValue(turn["status"])
		if status == "completed" {
			s.finish(s.adapter.VisibleOutput(), false)
		} else {
			e, _ := turn["error"].(map[string]any)
			s.finish(firstNonEmpty(stringValue(e["message"]), s.turnError, "Codex turn "+status), true)
		}
	}
}

func (s *codexSOPStream) item(item map[string]any, completed bool) {
	phase := "start"
	if completed {
		phase = "finish"
	}
	text, kind := stringValue(item["text"]), stringValue(item["type"])
	switch kind {
	case "agentMessage":
		if completed && text != "" {
			s.adapter.noteOutput(text)
			s.adapter.emit(domain.TelemetryEvent{Category: "output", Name: "agent.output", Phase: phase, Message: text, SessionID: s.threadID})
		}
		return
	case "reasoning":
		if completed {
			parts := sliceValue(item["summary"])
			if len(parts) == 0 {
				parts = sliceValue(item["content"])
			}
			var texts []string
			for _, part := range parts {
				texts = append(texts, stringValue(part))
			}
			s.adapter.emit(domain.TelemetryEvent{Category: "reasoning", Name: "agent.reasoning", Phase: phase, Message: strings.Join(texts, "\n\n"), SessionID: s.threadID})
		}
		return
	}
	var name string
	var input any
	switch kind {
	case "mcpToolCall":
		name = "mcp__" + stringValue(item["server"]) + "__" + stringValue(item["tool"])
		input = item["arguments"]
	case "commandExecution":
		name = "Bash"
		input = map[string]any{"command": item["command"]}
	case "fileChange":
		name = "apply_patch"
		input = map[string]any{"changes": item["changes"]}
	case "webSearch":
		name = "WebSearch"
		input = map[string]any{"query": item["query"]}
	default:
		return
	}
	id := stringValue(item["id"])
	if id == "" {
		return
	}
	if !completed {
		if isSubmitGateToolName(name) {
			s.adapter.snapshotPreGateCitedOutput()
		}
		s.adapter.emitToolStart(id, name, s.threadID, "", input)
	} else {
		status := stringValue(item["status"])
		success := status != "failed" && status != "declined" && item["error"] == nil && int64Value(item["exitCode"]) == 0
		output := firstNonEmpty(stringValue(item["aggregatedOutput"]), stringValue(item["output"]))
		s.adapter.emit(domain.TelemetryEvent{Category: "tool", Name: "tool.call", Phase: "finish", Message: summarizeToolResult(name, !success, output), SessionID: s.threadID, ToolCallID: id, Tool: &domain.ToolObservation{Name: name, Operation: kind, CallID: id, Success: &success}})
	}
}

func (s *codexSOPStream) collectUsage(p map[string]any) {
	token, _ := p["tokenUsage"].(map[string]any)
	last, _ := token["last"].(map[string]any)
	total, _ := token["total"].(map[string]any)
	delta := func(key string) int64 {
		if total != nil && s.usageTotal != nil {
			return max(0, int64Value(total[key])-int64Value(s.usageTotal[key]))
		}
		return int64Value(last[key])
	}
	if total != nil && s.usageTotal != nil {
		for _, key := range []string{"inputTokens", "cachedInputTokens", "cacheWriteInputTokens", "outputTokens", "totalTokens"} {
			if int64Value(total[key]) < int64Value(s.usageTotal[key]) {
				return
			}
		}
	}
	s.usage.InputTokens += delta("inputTokens")
	s.usage.OutputTokens += delta("outputTokens")
	s.usage.CacheReadTokens += delta("cachedInputTokens")
	s.usage.CacheWriteTokens += delta("cacheWriteInputTokens")
	s.usage.ReasoningTokens += delta("reasoningOutputTokens")
	s.usage.TotalTokens += delta("totalTokens")
	if total != nil {
		s.usageTotal = total
	}
}

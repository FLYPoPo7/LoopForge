package runtime

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// PrepareCodexSOPCommand binds the official app-server client before Docker or
// bwrap constructs its process wrapper. In particular Docker must see stdin
// here to retain it with exec -i. The config home and cwd are the inner CLI's.
func PrepareCodexSOPCommand(workspace string, command CommandSpec, drivers ...string) (CommandSpec, func(), error) {
	if command.codexSOP == nil || command.codexClient != nil {
		return command, func() {}, nil
	}
	docker := len(drivers) > 0 && drivers[0] == "docker"
	toHost := func(value string) string { return value }
	toProcess := func(value string) string { return value }
	if docker {
		toHost = func(value string) string {
			if value == "/workspace" {
				return workspace
			}
			if strings.HasPrefix(value, "/workspace/") {
				return filepath.Join(workspace, filepath.FromSlash(strings.TrimPrefix(value, "/workspace/")))
			}
			return value
		}
		toProcess = func(value string) string {
			rel, err := filepath.Rel(workspace, value)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return value
			}
			if rel == "." {
				return "/workspace"
			}
			return "/workspace/" + filepath.ToSlash(rel)
		}
	}
	process := &exec.Cmd{Dir: workspace, Env: appendEnvironment(controlledBaseEnvironment(os.Environ()), command.environment)}
	for _, key := range []string{"CODEX_HOME", "CODEX_SQLITE_HOME"} {
		if value := lookupEnvSlice(process.Env, key); value != "" {
			process.Env = upsertEnv(process.Env, key, toHost(value))
		}
	}
	sop := *command.codexSOP
	sop.cwd = toHost(sop.cwd)
	sop.images = append([]string(nil), sop.images...)
	for i, value := range sop.images {
		sop.images[i] = toHost(value)
	}
	sop.additionalDirs = append([]string(nil), sop.additionalDirs...)
	for i, value := range sop.additionalDirs {
		sop.additionalDirs[i] = toHost(value)
	}
	sop.outputSchema = toHost(sop.outputSchema)
	sop.outputLast = toHost(sop.outputLast)
	client, err := newCodexSOPClient(process, &sop)
	if err != nil {
		return command, nil, err
	}
	client.processPath = toProcess
	if inputs, ok := client.turn["input"].([]map[string]string); ok {
		for _, input := range inputs {
			if input["type"] == "localImage" {
				input["path"] = toProcess(input["path"])
			}
		}
	}
	command.Stdin = process.Stdin
	command.codexClient = client
	// Cwd and a profile's staged home must reach the inner process too.
	command.environment = mergeEnvironmentMaps(command.environment)
	for _, key := range []string{"CODEX_HOME", "CODEX_SQLITE_HOME"} {
		if value := lookupEnvSlice(process.Env, key); value != "" {
			command.environment[key] = toProcess(value)
		}
	}
	if command.codexSOP.cwd != "" {
		command.WorkingDir = toProcess(process.Dir)
	}
	closeInput := func() {
		client.close()
		if input, ok := process.Stdin.(*os.File); ok {
			_ = input.Close()
		}
	}
	return command, closeInput, nil
}

// CodexSOPOutput translates app-server packets into the single JSONL protocol
// already consumed by the runtime and Runner observers.
func CodexSOPOutput(command CommandSpec, line string) string {
	if command.codexClient != nil {
		return command.codexClient.translate(line)
	}
	return line
}

func CodexSOPProcessError(command CommandSpec, err error) error {
	c := command.codexClient
	if c == nil {
		return err
	}
	if c.err != nil {
		return c.err
	}
	if err == nil && !c.done {
		return fmt.Errorf("Codex app-server exited before completing the turn")
	}
	return err
}

// App-server totals include earlier turns when resuming a native session.
// Charge only this invocation, and ignore repeated cumulative notifications.
func (c *codexSOPClient) collectTurnUsage(params map[string]any) {
	token, _ := params["tokenUsage"].(map[string]any)
	last, _ := token["last"].(map[string]any)
	total, _ := token["total"].(map[string]any)
	if total != nil && c.usageTotal != nil {
		for _, key := range []string{"inputTokens", "outputTokens", "totalTokens"} {
			if int64Value(total[key]) < int64Value(c.usageTotal[key]) {
				return
			}
		}
	}
	if c.usage == nil {
		c.usage = map[string]any{}
	}
	for output, input := range map[string]string{"input_tokens": "inputTokens", "cached_input_tokens": "cachedInputTokens", "output_tokens": "outputTokens", "reasoning_tokens": "reasoningOutputTokens", "total_tokens": "totalTokens", "cache_creation_input_tokens": "cacheWriteInputTokens"} {
		delta := int64Value(last[input])
		if total != nil && c.usageTotal != nil {
			delta = max(0, int64Value(total[input])-int64Value(c.usageTotal[input]))
		}
		c.usage[output] = int64Value(c.usage[output]) + delta
	}
	if total != nil {
		c.usageTotal = total
	}
}

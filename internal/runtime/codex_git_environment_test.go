package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
)

func codexGitAllowedNames(t *testing.T, command CommandSpec) []string {
	t.Helper()
	var names []string
	const prefix = "shell_environment_policy.include_only="
	for _, arg := range command.Argv {
		if strings.HasPrefix(arg, prefix) {
			if err := json.Unmarshal([]byte(strings.TrimPrefix(arg, prefix)), &names); err != nil {
				t.Fatal(err)
			}
		}
	}
	return names
}

func TestCodexSOPGitEnvironmentUsesOnlyBoundNames(t *testing.T) {
	_, command := codexSOPTestCommand(t, "")
	command.environment = map[string]string{SessionGatewayEnv: "http://localhost/relay-private-capability", GitHostsEnv: "codeup.aliyun.com=codeup", workspaceGitBinsEnv: "/runtime/git/bin",
		"GIT_CONFIG_COUNT": "2", "GIT_CONFIG_KEY_0": "credential.helper", "GIT_CONFIG_VALUE_0": "", "GIT_CONFIG_KEY_1": "credential.helper", "GIT_CONFIG_VALUE_1": "!/runtime/helper git-credential",
		"CODEX_API_KEY": "model-secret", "UNRELATED_SECRET": "unrelated-secret"}
	command.Argv = withCodexIsolationEnv(command.Argv, map[string]string{"ZDOTDIR": "/isolation/zsh", "PREFIX": "/isolation", "GIT_CEILING_DIRECTORIES": "/runs"})
	result := WithCodexGitEnvironment(command)
	names := codexGitAllowedNames(t, result)
	for _, name := range []string{"HOME", "PATH", "TMPDIR", SessionGatewayEnv, GitHostsEnv, workspaceGitBinsEnv, "GIT_CONFIG_KEY_1", "GIT_CONFIG_VALUE_0", "GIT_EXEC_PATH", "ZDOTDIR", "PREFIX", "GIT_CEILING_DIRECTORIES"} {
		if !slices.Contains(names, name) {
			t.Fatalf("bound Git/isolation name lost: %s %v", name, names)
		}
	}
	for _, name := range []string{"CODEX_API_KEY", "OPENAI_API_KEY", "UNRELATED_SECRET", "GIT_CONFIG_PARAMETERS", "GITHUB_TOKEN", "GITLAB_TOKEN", "AGENTFLOW_GIT_TOKEN"} {
		if slices.Contains(names, name) {
			t.Fatalf("unrelated credential exposed: %s", name)
		}
	}
	argv := strings.Join(result.Argv, " ")
	for _, secret := range []string{"relay-private-capability", "model-secret", "unrelated-secret", "!/runtime/helper"} {
		if strings.Contains(argv, secret) {
			t.Fatal("credential binding value leaked into argv")
		}
	}
	if !slices.Equal(result.Argv, WithCodexGitEnvironment(result).Argv) {
		t.Fatal("repeated application changed command")
	}
}

func TestCodexSOPGitBindingWiresTheShellAfterCredentials(t *testing.T) {
	_, command := codexSOPTestCommand(t, "")
	workspace := t.TempDir()
	sb := &localSandbox{workspace: workspace}
	credentials := RunCredentials{Codex: ProviderCredential{APIKey: "model-secret"}, GitHTTPCredentials: map[string]domain.GitHTTPExecutionCredential{
		"codeup.aliyun.com": {GitHTTPCredential: domain.GitHTTPCredential{Host: "codeup.aliyun.com", Platform: domain.GitPlatformCodeup, Username: "test-user"}, Token: "test-codeup-secret"},
	}}
	prepared, stop, err := prepareRunGitBinding(t.Context(), sb, command, credentials)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	credentials.GitHTTPHosts = runGitHosts(credentials)
	bound, err := bindCommand(t.Context(), sb, workspace, prepared, credentials)
	if err != nil {
		t.Fatal(err)
	}
	names := codexGitAllowedNames(t, bound)
	if !slices.Contains(names, SessionGatewayEnv) || !slices.Contains(names, "GIT_CONFIG_KEY_1") || bound.environment["GIT_CONFIG_COUNT"] != "2" {
		t.Fatal("binding was applied before the relay/helper existed")
	}
	if strings.Contains(strings.Join(bound.Argv, " "), "test-codeup-secret") {
		t.Fatal("Git token leaked to argv")
	}
	// The chat binding, other providers and non-SOP invocations retain their policy.
	for _, variant := range []string{"chat", "other-provider", "non-sop"} {
		c := command
		switch variant {
		case "chat":
			c.CredentialBindings = []CredentialBinding{BindGitWorkspace}
		case "other-provider":
			c.Provider = "codebuddy"
		case "non-sop":
			c.codexWorkflow = false
		}
		if !slices.Equal(c.Argv, WithCodexGitEnvironment(c).Argv) {
			t.Fatalf("changed %s", variant)
		}
	}
}

// Reproduce the previous core-only shell on the first turn, then resume the
// same native thread with the fixed binding. The fixture never uses real keys.
type codexGitLegacyCoreSandbox struct {
	*localSandbox
	legacyCore bool
}

func (s *codexGitLegacyCoreSandbox) Exec(ctx context.Context, command CommandSpec, sink EventSink) (string, error) {
	if s.legacyCore {
		last := command.Argv[len(command.Argv)-1]
		command.Argv = append(append(append([]string{}, command.Argv[:len(command.Argv)-1]...), "-c", `shell_environment_policy.inherit="core"`), last)
	}
	return s.localSandbox.Exec(ctx, command, sink)
}

// Opt-in, zero-cost integration: the installed Codex CLI makes a real shell
// tool call through app-server against a local Responses fixture. No real
// Codeup/OpenAI account, remote repository or existing workflow is touched.
func TestCodexSOPGitCredentialsWithNativeCLI(t *testing.T) {
	if os.Getenv("AGENTFLOW_TEST_NATIVE_PROVIDERS") != "1" {
		t.Skip("set AGENTFLOW_TEST_NATIVE_PROVIDERS=1 to exercise installed Codex")
	}
	binary, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGENTFLOW_BROWSER", "off")
	t.Setenv("UNRELATED_SECRET", "do-not-inherit")
	const secret = "fake-codeup-sop-secret"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(secret)))
	script := `import os,subprocess,hashlib
for key in ["CODEX_API_KEY","OPENAI_API_KEY","UNRELATED_SECRET","AGENTFLOW_GIT_TOKEN","GITHUB_TOKEN","GITLAB_TOKEN"]:
 assert not os.getenv(key),key+" must not reach the shell"
def fill(host,protocol="https"):
 p=subprocess.run(["git","credential","fill"],input="protocol="+protocol+"\nhost="+host+"\n\n",text=True,capture_output=True,timeout=10)
 return dict(line.split("=",1) for line in p.stdout.splitlines() if "=" in line)
c=fill("codeup.aliyun.com")
assert c.get("username")=="test-user","Codeup username not bound"
assert hashlib.sha256(c.get("password","").encode()).hexdigest()=="` + digest + `","Codeup token not bound"
for host,protocol in [("other.invalid","https"),("codeup.aliyun.com:444","https"),("codeup.aliyun.com","http")]:
 assert not fill(host,protocol).get("password"),"credential escaped its host/protocol scope"
print("CODEUP_CREDENTIAL_OK")
`
	shellCommand := "python3 -c " + shellSingleQuote(script)
	var mu sync.Mutex
	requests := 0
	verified := false
	wrong := ""
	toolOutput := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "invalid body", 400)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		requests++
		if r.Header.Get("Authorization") != "Bearer fake-model-key" || r.Header.Get("originator") != "agentflow" {
			wrong = "unexpected model credential or app-server identity"
		}
		var outputText string
		for _, raw := range sliceValue(body["input"]) {
			item, _ := raw.(map[string]any)
			if stringValue(item["type"]) == "function_call_output" {
				encoded, _ := json.Marshal(item["output"])
				toolOutput = string(encoded)
				verified = strings.Contains(toolOutput, "CODEUP_CREDENTIAL_OK")
			}
		}
		var item map[string]any
		if requests == 1 {
			tool := ""
			for _, raw := range sliceValue(body["tools"]) {
				candidate, _ := raw.(map[string]any)
				name := stringValue(candidate["name"])
				if name == "exec_command" || name == "shell_command" {
					tool = name
					break
				}
			}
			if tool == "" {
				http.Error(w, "no shell tool in Codex request", 400)
				return
			}
			args := map[string]any{"cmd": shellCommand, "max_output_tokens": 1000, "yield_time_ms": 1000}
			if tool == "shell_command" {
				args = map[string]any{"command": shellCommand, "timeout_ms": 15000}
			}
			encoded, _ := json.Marshal(args)
			item = map[string]any{"id": "fc_git", "type": "function_call", "call_id": "call_git", "name": tool, "arguments": string(encoded), "status": "completed"}
		} else {
			outputText = "GIT_RELAY_FAILED"
			if verified {
				outputText = "GIT_RELAY_OK"
			}
			item = map[string]any{"id": "msg_git", "type": "message", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": outputText, "annotations": []any{}}}}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		emit := func(typ string, value any) {
			data, _ := json.Marshal(value)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ, data)
		}
		emit("response.created", map[string]any{"type": "response.created", "response": map[string]any{"id": fmt.Sprintf("resp_%d", requests), "status": "in_progress", "output": []any{}}})
		emit("response.output_item.added", map[string]any{"type": "response.output_item.added", "output_index": 0, "item": item})
		if outputText != "" {
			emit("response.output_text.delta", map[string]any{"type": "response.output_text.delta", "item_id": "msg_git", "output_index": 0, "content_index": 0, "delta": outputText})
		}
		emit("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": 0, "item": item})
		emit("response.completed", map[string]any{"type": "response.completed", "response": map[string]any{"id": fmt.Sprintf("resp_%d", requests), "object": "response", "status": "completed", "model": "gateway-test-model", "output": []any{item}, "usage": map[string]int{"input_tokens": 10, "output_tokens": 3, "total_tokens": 13}}})
	}))
	defer server.Close()
	workspace := t.TempDir()
	credentials := RunCredentials{Codex: ProviderCredential{APIKey: "fake-model-key", BaseURL: server.URL + "/v1"}, GitHTTPCredentials: map[string]domain.GitHTTPExecutionCredential{
		"codeup.aliyun.com": {GitHTTPCredential: domain.GitHTTPCredential{Host: "codeup.aliyun.com", Username: "test-user", Platform: domain.GitPlatformCodeup}, Token: secret},
	}}
	native := &codexGitLegacyCoreSandbox{localSandbox: &localSandbox{workspace: workspace}}
	sandbox := WithSandboxCredentials(native, credentials)
	ex := domain.ExecutorDefinition{Kind: "codex", Binary: binary, Protocol: "jsonl", Model: "gateway-test-model", Args: []string{"exec", "--json", "--skip-git-repo-check", "--sandbox", "danger-full-access", "-c", "features.plugins=false", "-c", `web_search="disabled"`}}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	threadID := ""
	for _, legacyCore := range []bool{true, false} {
		native.legacyCore = legacyCore
		mu.Lock()
		requests = 0
		verified = false
		toolOutput = ""
		mu.Unlock()
		output, err := NewExecutorRunner().Run(ctx, sandbox, "credential-check", ex, domain.AgentDefinition{ID: "credential-check", Prompt: "Verify the requested Git credential binding using the shell tool."}, domain.AgentAssetBundle{}, "Check the Git credential binding.", InvocationOptions{DisableBrowser: true, ResumeSessionID: threadID}, func(event domain.TelemetryEvent) {
			if event.Name == "agent.initialized" {
				if threadID != "" && event.SessionID != threadID {
					t.Error("resume created a different native thread")
				}
				threadID = event.SessionID
			}
		})
		mu.Lock()
		want := "GIT_RELAY_OK"
		if legacyCore {
			want = "GIT_RELAY_FAILED"
		}
		ok := err == nil && output == want && verified != legacyCore && wrong == "" && threadID != ""
		detail := fmt.Sprintf("err=%v output=%q requests=%d verified=%v %s tool=%s", err, output, requests, verified, wrong, toolOutput)
		mu.Unlock()
		if !ok {
			t.Fatalf("native Codex shell binding (legacyCore=%v): %s", legacyCore, detail)
		}
	}
	filepath.WalkDir(workspace, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr == nil && !entry.IsDir() && entry.Name() != "agentflow-helper" {
			if info, e := entry.Info(); e == nil && info.Size() < 2<<20 {
				if data, e := os.ReadFile(path); e == nil && strings.Contains(string(data), secret) {
					t.Errorf("Git token persisted in %s", path)
				}
			}
		}
		return nil
	})
	t.Log("real app-server: reproduced core-only failure and resumed the same thread successfully; git credential fill, secret exclusion, host/protocol isolation and token non-persistence verified")
}

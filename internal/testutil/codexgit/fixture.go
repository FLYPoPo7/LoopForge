// Package codexgit provides local, account-free services for opt-in real CLI tests.
package codexgit

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

const GitToken = "fake-native-readonly-git-token"
const ProjectToken = "fake-native-project-token"

// Fixture serves real Git objects over authenticated HTTPS and SSH, and asks
// the vendor Codex CLI to exercise them through its own native shell tool.
// All servers bind loopback; only upload-pack is accepted. Private SSH keys
// stay in memory and the only certificate written is the public test CA.
type Fixture struct {
	ModelURL, HTTPSRemote, SSHRemote, KnownHosts, PrivateKey, WrongKey, Commit string
	HTTPHost                                                                   string
	mu                                                                         sync.Mutex
	requests, httpReads, sshReads, rejected                                    int
	toolOutput                                                                 string
	model                                                                      *httptest.Server
	git                                                                        *httptest.Server
	listener                                                                   net.Listener
	stop                                                                       context.CancelFunc
}

func New(t *testing.T, workspace string) *Fixture {
	t.Helper()
	f := &Fixture{}
	root := t.TempDir()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	run := func(input string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), git, args...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_COUNT=0", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_PARAMETERS=", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture Git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	bare := filepath.Join(root, "team", "repo.git")
	run("", "init", "--bare", "--initial-branch=main", bare)
	tree := run("", "--git-dir="+bare, "mktree")
	f.Commit = run("fixture\n", "--git-dir="+bare, "commit-tree", tree)
	run("", "--git-dir="+bare, "update-ref", "refs/heads/main", f.Commit)
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_COUNT=0"}, InheritEnv: []string{"PATH"}}
	f.git = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, token, ok := r.BasicAuth()
		if !ok || user != "fixture-user" || token != GitToken {
			f.mu.Lock()
			f.rejected++
			f.mu.Unlock()
			w.Header().Set("WWW-Authenticate", `Basic realm="read-only fixture"`)
			http.Error(w, "identity rejected", http.StatusUnauthorized)
			return
		}
		if r.URL.Query().Get("service") != "git-upload-pack" && !strings.HasSuffix(r.URL.Path, "/git-upload-pack") {
			http.Error(w, "only upload-pack allowed", http.StatusForbidden)
			return
		}
		f.mu.Lock()
		f.httpReads++
		f.mu.Unlock()
		backend.ServeHTTP(w, r)
	}))
	_, tlsKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, tlsKey.Public(), tlsKey)
	if err != nil {
		t.Fatal(err)
	}
	f.git.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: tlsKey}}}
	f.git.StartTLS()
	t.Cleanup(f.git.Close)
	u, _ := url.Parse(f.git.URL)
	f.HTTPHost = "localhost:" + u.Port()
	f.HTTPSRemote = "https://" + f.HTTPHost + "/team/repo.git"
	if err := os.WriteFile(filepath.Join(workspace, "fixture-ca.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.git.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	makeKey := func() (ssh.Signer, string) {
		_, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		signer, err := ssh.NewSignerFromKey(key)
		if err != nil {
			t.Fatal(err)
		}
		block, err := ssh.MarshalPrivateKey(key, "isolated native test")
		if err != nil {
			t.Fatal(err)
		}
		return signer, string(pem.EncodeToMemory(block))
	}
	identity, key := makeKey()
	f.PrivateKey = key
	_, f.WrongKey = makeKey()
	host, _ := makeKey()
	config := &ssh.ServerConfig{PublicKeyCallback: func(conn ssh.ConnMetadata, pub ssh.PublicKey) (*ssh.Permissions, error) {
		if conn.User() != "git" || string(pub.Marshal()) != string(identity.PublicKey().Marshal()) {
			return nil, fmt.Errorf("identity rejected")
		}
		return nil, nil
	}}
	config.AddHostKey(host)
	f.listener, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.listener.Close() })
	f.KnownHosts = knownhosts.Line([]string{f.listener.Addr().String()}, host.PublicKey())
	f.SSHRemote = "ssh://git@" + f.listener.Addr().String() + "/team/repo.git"
	ctx, cancel := context.WithCancel(t.Context())
	f.stop = cancel
	t.Cleanup(cancel)
	go func() {
		for {
			c, err := f.listener.Accept()
			if err != nil {
				return
			}
			go f.serveSSH(ctx, c, config, git, bare)
		}
	}()
	f.model = httptest.NewServer(http.HandlerFunc(f.respond))
	t.Cleanup(f.model.Close)
	f.ModelURL = f.model.URL + "/v1"
	return f
}

func (f *Fixture) serveSSH(ctx context.Context, c net.Conn, config *ssh.ServerConfig, git, bare string) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(20 * time.Second))
	conn, chans, requests, err := ssh.NewServerConn(c, config)
	if err != nil {
		return
	}
	defer conn.Close()
	go ssh.DiscardRequests(requests)
	for incoming := range chans {
		if incoming.ChannelType() != "session" {
			incoming.Reject(ssh.UnknownChannelType, "session only")
			continue
		}
		channel, requests, err := incoming.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer channel.Close()
			for request := range requests {
				if request.Type != "exec" {
					request.Reply(false, nil)
					continue
				}
				var payload struct{ Command string }
				_ = ssh.Unmarshal(request.Payload, &payload)
				if payload.Command != "git-upload-pack '/team/repo.git'" {
					request.Reply(false, nil)
					continue
				}
				request.Reply(true, nil)
				f.mu.Lock()
				f.sshReads++
				f.mu.Unlock()
				cmd := exec.CommandContext(ctx, git, "upload-pack", bare)
				cmd.Stdin = channel
				cmd.Stdout = channel
				cmd.Stderr = channel.Stderr()
				code := uint32(0)
				if cmd.Run() != nil {
					code = 1
				}
				channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{code}))
				return
			}
		}()
	}
}

func (f *Fixture) Credentials() map[string]domain.GitHTTPExecutionCredential {
	return map[string]domain.GitHTTPExecutionCredential{f.HTTPHost: {GitHTTPCredential: domain.GitHTTPCredential{Host: f.HTTPHost, Username: "fixture-user", Platform: domain.GitPlatformCodeup}, Token: GitToken}}
}
func (f *Fixture) SSHKeys() map[string]string {
	// Both aliases target this isolated endpoint; only the authorized identity is accepted.
	return map[string]string{f.SSHRemote: f.PrivateKey, strings.Replace(f.SSHRemote, "/repo.git", "/wrong.git", 1): f.WrongKey, strings.Replace(f.SSHRemote, "git@", "wrong@", 1): f.PrivateKey}
}
func (f *Fixture) Context(ctx context.Context) context.Context {
	return gitwork.WithSSHKnownHosts(ctx, &domain.GitSSHKnownHosts{Entries: f.KnownHosts + "\n"})
}

func (f *Fixture) script() string {
	gitHash := fmt.Sprintf("%x", sha256.Sum256([]byte(GitToken)))
	projectHash := fmt.Sprintf("%x", sha256.Sum256([]byte(ProjectToken)))
	return fmt.Sprintf(`import os,subprocess,hashlib,urllib.request,base64
for key in ["CODEX_API_KEY","OPENAI_API_KEY","UNRELATED_SECRET","AGENTFLOW_GIT_TOKEN","GITHUB_TOKEN","SSH_AUTH_SOCK"]:
 assert not os.getenv(key),key+" leaked into tool shell"
assert hashlib.sha256(os.environ.get("PROJECT_SERVICE_CREDENTIAL","").encode()).hexdigest()==%q,"project binding lost"
def run(args,**kw):
 return subprocess.run(args,text=True,capture_output=True,timeout=8,**kw)
def fill(host,protocol="https"):
 p=run(["git","credential","fill"],input="protocol="+protocol+"\nhost="+host+"\n\n")
 return dict(x.split("=",1) for x in p.stdout.splitlines() if "=" in x)
credentials=fill(%q)
assert credentials.get("username")=="fixture-user","HTTPS username lost"
assert hashlib.sha256(credentials.get("password","").encode()).hexdigest()==%q,"HTTPS relay lost"
for host,protocol in [("wrong.invalid","https"),(%q,"http"),(%q+"0","https")]:
 assert not fill(host,protocol).get("password"),"credential scope escaped"
assert run(["git","init","-q","https-read"]).returncode==0
p=run(["git","-c","http.sslCAInfo="+os.path.abspath("fixture-ca.pem"),"-C","https-read","fetch","--no-tags",%q,"main"])
assert p.returncode==0,p.stderr
assert run(["git","-C","https-read","rev-parse","FETCH_HEAD"]).stdout.strip()==%q
assert run(["git","init","-q","ssh-read"]).returncode==0
p=run(["git","-C","ssh-read","fetch","--no-tags",%q,"main"])
assert p.returncode==0,p.stderr
assert run(["git","-C","ssh-read","rev-parse","FETCH_HEAD"]).stdout.strip()==%q
for remote in [%q,%q,%q]:
 assert run(["git","ls-remote",remote]).returncode!=0,"unauthorized SSH identity accepted"
# The restricted Git service must reject an unrelated HTTPS identity too.
import ssl
req=urllib.request.Request(%q+"/info/refs?service=git-upload-pack")
req.add_header("Authorization","Basic "+base64.b64encode(b"wrong:wrong").decode())
try:
 urllib.request.urlopen(req,context=ssl.create_default_context(cafile="fixture-ca.pem"),timeout=5)
 raise AssertionError("wrong HTTPS identity accepted")
except urllib.error.HTTPError as e:
 assert e.code==401
print("GIT_PROJECT_SSH_OK")
`, projectHash, f.HTTPHost, gitHash, f.HTTPHost, f.HTTPHost, f.HTTPSRemote, f.Commit, f.SSHRemote, f.Commit, strings.Replace(f.SSHRemote, "/repo.git", "/wrong.git", 1), strings.Replace(f.SSHRemote, "git@", "wrong@", 1), strings.Replace(f.SSHRemote, "127.0.0.1", "localhost", 1), f.HTTPSRemote)
}
func (f *Fixture) respond(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" || r.URL.Path != "/v1/responses" {
		http.NotFound(w, r)
		return
	}
	var body map[string]any
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		http.Error(w, "bad body", 400)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	if r.Header.Get("Authorization") != "Bearer fake-model-key" || r.Header.Get("originator") != "agentflow" {
		http.Error(w, "wrong model identity", 403)
		return
	}
	var item map[string]any
	text := "GIT_PROJECT_SSH_FAILED"
	if f.requests == 1 {
		tool := ""
		for _, raw := range values(body["tools"]) {
			v, _ := raw.(map[string]any)
			name, _ := v["name"].(string)
			if name == "exec_command" || name == "shell_command" || name == "shell" {
				tool = name
				break
			}
		}
		if tool == "" {
			http.Error(w, "no native shell tool", 400)
			return
		}
		command := "python3 -c " + Quote(f.script())
		args := map[string]any{"cmd": command, "yield_time_ms": 10000, "max_output_tokens": 2000, "login": false}
		if tool == "shell_command" {
			args = map[string]any{"command": command, "timeout_ms": 25000, "login": false}
		}
		if tool == "shell" {
			args = map[string]any{"command": []string{"sh", "-c", command}, "timeout_ms": 25000}
		}
		encoded, _ := json.Marshal(args)
		item = map[string]any{"id": "fc_git", "type": "function_call", "call_id": "call_git", "name": tool, "arguments": string(encoded), "status": "completed"}
	} else {
		for _, raw := range values(body["input"]) {
			v, _ := raw.(map[string]any)
			if v["type"] == "function_call_output" {
				output, _ := json.Marshal(v["output"])
				f.toolOutput = string(output)
			}
		}
		if strings.Contains(f.toolOutput, "GIT_PROJECT_SSH_OK") {
			text = "GIT_PROJECT_SSH_OK"
		}
		item = map[string]any{"id": "msg_git", "type": "message", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": text, "annotations": []any{}}}}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	emit := func(kind string, fields map[string]any) {
		fields["type"] = kind
		data, _ := json.Marshal(fields)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, data)
	}
	rid := fmt.Sprintf("resp_%d", f.requests)
	emit("response.created", map[string]any{"response": map[string]any{"id": rid, "status": "in_progress", "output": []any{}}})
	emit("response.output_item.added", map[string]any{"output_index": 0, "item": item})
	if f.requests > 1 {
		emit("response.output_text.delta", map[string]any{"item_id": "msg_git", "output_index": 0, "content_index": 0, "delta": text})
	}
	emit("response.output_item.done", map[string]any{"output_index": 0, "item": item})
	emit("response.completed", map[string]any{"response": map[string]any{"id": rid, "object": "response", "status": "completed", "model": "gateway-test-model", "output": []any{item}, "usage": map[string]int{"input_tokens": 10, "output_tokens": 3, "total_tokens": 13}}})
}
func values(v any) []any    { x, _ := v.([]any); return x }
func Quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

func (f *Fixture) Verify(t *testing.T, workspace string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.requests != 2 || f.httpReads < 2 || f.sshReads < 1 || !strings.Contains(f.toolOutput, "GIT_PROJECT_SSH_OK") {
		t.Fatalf("requests=%d HTTPS=%d SSH=%d rejected=%d tool=%s", f.requests, f.httpReads, f.sshReads, f.rejected, f.toolOutput)
	}
	err := filepath.WalkDir(workspace, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() && info.Size() < 2<<20 {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, secret := range []string{GitToken, ProjectToken, f.PrivateKey, f.WrongKey} {
				if strings.Contains(string(data), secret) {
					return fmt.Errorf("credential persisted in %s", path)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("real CLI native shell: %d model requests, %d smart-HTTPS reads, %d SSH upload-pack sessions; project secret, denied identities, exact scopes and non-persistence verified", f.requests, f.httpReads, f.sshReads)
}

// AssertNoSecrets checks event/argv captures without disclosing fixture values.
func AssertNoSecrets(t *testing.T, text string) {
	t.Helper()
	for _, secret := range []string{GitToken, ProjectToken} {
		if strings.Contains(text, secret) {
			t.Fatal("credential value in argv/events")
		}
	}
}

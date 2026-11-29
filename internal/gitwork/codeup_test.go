package gitwork

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// This is a local Git smart-HTTPS server, not a Codeup API mock. It exercises
// the same clone/commit/push and Basic-auth helper used with Codeup PATs.
func TestCodeupStyleHTTPSCloneAndPush(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	t.Setenv("GIT_CONFIG_COUNT", "0")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_PARAMETERS", "")
	t.Setenv("NO_PROXY", "*")
	t.Setenv("no_proxy", "*")
	root := t.TempDir()
	bare := filepath.Join(root, "organization", "group", "repo.git")
	runLocal := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture Git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runLocal(root, "init", "--bare", "--initial-branch=main", bare)
	runLocal(root, "--git-dir="+bare, "config", "http.receivepack", "true")
	seed := filepath.Join(root, "seed")
	runLocal(root, "clone", bare, seed)
	runLocal(seed, "config", "user.name", "Fixture")
	runLocal(seed, "config", "user.email", "fixture@example.invalid")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("initial\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runLocal(seed, "add", "README.md")
	runLocal(seed, "commit", "-m", "initial")
	runLocal(seed, "push", "origin", "main")
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_COUNT=0"}, InheritEnv: []string{"PATH", "SystemRoot", "WINDIR"}}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, token, ok := r.BasicAuth()
		if !ok || user != "clone-account" || (token != "fake-writer-token" && token != "fake-reader-token") {
			w.Header().Set("WWW-Authenticate", `Basic realm="fixture"`)
			http.Error(w, "invalid credentials", http.StatusUnauthorized)
			return
		}
		if token == "fake-reader-token" && (r.URL.Query().Get("service") == "git-receive-pack" || strings.HasSuffix(r.URL.Path, "/git-receive-pack")) {
			http.Error(w, "write permission denied", http.StatusForbidden)
			return
		}
		backend.ServeHTTP(w, r)
	}))

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	server.StartTLS()
	defer server.Close()
	cert := filepath.Join(root, "fixture-ca.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	local, _ := url.Parse(server.URL)
	host := "localhost:" + local.Port()
	remote := "https://" + host + "/organization/group/repo.git"
	checkout := filepath.Join(root, "checkout")
	deadline, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ctx := WithHTTPRemote(WithHTTPCredentials(deadline, map[string]HTTPCredential{host: {Username: "clone-account", Token: "fake-writer-token"}}), remote)
	run := func(token, dir string, args ...string) (string, error) {
		current := WithHTTPCredentials(ctx, map[string]HTTPCredential{host: {Username: "clone-account", Token: token}})
		settings := []string{"-c", "http.sslCAInfo=" + filepath.ToSlash(cert), "-c", "http.proxy="}
		if runtime.GOOS == "windows" {
			settings = append(settings, "-c", "http.sslBackend=openssl")
		}
		return Run(current, dir, append(settings, args...)...)
	}
	must := func(dir string, args ...string) string {
		t.Helper()
		out, err := run("fake-writer-token", dir, args...)
		if err != nil {
			t.Fatalf("Git %v: %v", args, err)
		}
		return out
	}
	must(root, "clone", "--branch", "main", "--", remote, checkout)
	must(checkout, "config", "user.name", "Fixture")
	must(checkout, "config", "user.email", "fixture@example.invalid")
	must(checkout, "checkout", "-b", "cu-01-work")
	if err := os.WriteFile(filepath.Join(checkout, "README.md"), []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	must(checkout, "add", "README.md")
	must(checkout, "commit", "-m", "CU-01 fixture")
	must(checkout, "push", "origin", "HEAD:refs/heads/cu-01-work")
	head := must(checkout, "rev-parse", "HEAD")
	if got := runLocal(root, "--git-dir="+bare, "rev-parse", "refs/heads/cu-01-work"); got != head {
		t.Fatal("push did not update target work branch")
	}
	for _, token := range []string{"fake-invalid-token", "fake-reader-token"} {
		if out, err := run(token, checkout, "push", "origin", "HEAD:refs/heads/denied"); err == nil || strings.Contains(out, token) || strings.Contains(err.Error(), token) {
			t.Fatal("failed push succeeded or exposed credential")
		}
	}
	if out, err := run("fake-reader-token", checkout, "ls-remote", "--", remote); err != nil || !strings.Contains(out, "refs/heads/cu-01-work") {
		t.Fatal("reader lost read access")
	}
	if _, err := run("fake-invalid-token", checkout, "ls-remote", "--", remote); err == nil {
		t.Fatal("wrong credential read private repository")
	}
	cmd := exec.Command(git, "--git-dir="+bare, "show-ref", "--verify", "refs/heads/denied")
	if err := cmd.Run(); err == nil {
		t.Fatal("denied branch was created")
	}
	config, _ := os.Open(filepath.Join(checkout, ".git", "config"))
	if config == nil {
		t.Fatal("missing Git config")
	}
	defer config.Close()
	data, _ := io.ReadAll(config)
	if strings.Contains(string(data), "fake-writer-token") || strings.Contains(string(data), "fake-reader-token") {
		t.Fatal("token persisted in checkout config")
	}
}

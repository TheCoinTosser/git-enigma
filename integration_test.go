package main

import (
	"bytes"
	"math/rand"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func rejects(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Error("expected rejection")
		}
	}()
	fn()
}
func TestAuthenticatedEncryption(t *testing.T) {
	k := random(32)
	a := aead(k)
	b := seal(a, "path", []byte("name"))
	if bytes.Equal(b, seal(a, "path", []byte("name"))) {
		t.Fatal("nonce reuse")
	}
	rejects(t, func() { openBox(a, "data", b) })
	rejects(t, func() { openBox(aead(random(32)), "path", b) })
	b[len(b)-1] ^= 1
	rejects(t, func() { openBox(a, "path", b) })
	for _, name := range []string{"..", ".GIT", "GIT-REMOTE-KEY.TXT", "a/b", "a\\b", "bad:stream"} {
		rejects(t, func() { validate(name, true) })
	}
}
func TestAccess(t *testing.T) {
	c := config{remote: remote{ID: "repo"}, Port: "1234", Mode: "proxy", Password: "test"}
	r := httptest.NewRequest("GET", c.endpoint()+"/info/refs?service=git-upload-pack", nil)
	w := httptest.NewRecorder()
	handler(c).ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatal(w.Code)
	}
	r.SetBasicAuth("enigma", "test")
	r.Host = "other"
	w = httptest.NewRecorder()
	handler(c).ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}
func setupTest(t *testing.T) (string, string, func(string, bool, ...string) string, func(string, ...string) string) {
	if testing.Short() {
		t.Skip()
	}
	root := t.TempDir()
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	exe := filepath.Join(root, "git-enigma"+ext)
	if binary := os.Getenv("ENIGMA_TEST_BINARY"); binary != "" {
		b, e := os.ReadFile(binary)
		check(e)
		check(os.WriteFile(exe, b, 0700))
	} else if out, e := exec.Command("go", "build", "-buildvcs=false", "-o", exe, ".").CombinedOutput(); e != nil {
		t.Fatal(string(out))
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	t.Setenv("GIT_AUTHOR_NAME", "Test Author")
	t.Setenv("GIT_AUTHOR_EMAIL", "author@example.org")
	t.Setenv("GIT_COMMITTER_NAME", "Test Author")
	t.Setenv("GIT_COMMITTER_EMAIL", "author@example.org")
	t.Setenv("NO_PROXY", "127.0.0.1")
	run := func(dir string, want bool, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		var err bytes.Buffer
		cmd.Stderr = &err
		out, e := cmd.Output()
		if (e == nil) != want {
			t.Fatalf("%v: %v %s %s", args, e, out, err.String())
		}
		return strings.TrimSpace(string(out))
	}
	ok := func(dir string, args ...string) string { t.Helper(); return run(dir, true, args...) }
	return root, exe, run, ok
}
func TestHybrid(t *testing.T) {
	root, exe, run, ok := setupTest(t)
	a, b, w := filepath.Join(root, "one"), filepath.Join(root, "two"), filepath.Join(root, "wire.git")
	check(os.Mkdir(a, 0700))
	ok(root, "init", "--bare", "-b", "main", w)
	ok(a, "enigma", "init", "--mode=helper")
	if got := ok(a, "enigma", "doctor"); !strings.Contains(got, "No remotes configured") || !strings.Contains(got, "initial commit") {
		t.Fatal("missing new repository diagnostics", got)
	}
	ok(a, "enigma", "remote", "add", "origin", w)
	check(os.Mkdir(filepath.Join(a, "secret folder"), 0700))
	path := "secret folder/秘密.bin"
	data := append([]byte("private\x00data"), random(1024)...)
	check(os.WriteFile(filepath.Join(a, path), data, 0600))
	ok(a, "add", ".")
	ok(a, "commit", "-m", "private message")
	id := ok(a, "rev-parse", "HEAD")
	ok(a, "tag", "-a", "v1", "-m", "private tag")
	ok(a, "push", "-u", "origin", "main", "--tags")
	if got := ok(a, "enigma", "doctor"); !strings.Contains(got, "Current commit "+id) || !strings.Contains(got, "Origin: remote access and history verified.") {
		t.Fatal("missing commit or remote diagnostics", got)
	}
	if ok(a, "status", "--porcelain") != "" || ok(w, "rev-parse", "main") == id {
		t.Fatal("unexpected working tree or wire ID")
	}
	first := ok(w, "ls-tree", "--name-only", "main")
	if len(strings.Fields(first)) != 3 || strings.Contains(first, "secret") {
		t.Fatal(first)
	}
	for _, obj := range strings.Fields(ok(w, "rev-list", "--objects", "--no-object-names", "--all")) {
		raw := ok(w, "cat-file", "-p", obj)
		for _, s := range []string{"secret folder", "private", "Test Author", keyFile, ".gitignore"} {
			if strings.Contains(raw, s) {
				t.Fatalf("leaked %q", s)
			}
		}
	}
	ok(root, "enigma", "clone", w, b, "--key", filepath.Join(a, keyFile))
	if ok(b, "rev-parse", "HEAD") != id || ok(b, "rev-parse", "v1") != ok(a, "rev-parse", "v1") {
		t.Fatal("history mismatch")
	}
	restored, e := os.ReadFile(filepath.Join(b, path))
	check(e)
	if !bytes.Equal(data, restored) {
		t.Fatal("binary mismatch")
	}
	c := load(b)
	run(b, false, "enigma", "doctor")
	srv := exec.Command(exe, "serve", "--foreground")
	srv.Dir = b
	srv.Stderr = os.Stderr
	check(srv.Start())
	defer func() { srv.Process.Kill(); srv.Wait() }()
	for i := 0; i < 100; i++ {
		conn, e := net.DialTimeout("tcp", c.host(), 100*time.Millisecond)
		if e == nil {
			conn.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	check(os.WriteFile(filepath.Join(b, "new"), []byte("change"), 0600))
	ok(b, "add", ".")
	ok(b, "commit", "-m", "next")
	ok(b, "push")
	second := ok(w, "ls-tree", "--name-only", "main")
	if len(strings.Fields(second)) != 2 {
		t.Fatalf("expected just meta and one new chunk, got %s", second)
	}
	if _, err := os.Stat(cachePath(c)); err != nil {
		t.Fatal(err)
	}
	ok(a, "pull", "--ff-only")
	if ok(a, "rev-parse", "HEAD") != ok(b, "rev-parse", "HEAD") {
		t.Fatal("pull mismatch")
	}
	ok(a, "branch", "feature")
	ok(a, "push", "origin", "feature")
	ok(b, "fetch")
	ok(b, "switch", "-c", "feature", "--track", "origin/feature")
	check(os.WriteFile(filepath.Join(b, "feature.txt"), []byte("branch data"), 0600))
	ok(b, "add", ".")
	ok(b, "commit", "-m", "feature")
	ok(b, "push")
	ok(a, "fetch")
	ok(a, "merge", "--no-ff", "-m", "merge test", "origin/feature")
	ok(a, "push")
	ok(b, "switch", "main")
	ok(b, "pull", "--ff-only")
	if ok(a, "rev-parse", "HEAD") != ok(b, "rev-parse", "HEAD") {
		t.Fatal("merge mismatch")
	}
	ok(b, "push", "origin", "--delete", "feature")
	run(w, false, "rev-parse", "--verify", "refs/heads/feature")
	// Use seeded, incompressible input so Zstandard cannot mask a regression
	// that resends the entire file after a one-byte edit.
	large := make([]byte, 10<<20)
	_, e = rand.New(rand.NewSource(17)).Read(large)
	check(e)
	target := filepath.Join(a, "large.bin")
	check(os.WriteFile(target, large, 0600))
	ok(a, "add", "large.bin")
	ok(a, "commit", "-m", "large file")
	ok(a, "push")
	ok(b, "pull", "--ff-only")
	large[len(large)/2] ^= 1
	check(os.WriteFile(target, large, 0600))
	ok(a, "commit", "-am", "one byte")
	ok(a, "push")
	sizes := strings.Fields(ok(w, "rev-list", "--objects", "--no-object-names", "--disk-usage", "main", "^main~1"))
	growth, e := strconv.Atoi(sizes[0])
	check(e)
	st, e := os.Stat(cachePath(load(a)))
	check(e)
	t.Logf("10 MiB input: one-byte edit added %d Git object bytes, cache %d bytes", growth, st.Size())
	if growth >= 256<<10 || st.Size() >= 512<<10 {
		t.Fatal("unexpected storage growth")
	}
	// Inspect the incremental fetch before local Git installs the new tip.
	warm := prepare(t.TempDir(), c, true)
	warmBytes, e := strconv.Atoi(ok(warm.wire.dir, "rev-list", "--disk-usage", "--objects", "main", "^main~1"))
	check(e)
	blobs := ok(warm.wire.dir, "cat-file", "--batch-all-objects", "--batch-check=%(objecttype)")
	t.Logf("incremental fetch: %d blobs, %d bytes of new Git objects", strings.Count(blobs, "blob"), warmBytes)
	if strings.Count(blobs, "blob") > 10 {
		t.Fatal("re-downloaded file history")
	}
	ok(b, "pull", "--ff-only")
	ok(a, "mv", "large.bin", "moved.bin")
	ok(a, "commit", "-m", "rename")
	ok(a, "push")
	if got := ok(w, "ls-tree", "--name-only", "main"); got != "meta" {
		t.Fatalf("rename duplicated chunks: %d entries", len(strings.Fields(got)))
	}
	ok(b, "pull", "--ff-only")
	got, e := os.ReadFile(filepath.Join(b, "moved.bin"))
	check(e)
	if !bytes.Equal(got, large) {
		t.Fatal("incremental restoration failed")
	}
	warm = prepare(t.TempDir(), c, true)
	if strings.Contains(ok(warm.wire.dir, "cat-file", "--batch-all-objects", "--batch-check=%(objecttype)"), "blob") {
		t.Fatal("warm fetch contained file blobs")
	}
	check(os.WriteFile(cachePath(c), []byte("broken"), 0600))
	ok(b, "fetch")
	fresh := filepath.Join(root, "cold")
	ok(root, "enigma", "clone", w, fresh, "--key", filepath.Join(a, keyFile), "--mode", "helper")
	got, e = os.ReadFile(filepath.Join(fresh, "moved.bin"))
	check(e)
	if !bytes.Equal(got, large) {
		t.Fatal("cold restoration failed")
	}
	ok(fresh, "enigma", "config", "cache", "off")
	ok(fresh, "fetch")
	if _, e := os.Stat(cachePath(load(fresh))); !os.IsNotExist(e) {
		t.Fatal("cache persisted in off mode")
	}
	kp := filepath.Join(a, keyFile)
	original, e := os.ReadFile(kp)
	check(e)
	check(os.WriteFile(kp, []byte("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="), 0600))
	run(a, false, "fetch")
	check(os.WriteFile(kp, original, 0600))
	before := ok(w, "rev-parse", "main")
	ok(a, "add", "-f", keyFile)
	ok(a, "commit", "-m", "bad")
	run(a, false, "push")
	ok(a, "rm", "--cached", keyFile)
	ok(a, "commit", "-m", "still bad")
	run(a, false, "push")
	if ok(w, "rev-parse", "main") != before {
		t.Fatal("pushed key")
	}
	ok(b, "enigma", "mode", "helper")
	ok(b, "enigma", "doctor")
	// A server can write a valid Git commit but cannot authenticate a replacement manifest.
	tree := ok(w, "rev-parse", "main^{tree}")
	bad := ok(w, "commit-tree", tree, "-m", "forged")
	ok(w, "update-ref", "refs/heads/main", bad)
	run(b, false, "fetch")
	if ok(b, "rev-parse", "origin/main") != ok(b, "rev-parse", "HEAD") {
		t.Fatal("unauthenticated update")
	}
}

func TestProxySSHFailure(t *testing.T) {
	root, _, _, ok := setupTest(t)
	ok(root, "enigma", "init", "--mode=proxy")
	c := load(root)
	c.remote = remote{ID: "test", URL: "git@example.invalid:repo.git"}
	srv := httptest.NewUnstartedServer(nil)
	c.Port = strconv.Itoa(srv.Listener.Addr().(*net.TCPAddr).Port)
	srv.Config.Handler = handler(c)
	srv.Start()
	defer srv.Close()
	t.Setenv("GIT_SSH_VARIANT", "ssh")
	for _, tc := range []struct{ diagnostic, want, exclude string }{
		{"git@github.com: Permission denied (publickey).", "ssh -T git@github.com", "synchronization failed"},
		{"git@example.invalid: Permission denied (publickey,password).", "ssh-add -l", "github.com"},
		{"Host key verification failed.", "proxy.log", "ssh-add"},
	} {
		t.Setenv("GIT_SSH_COMMAND", "echo private-details >&2; echo '"+tc.diagnostic+"' >&2; exit 255;")
		endpoint := strings.Replace(c.endpoint(), "http://", "http://enigma:"+c.Password+"@", 1)
		cmd := exec.Command("git", "ls-remote", endpoint)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		msg := string(out)
		if err == nil || !strings.Contains(msg, tc.want) || strings.Contains(msg, tc.exclude) || strings.Contains(msg, "private-details") {
			t.Fatalf("unexpected Git output: %s", msg)
		}
		if runtime.GOOS == "darwin" && strings.Contains(tc.diagnostic, "github.com") {
			for _, hint := range []string{"ssh-add --apple-use-keychain", "UseKeychain yes", "AddKeysToAgent yes", "IdentityFile ~/.ssh/id_ed25519"} {
				if !strings.Contains(msg, hint) {
					t.Fatalf("missing %q in %s", hint, msg)
				}
			}
		}
	}
}

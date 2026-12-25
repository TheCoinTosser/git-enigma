package main

import (
	"bufio"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestExistingRepository(t *testing.T) {
	root, exe, run, ok := setupTest(t)
	a := filepath.Join(root, "work")
	w := filepath.Join(root, "upstream.git")
	backup := filepath.Join(root, "backup.git")
	second := filepath.Join(root, "second")
	ok(root, "init", "-b", "main", a)
	for _, d := range []string{w, backup} {
		ok(root, "init", "--bare", "-b", "main", d)
	}
	ok(a, "remote", "add", "origin", "../upstream.git")
	ok(a, "remote", "add", "backup", backup)
	ok(a, "remote", "set-url", "--push", "backup", backup)
	check(os.WriteFile(filepath.Join(a, "secret.txt"), []byte("plaintext"), 0600))
	ok(a, "add", ".")
	ok(a, "commit", "-m", "private")
	ok(a, "tag", "-a", "release", "-m", "sensitive")
	ok(a, "push", "-u", "origin", "main", "--tags")
	other := ok(w, "commit-tree", "main^{tree}", "-p", "main", "-m", "remote-only work")
	ok(w, "update-ref", "refs/heads/remote-only", other)
	tips := refs(w)
	ok(a, "commit", "--allow-empty", "-m", "not published")
	local := ok(a, "rev-parse", "HEAD")
	index := ok(a, "write-tree")
	ok(a, "enigma", "init", "--mode", "helper")
	c := load(a)
	run(a, false, "enigma", "init")
	if got := load(a); got.Password != c.Password || got.named("origin").ID != c.named("origin").ID {
		t.Fatal("repeat init changed configuration")
	}
	if len(c.Remotes) != 2 || c.named("origin").ID == c.named("backup").ID {
		t.Fatal("routing")
	}
	if ok(a, "rev-parse", "--abbrev-ref", "@{upstream}") != "origin/main" {
		t.Fatal("lost tracking branch")
	}
	if got := ok(a, "remote", "-v"); strings.Contains(got, "upstream.git") || strings.Contains(got, "backup.git") {
		t.Fatal(got)
	}
	run(a, false, "fetch", "origin")
	run(a, false, "push", "origin", "main")
	run(a, false, "push", backup, "main")
	if len(refs(backup)) > 0 {
		t.Fatal("plaintext push escaped")
	}
	ok(a, "enigma", "migrate", "origin", "--dry-run")
	run(a, false, "enigma", "migrate", "origin")
	if !maps.Equal(tips, refs(w)) {
		t.Fatal("preflight changed remote")
	}
	// Change a tip after preview but before the user's confirmation.
	pending := exec.Command(exe, "migrate", "origin")
	pending.Dir = a
	in, e := pending.StdinPipe()
	check(e)
	out, e := pending.StdoutPipe()
	check(e)
	check(pending.Start())
	reader := bufio.NewReader(out)
	for {
		line, e := reader.ReadString('\n')
		check(e)
		if strings.Contains(line, "This rewrites remote history") {
			break
		}
	}
	ok(w, "update-ref", "refs/heads/main", other)
	_, e = io.WriteString(in, "y\n")
	check(e)
	in.Close()
	io.Copy(io.Discard, reader)
	if pending.Wait() == nil || ok(w, "rev-parse", "main") != other {
		t.Fatal("overwrote concurrent update")
	}
	ok(w, "update-ref", "refs/heads/main", tips["refs/heads/main"])
	migrate := func(want bool) {
		cmd := exec.Command(exe, "migrate", "origin")
		cmd.Dir = a
		cmd.Stdin = strings.NewReader("y\n")
		out, e := cmd.CombinedOutput()
		if (e == nil) != want {
			t.Fatalf("migration: %s (%v)", out, e)
		}
	}
	ok(w, "config", "receive.denyNonFastForwards", "true")
	migrate(false)
	if !maps.Equal(tips, refs(w)) {
		t.Fatal("partial migration")
	}
	ok(w, "config", "receive.denyNonFastForwards", "false")
	migrate(true)
	if ok(a, "rev-parse", "HEAD") != local || ok(a, "write-tree") != index {
		t.Fatal("changed local history or index")
	}
	if ok(w, "log", "-1", "--format=%s", "main") != "enigma" {
		t.Fatal("missing encrypted tip")
	}
	for ref, id := range tips {
		if !strings.Contains(ok(a, "ls-remote", "--refs", "origin"), id+"\t"+ref) {
			t.Fatal("lost ref", ref)
		}
	}
	migrate(false)
	bundles, e := filepath.Glob(filepath.Join(a, ".git", "enigma", "backups", "*.bundle"))
	check(e)
	if len(bundles) == 0 {
		t.Fatal("missing bundle")
	}
	ok(a, "bundle", "verify", bundles[0])
	recovery := filepath.Join(root, "recovered.git")
	ok(root, "clone", "--bare", bundles[0], recovery)
	if !maps.Equal(refs(recovery), tips) {
		t.Fatal("incomplete recovery bundle")
	}
	ok(root, "init", "-b", "main", second)
	ok(second, "remote", "add", "origin", w)
	run(second, false, "enigma", "init", "--mode", "helper")
	if ok(second, "remote", "get-url", "origin") != w {
		t.Fatal("failed setup changed remote")
	}
	ok(second, "enigma", "init", "--mode", "helper", "--key", filepath.Join(a, keyFile))
	ok(second, "fetch", "origin")
	if ok(second, "rev-parse", "origin/main") != tips["refs/heads/main"] {
		t.Fatal("wrong restored history")
	}
	ok(a, "enigma", "mode", "proxy")
	ok(a, "enigma", "serve")
	defer ok(a, "enigma", "stop")
	if got := ok(a, "enigma", "serve"); !strings.Contains(got, "already running") {
		t.Fatal("repeat serve did not detect the proxy", got)
	}
	ok(a, "push", "backup", "main")
	if !strings.Contains(ok(a, "ls-remote", "backup", "main"), local) {
		t.Fatal("proxy backup")
	}
	if !strings.Contains(ok(a, "ls-remote", "origin", "main"), tips["refs/heads/main"]) {
		t.Fatal("proxy origin")
	}
	for _, r := range c.Remotes {
		if _, e := os.Stat(cachePath(c.selectRemote(r))); e != nil {
			t.Fatal(e)
		}
	}
}

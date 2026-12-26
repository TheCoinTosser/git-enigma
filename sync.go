package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func gitCmd(dir string, args ...string) *exec.Cmd {
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Stderr = os.Stderr
	for _, v := range os.Environ() {
		k, _, _ := strings.Cut(v, "=")
		switch strings.ToUpper(k) {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_PREFIX", "GIT_PROTOCOL", "GIT_NAMESPACE", "GIT_SHALLOW_FILE", "GIT_QUARANTINE_PATH", "GIT_PUSH_OPTION_COUNT":
			continue
		case "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES":
			if dir != os.Getenv("ENIGMA_PLAIN") {
				continue
			}
		}
		c.Env = append(c.Env, v)
	}
	c.Env = append(c.Env, "GIT_NO_REPLACE_OBJECTS=1")
	return c
}
func git(dir string, args ...string) string {
	b, e := gitCmd(dir, args...).Output()
	check(e)
	return strings.TrimSpace(string(b))
}

// Keep only a bounded diagnostic excerpt while streaming Git's stderr as usual.
type gitDiagnostic struct{ tail []byte }

func (d *gitDiagnostic) Write(p []byte) (int, error) {
	const limit = 8192
	n := len(p)
	if n >= limit {
		d.tail = d.tail[:0]
		p = p[n-limit:]
	}
	if excess := len(d.tail) + len(p) - limit; excess > 0 {
		d.tail = d.tail[excess:]
	}
	d.tail = append(d.tail, p...)
	return n, nil
}

type sshAuthError struct{ github bool }

func (e sshAuthError) Error() string {
	msg := "Git Enigma: upstream SSH authentication failed (publickey).\nCheck loaded keys with ssh-add -l. Load your SSH key, replacing the example path if needed:\n"
	if runtime.GOOS == "darwin" {
		msg += "  ssh-add --apple-use-keychain ~/.ssh/id_ed25519"
	} else {
		msg += "  ssh-add ~/.ssh/id_ed25519"
	}
	if e.github {
		msg += "\nTest GitHub access with ssh -T git@github.com."
		if runtime.GOOS == "darwin" {
			msg += "\nFor automatic loading, add or merge this block in ~/.ssh/config:\nHost github.com\n    AddKeysToAgent yes\n    UseKeychain yes\n    IdentityFile ~/.ssh/id_ed25519"
		}
	}
	return msg
}

func upstreamGit(dir string, args ...string) string {
	out, _, err := runUpstreamGit(dir, args...)
	check(err)
	return out
}

func runUpstreamGit(dir string, args ...string) (string, string, error) {
	cmd := gitCmd(dir, args...)
	var diagnostic gitDiagnostic
	cmd.Stderr = io.MultiWriter(os.Stderr, &diagnostic)
	out, err := cmd.Output()
	if err != nil {
		stderr := string(diagnostic.tail)
		for line := range strings.SplitSeq(stderr, "\n") {
			if host, methods, ok := strings.Cut(line, ": Permission denied ("); ok && strings.Contains(methods, "publickey") {
				panic(sshAuthError{github: host == "git@github.com"})
			}
		}
		return "", stderr, err
	}
	return strings.TrimSpace(string(out)), "", nil
}

func refs(dir string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(git(dir, "for-each-ref", "--format=%(objectname) %(refname)", "refs/heads", "refs/tags"), "\n") {
		if id, name, ok := strings.Cut(line, " "); ok {
			out[name] = id
		}
	}
	return out
}

type state struct {
	KeyID  [32]byte
	Config config
	Map    mapping
	Size   int
	Old    map[string]string
}

func (s state) engine(dir string) *engine {
	k := key(s.Config.Root)
	require(sha256.Sum256(k) == s.KeyID, "key changed during synchronization")
	return &engine{plain: db{dir: filepath.Join(dir, "plain.git"), size: s.Size}, wire: db{dir: filepath.Join(dir, "wire.git"), size: s.Size}, a: aead(k), mapping: s.Map}
}
func (g *engine) close() { g.plain.close(); g.wire.close() }
func prepare(dir string, c config, advertise bool) *engine {
	size := 20
	if c.Format == "sha256" {
		size = 32
	}
	s := state{sha256.Sum256(key(c.Root)), c, newMap(), size, map[string]string{}}
	g := s.engine(dir)
	defer g.close()
	for _, d := range []string{g.plain.dir, g.wire.dir} {
		git(dir, "init", "--quiet", "--bare", "--template=", "--object-format="+c.Format, "--initial-branch="+c.Branch, d)
	}
	w, p := g.wire.dir, g.plain.dir
	cached := g.loadMetadata(c)
	if cached != nil {
		objects := git(c.Root, "rev-parse", "--path-format=absolute", "--git-path", "objects")
		require(!strings.ContainsAny(objects, "\r\n"), "invalid object directory")
		info := filepath.Join(p, "objects", "info")
		check(os.MkdirAll(info, 0700))
		check(os.WriteFile(filepath.Join(info, "alternates"), []byte(filepath.ToSlash(objects)+"\n"), 0600))
	}
	git(w, "config", "fetch.fsckObjects", "true")
	upstreamGit(w, "fetch", "--quiet", "--no-auto-maintenance", "--no-tags", "--no-recurse-submodules", "--", c.URL, "+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*")
	s.Old = refs(w)
	if len(s.Old) > 0 {
		head := upstreamGit(w, "ls-remote", "--symref", "--", c.URL, "HEAD")
		if strings.HasPrefix(head, "ref: refs/heads/") {
			ref, _, _ := strings.Cut(head[5:], "\t")
			if s.Old[ref] != "" {
				git(p, "symbolic-ref", "HEAD", ref)
			}
		}
	}
	var updates bytes.Buffer
	for ref, id := range s.Old {
		obj := g.decrypt(id)
		require(obj.Kind == "commit" || strings.HasPrefix(ref, "refs/tags/"), "invalid branch")
		fmt.Fprintf(&updates, "update %s %s\n", ref, obj.ID)
	}
	cmd := gitCmd(p, "update-ref", "--stdin")
	cmd.Stdin = &updates
	check(cmd.Run())
	if len(s.Old) > 0 && !maps.Equal(cached, s.Old) {
		git(p, "fsck", "--strict", "--no-dangling", "--no-progress")
	}
	if !maps.Equal(cached, s.Old) {
		if cached != nil {
			g.prune(s.Old)
		}
		// HTTP discovery runs before Git installs the advertised tips locally.
		// Retain the previous cache for the following RPC.
		if !advertise {
			g.saveMetadata(c, s.Old)
		}
	}
	check(os.WriteFile(filepath.Join(dir, "state"), marshal(s), 0600))
	hooks := filepath.Join(p, "hooks")
	check(os.MkdirAll(hooks, 0700))
	check(os.WriteFile(filepath.Join(hooks, "pre-receive"), []byte("#!/bin/sh\nexec \"$ENIGMA_EXE\" internal-push\n"), 0700))
	git(p, "config", "core.hooksPath", filepath.ToSlash(hooks))
	git(p, "config", "receive.fsckObjects", "true")
	return g
}

// This runs in Git's quarantine. Reject the local transaction unless the
// encrypted server accepts every requested update against the fetched tips.
func preReceive() {
	dir := os.Getenv("ENIGMA_SESSION")
	require(dir != "", "missing session")
	b, e := os.ReadFile(filepath.Join(dir, "state"))
	check(e)
	var s state
	check(json.Unmarshal(b, &s))
	g := s.engine(dir)
	defer g.close()
	args := []string{"push", "--progress", "--porcelain", "--no-thin", "--atomic", "--no-follow-tags", "--no-verify", "--recurse-submodules=no"}
	fmt.Fprintln(os.Stderr, "Git Enigma: encrypting changes for", s.Config.Name)
	started := time.Now()
	last := started
	known := len(g.Forward)
	g.progress = func() {
		if time.Since(last) >= 3*time.Second {
			fmt.Fprintf(os.Stderr, "Git Enigma: encrypting history, %d revisions completed (%s elapsed)\n", len(g.Forward)-known, time.Since(started).Round(time.Second))
			last = time.Now()
		}
	}
	next := maps.Clone(s.Old)
	var specs []string
	for {
		var old, id, ref string
		_, e := fmt.Fscan(os.Stdin, &old, &id, &ref)
		if e == io.EOF {
			break
		}
		check(e)
		require(strings.HasPrefix(ref, "refs/heads/") || strings.HasPrefix(ref, "refs/tags/"), "unsupported ref")
		expected := strings.Repeat("0", 2*s.Size)
		if tip := s.Old[ref]; tip != "" {
			expected = s.Map.Reverse[tip].ID
		}
		require(old == expected, "remote changed since advertisement, fetch and retry")
		args = append(args, "--force-with-lease="+ref+":"+s.Old[ref])
		wire := ""
		if strings.Trim(id, "0") != "" {
			kind := git(g.plain.dir, "cat-file", "-t", id)
			require(kind == "commit" || strings.HasPrefix(ref, "refs/tags/"), "invalid branch")
			wire = g.encrypt(pair{id, kind})
		}
		specs = append(specs, wire+":"+ref)
		if wire == "" {
			delete(next, ref)
		} else {
			next[ref] = wire
		}
	}
	require(len(specs) > 0, "empty push")
	args = append(args, "--", s.Config.URL)
	args = append(args, specs...)
	fmt.Fprintln(os.Stderr, "Git Enigma: pushing encrypted objects to", s.Config.Name)
	upstreamGit(g.wire.dir, args...)
	fmt.Fprintln(os.Stderr, "Git Enigma: remote accepted the push, updating local metadata")
	g.saveMetadata(s.Config, next)
}
func serveGit(c config, service string, stateless, advertise bool, in io.Reader, out io.Writer) {
	require(service == "git-upload-pack" || service == "git-receive-pack", "unsupported service")
	dir, e := os.MkdirTemp("", "git-enigma-")
	check(e)
	defer os.RemoveAll(dir)
	g := prepare(dir, c, advertise)
	args := []string{"-c", "protocol.version=0", strings.TrimPrefix(service, "git-")}
	if stateless {
		args = append(args, "--stateless-rpc")
	}
	if advertise {
		args = append(args, "--advertise-refs")
	}
	args = append(args, ".")
	cmd := gitCmd(g.plain.dir, args...)
	exe, e := os.Executable()
	check(e)
	cmd.Env = append(cmd.Env, "ENIGMA_EXE="+filepath.ToSlash(exe), "ENIGMA_SESSION="+dir, "ENIGMA_PLAIN="+g.plain.dir)
	cmd.Stdin = in
	cmd.Stdout = out
	if advertise {
		fmt.Fprintf(out, "%04x# service=%s\n0000", len(service)+15, service)
	}
	check(cmd.Run())
}
func helper(id string) {
	c := load(".")
	require(c.Mode == "helper", "repository is not in helper mode")
	for _, r := range c.Remotes {
		if r.ID != id {
			continue
		}
		service := os.Getenv("GIT_EXT_SERVICE")
		serveGit(c.selectRemote(r), service, false, false, os.Stdin, os.Stdout)
		return
	}
	panic("unknown Git Enigma transport ID")
}

package main

import (
	"bufio"
	"bytes"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

func (c config) advertised() map[string]string {
	out := map[string]string{}
	data, stderr, err := runUpstreamGit(c.Root, "ls-remote", "--refs", "--", c.URL)
	if err != nil {
		reason := "Check the host address, network connection and Git credentials."
		if strings.Contains(strings.ToLower(stderr), "repository not found") {
			reason = "Check the repository owner, name and read access. If the repository hasn't been created, create it empty on the host first."
		}
		panic(fmt.Sprintf("cannot read remote %q (%s). %s", c.Name, displayURL(c.URL), reason))
	}
	for _, line := range strings.Split(data, "\n") {
		if line == "" {
			continue
		}
		id, name, ok := strings.Cut(line, "\t")
		require(ok, "invalid remote advertisement")
		if !strings.HasPrefix(name, "refs/heads/") && !strings.HasPrefix(name, "refs/tags/") {
			fmt.Fprintf(os.Stderr, "%s: outside migration scope: %s\n", c.Name, name)
			continue
		}
		out[name] = id
	}
	return out
}

func (c config) bare(dir, name string) db {
	p := filepath.Join(dir, name+".git")
	git(dir, "init", "--quiet", "--bare", "--template=", "--object-format="+c.Format, p)
	size := 20
	if c.Format == "sha256" {
		size = 32
	}
	return db{dir: p, size: size}
}

// Read from the actual destination, never local branches or tracking refs.
// Classify the whole reachable graph, including mixed or partially rewritten
// histories. A recognizable encrypted commit is never treated as plaintext.
func (c config) snapshot(dir string, k []byte, fn func(string, *engine, map[string]string)) {
	before := c.advertised()
	if len(before) == 0 {
		fn("empty", nil, before)
		return
	}
	source := c.bare(dir, "snapshot")
	upstreamGit(source.dir, "-c", "fetch.fsckObjects=true", "fetch", "--quiet", "--no-tags", "--no-recurse-submodules", "--", c.URL, "+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*")
	tips := refs(source.dir)
	require(maps.Equal(tips, before), "upstream changed while reading it; retry")
	g := &engine{a: aead(k), mapping: newMap()}
	defer g.close()
	marker := git(source.dir, "log", "--all", "-1", "--format=%H", "--grep=^enigma$")
	if marker == "" {
		marker = git(source.dir, "log", "--all", "-1", "--format=%H", "--author=Git Enigma <enigma@localhost>")
	}
	if marker != "" {
		g.wire = source
		g.plain = c.bare(dir, "restored")
		for _, id := range tips {
			g.decrypt(id)
		}
		fn("encrypted", g, tips)
		return
	}
	g.plain = source
	g.wire = c.bare(dir, "wire")
	fn("plaintext", g, tips)
}
func (c config) inspect(k []byte) {
	dir, e := os.MkdirTemp("", "enigma-inspect-")
	check(e)
	defer os.RemoveAll(dir)
	fmt.Fprintln(os.Stderr, "Checking", c.Name)
	c.snapshot(dir, k, func(kind string, _ *engine, tips map[string]string) {
		fmt.Fprintf(os.Stderr, "%s: %s (%d branches and tags)\n", c.Name, kind, len(tips))
		if kind == "plaintext" {
			fmt.Fprintln(os.Stderr, "Normal sync blocked. Review with git enigma migrate", c.Name, "--dry-run")
		}
	})
}

func (c config) migrate(dry bool) {
	k := key(c.Root)
	dir, e := os.MkdirTemp("", "enigma-migration-")
	check(e)
	defer os.RemoveAll(dir)
	c.snapshot(dir, k, func(kind string, g *engine, tips map[string]string) {
		require(kind == "plaintext", "migration requires a plaintext upstream; found "+kind)
		names := slices.Sorted(maps.Keys(tips))
		fmt.Printf("Replace the following plaintext refs on %s (%s) with encrypted history:\n", c.Name, displayURL(c.URL))
		for _, name := range names {
			fmt.Println(tips[name], name)
		}
		fmt.Println("Only remote branches and tags are included. Other refs, forks and host backups may retain plaintext.")
		require(git(g.plain.dir, "log", "--all", "-1", "--format=%H", "--", ":(icase,top,literal)"+keyFile) == "", "reserved key path in remote history")
		next := map[string]string{}
		for _, name := range names {
			id := tips[name]
			next[name] = g.encrypt(pair{id, git(g.plain.dir, "cat-file", "-t", id)})
		}
		// Reconstruct into an independent empty repository before replacing refs.
		verify := &engine{plain: c.bare(dir, "verify"), wire: db{dir: g.wire.dir, size: g.wire.size}, a: aead(k), mapping: newMap()}
		defer verify.close()
		var updates bytes.Buffer
		for _, name := range names {
			p := verify.decrypt(next[name])
			require(p.ID == tips[name], "verification failed for "+name)
			fmt.Fprintf(&updates, "update %s %s\n", name, p.ID)
		}
		set := gitCmd(verify.plain.dir, "update-ref", "--stdin")
		set.Stdin = &updates
		check(set.Run())
		git(verify.plain.dir, "fsck", "--strict", "--no-dangling", "--no-progress")
		if dry {
			fmt.Println("Dry run verified. No remote changes.")
			return
		}
		fmt.Println("Back up git-remote-key.txt separately. This rewrites remote history and can affect collaborators.")
		fmt.Printf("Replace the remote history on %s? [y/N] ", c.Name)
		reply, e := bufio.NewReader(os.Stdin).ReadString('\n')
		reply = strings.ToLower(strings.TrimSpace(reply))
		require(e == nil && (reply == "y" || reply == "yes"), "migration cancelled")
		backupDir := filepath.Join(filepath.Dir(configFile(c.Root)), "backups")
		check(os.MkdirAll(backupDir, 0700))
		bundle := filepath.Join(backupDir, c.ID+"-"+token()+".bundle")
		git(g.plain.dir, "bundle", "create", bundle, "--branches", "--tags")
		check(os.Chmod(bundle, 0600))
		git(g.plain.dir, "bundle", "verify", bundle)
		fmt.Println("Local plaintext recovery bundle:", bundle)
		require(bytes.Equal(k, key(c.Root)), "key changed during migration")
		require(maps.Equal(tips, c.advertised()), "remote refs changed; migration aborted")
		args := []string{"push", "--atomic", "--no-follow-tags", "--no-verify", "--no-thin", "--recurse-submodules=no"}
		for _, name := range names {
			args = append(args, "--force-with-lease="+name+":"+tips[name])
		}
		args = append(args, "--", c.URL)
		for _, name := range names {
			args = append(args, next[name]+":"+name)
		}
		upstreamGit(g.wire.dir, args...)
		require(maps.Equal(next, c.advertised()), "push returned success but remote refs differ; inspect before retrying")
		g.saveMetadata(c, next)
		fmt.Println("Encrypted and verified", c.Name)
	})
}

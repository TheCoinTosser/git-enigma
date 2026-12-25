package main

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

type remote struct {
	Name, URL, ID string
	Original      string // retain the spelling of relative paths and Git URL aliases
}

func displayURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		u.User = nil
		u.RawQuery = ""
		u.Fragment = ""
		return u.String()
	}
	if strings.Contains(raw, "://") {
		return "(URL omitted)"
	}
	return raw
}

func (c config) selectRemote(r remote) config { c.remote = r; return c }
func (c config) named(name string) config {
	for _, r := range c.Remotes {
		if r.Name == name {
			return c.selectRemote(r)
		}
	}
	panic("unknown encrypted remote: " + name)
}

func (c config) checkRoutes() {
	names := strings.Fields(git(c.Root, "remote"))
	require(len(names) == len(c.Remotes), "unmanaged or missing remote; use git enigma remote add for new remotes")
	for _, name := range names {
		r := c.named(name)
		require(git(c.Root, "remote", "get-url", "--all", name) == r.endpoint() && git(c.Root, "remote", "get-url", "--push", "--all", name) == r.endpoint(), "remote URL changed outside Git Enigma: "+name)
	}
}

func makeRemote(name, url, base string) remote {
	require(name != "" && !strings.HasPrefix(name, "-") && !strings.ContainsAny(name, "/\n\r \t"), "invalid remote name")
	git(base, "check-ref-format", "refs/remotes/"+name+"/test")
	require(url != "" && !strings.HasPrefix(url, "-") && !strings.ContainsAny(url, "\r\n"), "expected a single remote URL")
	r := remote{Name: name, Original: url, ID: token()}
	if !strings.Contains(url, ":") || filepath.IsAbs(url) {
		if !filepath.IsAbs(url) {
			url = filepath.Join(base, url)
		}
		var e error
		url, e = filepath.Abs(url)
		check(e)
	} else {
		require(strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "ssh://") || strings.HasPrefix(url, "file://") || (!strings.Contains(url, "::") && !strings.Contains(url, "://")), "use HTTPS, SSH or a local path")
	}
	r.URL = url
	return r
}

func discover(root string) []remote {
	var out []remote
	for _, name := range strings.Fields(git(root, "remote")) {
		require(!strings.HasPrefix(name, "-"), "invalid remote name")
		url := git(root, "remote", "get-url", "--all", name)
		require(url == git(root, "remote", "get-url", "--push", "--all", name), "separate push destinations unsupported for "+name+"; use one URL per remote")
		r := makeRemote(name, url, root)
		r.Original = git(root, "config", "--local", "--get-all", "remote."+name+".url")
		require(!strings.ContainsAny(r.Original, "\r\n"), "multiple fetch URLs for "+name)
		out = append(out, r)
	}
	return out
}

// Stage every URL change under Git's own config lock. Never leave some
// remotes on plaintext while the rest have already switched transports.
func (c config) install(add string) {
	path := filepath.Join(filepath.Dir(filepath.Dir(configFile(c.Root))), "config")
	regular(path)
	st, e := os.Stat(path)
	check(e)
	lock := path + ".lock"
	f, e := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, st.Mode().Perm())
	check(e)
	committed := false
	defer func() {
		if !committed {
			os.Remove(lock)
		}
	}()
	check(f.Close())
	original, e := os.ReadFile(path)
	check(e)
	check(os.WriteFile(lock, original, st.Mode().Perm()))
	set := func(args ...string) { git(c.Root, append([]string{"config", "--file", lock}, args...)...) }
	for _, r := range c.Remotes {
		prefix := "remote." + r.Name + "."
		endpoint := c.selectRemote(r).endpoint()
		set("--replace-all", prefix+"url", endpoint)
		if gitCmd(c.Root, "config", "--file", lock, "--get-all", prefix+"pushurl").Run() == nil {
			set("--unset-all", prefix+"pushurl")
		}
		if add == r.Name {
			set(prefix+"fetch", "+refs/heads/*:refs/remotes/"+r.Name+"/*")
		}
	}
	if c.Mode == "helper" {
		set("protocol.ext.allow", "user")
	} else {
		k := "credential.http://" + c.host()
		set("http.http://"+c.host()+".proxy", "")
		set("http.http://"+c.host()+".followRedirects", "false")
		set("--replace-all", k+".helper", "")
		set("--add", k+".helper", "!git enigma credential")
		set(k+".useHttpPath", "true")
	}
	// Keep the private settings consistent if Git refuses the config change.
	file := configFile(c.Root)
	old, readErr := os.ReadFile(file)
	if readErr != nil && !os.IsNotExist(readErr) {
		check(readErr)
	}
	c.save()
	if e := os.Rename(lock, path); e != nil {
		if readErr == nil {
			check(os.WriteFile(file, old, 0600))
		} else {
			check(os.Remove(file))
		}
		check(e)
	}
	committed = true
	c.checkRoutes()
}

func (c config) changeMode(mode string) {
	require(mode == "helper" || mode == "proxy", "expected helper or proxy")
	c.checkRoutes()
	c.Mode = mode
	c.install("")
	ready(c)
}
func (c config) add(name, url string, inspect bool) config {
	c.checkRoutes()
	for _, r := range c.Remotes {
		require(r.Name != name, "remote already configured")
	}
	base, e := os.Getwd()
	check(e)
	r := makeRemote(name, url, base)
	c = c.selectRemote(r)
	if inspect {
		c.inspect(key(c.Root))
	}
	c.Remotes = append(c.Remotes, r)
	c.install(name)
	return c
}

const guardScript = "#!/bin/sh\nexec git enigma check-push \"$1\" \"$2\"\n"

func (c config) guard() {
	// Never replace another tool's hook or write into a shared hooks directory.
	if gitCmd(c.Root, "config", "--get", "core.hooksPath").Run() == nil {
		fmt.Fprintln(os.Stderr, "Custom hooks path: add 'git enigma check-push \"$1\" \"$2\" || exit 1' to your pre-push hook.")
		return
	}
	hooks := filepath.Join(filepath.Dir(filepath.Dir(configFile(c.Root))), "hooks")
	check(os.MkdirAll(hooks, 0700))
	p := filepath.Join(hooks, "pre-push")
	f, e := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if os.IsExist(e) {
		b, _ := os.ReadFile(p)
		if !bytes.Equal(b, []byte(guardScript)) {
			fmt.Fprintln(os.Stderr, "Existing pre-push hook retained. Add 'git enigma check-push \"$1\" \"$2\" || exit 1' to guard direct pushes.")
		}
		return
	}
	check(e)
	_, e = f.WriteString(guardScript)
	check(e)
	check(f.Close())
}
func (c config) checkPush(name, url string) {
	r := c.named(name)
	require(url == r.endpoint(), "push blocked: expected the configured Git Enigma endpoint")
}

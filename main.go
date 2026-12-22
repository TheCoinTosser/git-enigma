package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const keyFile = "git-remote-key.txt"

type config struct {
	Cache                                                     string
	Root, Mode, URL, Name, Branch, Format, ID, Port, Password string
}

func (c config) host() string { return "127.0.0.1:" + c.Port }
func (c config) endpoint() string {
	if c.Mode == "proxy" {
		return "http://" + c.host() + "/" + c.ID + ".git"
	}
	return "enigma://" + c.ID
}
func configFile(root string) string {
	return filepath.Join(git(root, "rev-parse", "--path-format=absolute", "--git-common-dir"), "enigma", "config.json")
}
func (c config) save() {
	file := configFile(c.Root)
	check(os.MkdirAll(filepath.Dir(file), 0700))
	check(os.WriteFile(file, marshal(c), 0600))
}
func load(dir string) config {
	root := git(dir, "rev-parse", "--show-toplevel")
	b, e := os.ReadFile(configFile(root))
	check(e)
	var c config
	check(json.Unmarshal(b, &c))
	c.Root = root
	return c
}
func regular(p string) {
	st, e := os.Lstat(p)
	check(e)
	require(st.Mode().IsRegular(), "expected regular file: "+p)
}
func readKey(p string) []byte {
	regular(p)
	b, e := os.ReadFile(p)
	check(e)
	k, e := base64.StdEncoding.Strict().DecodeString(strings.TrimSpace(string(b)))
	require(e == nil && len(k) == 32, "invalid Base64 AES-256 key")
	return k
}
func key(root string) []byte {
	require(git(root, "ls-files", "--", ":(icase,top,literal)"+keyFile) == "", "key is tracked")
	require(gitCmd(root, "check-ignore", "-q", "--", keyFile).Run() == nil, "key must be ignored")
	return readKey(filepath.Join(root, keyFile))
}
func ignore(root string) {
	p := filepath.Join(root, ".gitignore")
	if _, e := os.Lstat(p); !os.IsNotExist(e) {
		regular(p)
	}
	b, e := os.ReadFile(p)
	if !os.IsNotExist(e) {
		check(e)
	}
	if bytes.Contains(append([]byte("\n"), bytes.ReplaceAll(b, []byte("\r"), nil)...), []byte("\n/"+keyFile+"\n")) && gitCmd(root, "check-ignore", "-q", "--", keyFile).Run() == nil {
		return
	}
	f, e := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	check(e)
	defer f.Close()
	if len(b) > 0 && b[len(b)-1] != '\n' {
		_, e = f.WriteString("\n")
		check(e)
	}
	_, e = f.WriteString("/" + keyFile + "\n")
	check(e)
}
func initRepo(dir, mode, port, source string) config {
	require(mode == "helper" || mode == "proxy", "mode must be helper or proxy")
	root := git(dir, "rev-parse", "--show-toplevel")
	_, e := os.Stat(configFile(root))
	require(os.IsNotExist(e), "already configured")
	require(git(root, "ls-files", "--", ":(icase,top,literal)"+keyFile) == "" && git(root, "log", "--all", "-1", "--format=%H", "--", ":(icase,top,literal)"+keyFile) == "", "key path exists in index or history")
	require(git(root, "remote") == "", "existing remotes must be explicitly removed before setup")
	if port == "" {
		l, e := net.Listen("tcp4", "127.0.0.1:0")
		check(e)
		port = strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
		l.Close()
	}
	n, e := strconv.Atoi(port)
	require(e == nil && n > 0 && n <= 65535, "invalid port")
	ignore(root)
	p := filepath.Join(root, keyFile)
	if _, e := os.Lstat(p); os.IsNotExist(e) {
		k := random(32)
		if source != "" {
			k = readKey(source)
		}
		f, e := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		check(e)
		_, e = fmt.Fprintln(f, base64.StdEncoding.EncodeToString(k))
		check(e)
		check(f.Close())
	}
	key(root)
	branch := git(root, "branch", "--show-current")
	if branch == "" {
		branch = "main"
	}
	c := config{Root: root, Mode: mode, Branch: branch, Format: git(root, "rev-parse", "--show-object-format"), ID: token(), Password: token() + token(), Port: port}
	c.save()
	return c
}
func (c config) credentials() {
	if c.Mode != "proxy" {
		return
	}
	k := "credential.http://" + c.host() + ".helper"
	git(c.Root, "config", "--local", "http.http://"+c.host()+".proxy", "")
	git(c.Root, "config", "--local", "http.http://"+c.host()+".followRedirects", "false")
	git(c.Root, "config", "--local", "--replace-all", k, "")
	git(c.Root, "config", "--local", "--add", k, "!git enigma credential")
	git(c.Root, "config", "--local", "credential.http://"+c.host()+".useHttpPath", "true")
}
func (c config) changeMode(mode string) {
	require(mode == "helper" || mode == "proxy", "expected helper or proxy")
	require(c.Name != "" && git(c.Root, "remote", "get-url", "--all", c.Name) == c.endpoint() && git(c.Root, "remote", "get-url", "--push", "--all", c.Name) == c.endpoint(), "remote mismatch")
	c.Mode = mode
	c.credentials()
	git(c.Root, "remote", "set-url", c.Name, c.endpoint())
	c.save()
	ready(c)
}
func (c config) add(name, url string) config {
	require(c.URL == "" && git(c.Root, "remote") == "", "one configured remote per repository")
	require(name != "" && !strings.HasPrefix(name, "-") && !strings.ContainsAny(name, "/\n\r "), "invalid remote name")
	git(c.Root, "check-ref-format", "refs/remotes/"+name+"/test")
	require(url != "" && !strings.HasPrefix(url, "-") && !strings.ContainsAny(url, "\r\n"), "invalid URL")
	if !strings.Contains(url, ":") || filepath.IsAbs(url) {
		var e error
		url, e = filepath.Abs(url)
		check(e)
	} else {
		require(strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "ssh://") || strings.HasPrefix(url, "file://") || (!strings.Contains(url, "::") && !strings.Contains(url, "://")), "use HTTPS, SSH or local path")
	}
	c.URL = url
	c.Name = name
	c.save()
	c.credentials()
	git(c.Root, "remote", "add", name, c.endpoint())
	require(git(c.Root, "remote", "get-url", "--push", name) == c.endpoint(), "unexpected push URL")
	return c
}
func clone(args []string) {
	require(len(args) >= 3, "clone URL DEST --key FILE [--mode proxy|helper]")
	f := flag.NewFlagSet("clone", flag.ExitOnError)
	source := f.String("key", "", "key path")
	mode := f.String("mode", "proxy", "transport")
	port := f.String("port", "", "proxy port")
	format := f.String("format", "sha1", "object format")
	branch := f.String("branch", "", "branch")
	check(f.Parse(args[2:]))
	require(*mode == "helper" || *mode == "proxy", "invalid mode")
	readKey(*source)
	dir := args[1]
	check(os.Mkdir(dir, 0700))
	git(dir, "init", "-q", "--object-format="+*format)
	c := initRepo(dir, "helper", *port, *source).add("origin", args[0])
	// Bootstrap through the helper so clone never needs an already-running proxy.
	git(dir, "fetch", "--tags", "origin")
	if *branch == "" {
		for _, line := range strings.Split(git(dir, "ls-remote", "--symref", "origin", "HEAD"), "\n") {
			if strings.HasPrefix(line, "ref: refs/heads/") {
				*branch = strings.Split(line[16:], "\t")[0]
			}
		}
	}
	if *branch != "" {
		git(dir, "check-ref-format", "refs/heads/"+*branch)
		// Only our freshly created ignore file is replaced on first checkout.
		git(dir, "checkout", "-f", "-B", *branch, "--track", "origin/"+*branch)
		c.Branch = *branch
	} else {
		require(git(dir, "branch", "-r") == "", "remote HEAD missing; specify --branch")
	}
	ignore(c.Root)
	key(c.Root)
	c.save()
	c.changeMode(*mode)
}
func ready(c config) {
	fmt.Println("Configured", c.Mode, c.endpoint())
	if c.Mode == "proxy" {
		fmt.Println("Run git enigma serve in this repository before using the remote.")
	}
}
func credential(args []string) {
	if len(args) != 1 || args[0] != "get" {
		return
	}
	data, e := io.ReadAll(io.LimitReader(os.Stdin, 65536))
	check(e)
	opts := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		k, v, _ := strings.Cut(line, "=")
		opts[k] = v
	}
	c := load(".")
	if c.Mode == "proxy" && opts["protocol"] == "http" && opts["host"] == c.host() && opts["path"] == c.ID+".git" {
		fmt.Printf("username=enigma\npassword=%s\n\n", c.Password)
	}
}
func main() {
	defer func() {
		if e := recover(); e != nil {
			fmt.Fprintln(os.Stderr, "git-enigma:", e)
			os.Exit(1)
		}
	}()
	a := os.Args[1:]
	if len(a) == 1 && a[0] == "internal-push" {
		preReceive()
		return
	}
	if strings.HasPrefix(filepath.Base(os.Args[0]), "git-remote-enigma") {
		require(len(a) == 2, "expected remote and URL")
		helper(a[1])
		return
	}
	if len(a) == 0 {
		fmt.Println("git enigma init | remote add NAME URL | clone URL DEST --key FILE | mode helper|proxy | config cache metadata|off | serve [DIR...] | status | doctor | token")
		return
	}
	switch a[0] {
	case "config":
		require(len(a) == 3 && a[1] == "cache" && (a[2] == "metadata" || a[2] == "off"), "config cache metadata|off")
		c := load(".")
		c.Cache = a[2]
		c.save()
		if c.Cache == "off" {
			if e := os.Remove(cachePath(c)); e != nil && !os.IsNotExist(e) {
				check(e)
			}
		}
		fmt.Println("Cache", c.Cache, "(restart any running proxy)")
	case "credential":
		credential(a[1:])
	case "mode":
		require(len(a) == 2, "mode helper|proxy")
		load(".").changeMode(a[1])
	case "init":
		f := flag.NewFlagSet("init", flag.ExitOnError)
		mode := f.String("mode", "proxy", "integration")
		port := f.String("port", "", "proxy port")
		check(f.Parse(a[1:]))
		ready(initRepo(".", *mode, *port, ""))
	case "remote":
		require(len(a) == 4 && a[1] == "add", "remote add NAME URL")
		ready(load(".").add(a[2], a[3]))
	case "clone":
		clone(a[1:])
	case "serve":
		dirs := a[1:]
		if len(dirs) == 0 {
			dirs = []string{"."}
		}
		errs := make(chan error, len(dirs))
		for _, dir := range dirs {
			c := load(dir)
			require(c.Mode == "proxy" && c.URL != "", "configure proxy remote first")
			key(c.Root)
			l, e := net.Listen("tcp4", c.host())
			check(e)
			server := &http.Server{Addr: c.host(), Handler: handler(c), ReadHeaderTimeout: 10 * time.Second}
			fmt.Println("Serving", c.endpoint())
			go func() { errs <- server.Serve(l) }()
		}
		check(<-errs)
	case "token":
		fmt.Println(load(".").Password)
	case "status", "doctor":
		c := load(".")
		key(c.Root)
		fmt.Println("AES-256-GCM, key valid and ignored")
		if cacheOff(c) {
			fmt.Println("Cache off")
		} else {
			var n int64
			if st, e := os.Stat(cachePath(c)); e == nil {
				n = st.Size()
			}
			fmt.Printf("Metadata cache %d bytes\n", n)
		}
		ready(c)
		if c.URL != "" {
			require(git(c.Root, "remote", "get-url", "--all", c.Name) == c.endpoint() && git(c.Root, "remote", "get-url", "--push", "--all", c.Name) == c.endpoint(), "remote mismatch")
			if a[0] == "doctor" {
				git(c.Root, "ls-remote", c.Name)
				fmt.Println("Verified remote access and history")
			}
		}
	default:
		panic("unknown command")
	}
}

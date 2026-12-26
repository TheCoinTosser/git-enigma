package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

const keyFile = "git-remote-key.txt"

type config struct {
	Cache                                      string
	Root, Mode, Branch, Format, Port, Password string
	Remotes                                    []remote
	remote
}

func (c config) host() string { return "127.0.0.1:" + c.Port }
func (c config) endpoint() string {
	if c.Mode == "proxy" {
		return "http://" + c.host() + "/" + c.ID + ".git"
	}
	return "ext::git enigma transport " + c.ID
}
func configFile(root string) string {
	return filepath.Join(git(root, "rev-parse", "--path-format=absolute", "--git-common-dir"), "enigma", "config.json")
}
func (c config) save() {
	file := configFile(c.Root)
	check(os.MkdirAll(filepath.Dir(file), 0700))
	c.remote = remote{}
	f, e := os.CreateTemp(filepath.Dir(file), "settings-*")
	check(e)
	defer os.Remove(f.Name())
	defer f.Close()
	_, e = f.Write(marshal(c))
	check(e)
	check(f.Close())
	check(os.Rename(f.Name(), file))
}
func load(dir string) config {
	root := git(dir, "rev-parse", "--show-toplevel")
	b, e := os.ReadFile(configFile(root))
	if os.IsNotExist(e) {
		panic("Git Enigma is not initialized here. Run git enigma init.")
	}
	check(e)
	var c config
	check(json.Unmarshal(b, &c))
	c.Root = root
	if len(c.Remotes) > 0 {
		c.remote = c.Remotes[0]
	}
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
	probe := gitCmd(dir, "rev-parse", "--absolute-git-dir")
	probe.Stderr = io.Discard
	if probe.Run() != nil {
		path, err := filepath.Abs(dir)
		check(err)
		for {
			_, err := os.Lstat(filepath.Join(path, ".git"))
			require(os.IsNotExist(err), "Git could not open the existing repository. Check its permissions and configuration.")
			parent := filepath.Dir(path)
			if parent == path {
				break
			}
			path = parent
		}
		git(dir, "init", "-b", "main")
		fmt.Println("Created a Git repository.")
	}
	root := git(dir, "rev-parse", "--show-toplevel")
	_, e := os.Stat(configFile(root))
	if e == nil {
		panic("this repository is already initialized by Git Enigma. Run git enigma status to view its configuration")
	}
	if !os.IsNotExist(e) {
		check(e)
	}
	require(git(root, "ls-files", "--", ":(icase,top,literal)"+keyFile) == "" && git(root, "log", "--all", "-1", "--format=%H", "--", ":(icase,top,literal)"+keyFile) == "", "key path exists in index or history")
	remotes := discover(root)
	if port == "" {
		l, e := net.Listen("tcp4", "127.0.0.1:0")
		check(e)
		port = strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
		l.Close()
	}
	n, e := strconv.Atoi(port)
	require(e == nil && n > 0 && n <= 65535, "invalid port")

	branch := git(root, "branch", "--show-current")
	if branch == "" {
		branch = "main"
	}
	c := config{Root: root, Mode: mode, Branch: branch, Format: git(root, "rev-parse", "--show-object-format"), Remotes: remotes, Password: token() + token(), Port: port}
	p := filepath.Join(root, keyFile)
	_, e = os.Lstat(p)
	create := os.IsNotExist(e)
	var k []byte
	if create {
		k = random(32)
		if source != "" {
			k = readKey(source)
		}
	} else {
		k = readKey(p)
		if source != "" {
			require(bytes.Equal(k, readKey(source)), "key file already exists with a different key")
		}
	}
	for _, r := range remotes {
		c.selectRemote(r).inspect(k)
	}
	ignore(root)
	info := filepath.Join(filepath.Dir(filepath.Dir(configFile(root))), "info")
	check(os.MkdirAll(info, 0700))
	exclude := filepath.Join(info, "exclude")
	if _, e := os.Lstat(exclude); !os.IsNotExist(e) {
		regular(exclude)
	}
	f, e := os.OpenFile(exclude, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	check(e)
	_, e = fmt.Fprintln(f, "\n/"+keyFile)
	check(e)
	check(f.Close())
	if create {
		f, e := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		check(e)
		_, e = fmt.Fprintln(f, base64.StdEncoding.EncodeToString(k))
		check(e)
		check(f.Close())
	}
	require(bytes.Equal(k, key(root)), "key changed during initialization")
	c.install("")
	c.guard()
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
	// The initial fetch authenticates all reachable objects. Avoid a second
	// full download for preflight during clone.
	c := initRepo(dir, "helper", *port, *source).add("origin", args[0], false)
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
	fmt.Printf("%s configured\n", upperInitial(c.Mode))
	for _, r := range c.Remotes {
		fmt.Printf("%s: %s\n", upperInitial(r.Name), c.selectRemote(r).endpoint())
	}
	if c.Mode == "proxy" {
		fmt.Println("Run git enigma serve in this repository before using the remote.")
	}
}

func upperInitial(s string) string {
	for i, r := range s {
		return string(unicode.ToUpper(r)) + s[i+len(string(r)):]
	}
	return s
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
	for _, r := range c.Remotes {
		if c.Mode == "proxy" && opts["protocol"] == "http" && opts["host"] == c.host() && opts["path"] == r.ID+".git" {
			fmt.Printf("username=enigma\npassword=%s\n\n", c.Password)
			return
		}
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
	if len(a) == 0 {
		fmt.Println("git enigma init [--key FILE] | remote add NAME URL | migrate NAME [--dry-run] | clone URL DEST --key FILE | mode helper|proxy | config cache metadata|off | serve [--foreground] [DIR...] | stop [DIR...] | status | doctor | token")
		return
	}
	switch a[0] {
	case "check-push":
		require(len(a) == 3, "invalid push destination")
		load(".").checkPush(a[1], a[2])
	case "migrate":
		require(len(a) == 2 || (len(a) == 3 && a[2] == "--dry-run"), "migrate NAME [--dry-run]")
		c := load(".")
		c.checkRoutes()
		c.named(a[1]).migrate(len(a) == 3)
	case "config":
		require(len(a) == 3 && a[1] == "cache" && (a[2] == "metadata" || a[2] == "off"), "config cache metadata|off")
		c := load(".")
		c.Cache = a[2]
		c.save()
		if c.Cache == "off" {
			for _, r := range c.Remotes {
				if e := os.Remove(cachePath(c.selectRemote(r))); e != nil && !os.IsNotExist(e) {
					check(e)
				}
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
		source := f.String("key", "", "existing key file")
		check(f.Parse(a[1:]))
		ready(initRepo(".", *mode, *port, *source))
	case "remote":
		require(len(a) == 4 && a[1] == "add", "remote add NAME URL")
		ready(load(".").add(a[2], a[3], true))
	case "clone":
		clone(a[1:])
	case "transport":
		require(len(a) == 2, "missing transport ID")
		helper(a[1])
	case "serve":
		serve(a[1:])
	case "internal-serve":
		runProxy(proxyConfigs(nil), true)
	case "stop":
		stop(a[1:])
	case "token":
		fmt.Println(load(".").Password)
	case "doctor":
		doctor(load("."))
	case "status":
		c := load(".")
		key(c.Root)
		fmt.Println("AES-256-GCM, key valid and git ignored")

		c.checkRoutes()
		ready(c)
		for _, r := range c.Remotes {
			target := c.selectRemote(r)
			if cacheOff(c) {
				fmt.Println(r.Name, "cache off")
			} else {
				var n int64
				if st, e := os.Stat(cachePath(target)); e == nil {
					n = st.Size()
				}
				fmt.Printf("%s metadata cache %d bytes\n", r.Name, n)
			}
		}
	default:
		panic("unknown command")
	}
}

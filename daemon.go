package main

import (
	"bufio"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

func proxyConfigs(dirs []string) []config {
	if len(dirs) == 0 {
		dirs = []string{"."}
	}
	var configs []config
	for _, dir := range dirs {
		c := load(dir)
		require(c.Mode == "proxy" && len(c.Remotes) > 0, "configure a proxy remote first")
		c.checkRoutes()
		key(c.Root)
		configs = append(configs, c)
	}
	return configs
}

func serve(args []string) {
	if len(args) > 0 && args[0] == "--foreground" {
		runProxy(proxyConfigs(args[1:]), false)
		return
	}
	for _, c := range proxyConfigs(args) {
		startProxy(c)
	}
}

const proxyControl = "/_enigma/daemon"

func control(c config, method string) (int, error) {
	req, e := http.NewRequest(method, "http://"+c.host()+proxyControl, nil)
	if e != nil {
		return 0, e
	}
	req.SetBasicAuth("enigma", c.Password)
	client := http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	res, e := client.Do(req)
	if e != nil {
		return 0, e
	}
	defer res.Body.Close()
	return res.StatusCode, nil
}

func startProxy(c config) {
	if code, _ := control(c, http.MethodGet); code == http.StatusNoContent {
		fmt.Println("Proxy already running on", c.host())
		return
	}
	exe, e := os.Executable()
	check(e)
	logPath := filepath.Join(filepath.Dir(configFile(c.Root)), "proxy.log")
	log, e := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	check(e)
	defer log.Close()
	cmd := exec.Command(exe, "internal-serve")
	cmd.Dir = c.Root
	detach(cmd)
	cmd.Stderr = log
	stdout, e := cmd.StdoutPipe()
	check(e)
	defer stdout.Close()
	check(cmd.Start())
	ready := make(chan string, 1)
	go func() { line, _ := bufio.NewReader(stdout).ReadString('\n'); ready <- line }()
	var line string
	select {
	case line = <-ready:
	case <-time.After(20 * time.Second):
	}
	if line != "ready\n" {
		cmd.Process.Kill()
		cmd.Wait()
		panic("proxy did not start. See " + logPath)
	}
	check(cmd.Process.Release())
	fmt.Println("Proxy running on", c.host())
}

func runProxy(configs []config, background bool) {
	errs := make(chan error, len(configs))
	for _, c := range configs {
		l, e := net.Listen("tcp4", c.host())
		check(e)
		server := &http.Server{ReadHeaderTimeout: 10 * time.Second}
		var shutdown sync.Once
		gitHandler := handler(c)
		server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != proxyControl {
				gitHandler.ServeHTTP(w, r)
				return
			}
			u, p, ok := r.BasicAuth()
			if r.Host != c.host() || r.Header.Get("Origin") != "" || !ok || u != "enigma" || subtle.ConstantTimeCompare([]byte(p), []byte(c.Password)) != 1 {
				http.NotFound(w, r)
				return
			}
			switch r.Method {
			case http.MethodGet:
				w.WriteHeader(http.StatusNoContent)
			case http.MethodPost:
				w.WriteHeader(http.StatusAccepted)
				shutdown.Do(func() {
					go func() { errs <- server.Shutdown(context.Background()) }()
				})
			default:
				w.WriteHeader(http.StatusMethodNotAllowed)
			}
		})
		go func() {
			e := server.Serve(l)
			if !errors.Is(e, http.ErrServerClosed) {
				errs <- e
			}
		}()
		if !background {
			fmt.Println("Serving", c.Root, "on", c.host())
		}
	}
	if background {
		fmt.Println("ready")
		os.Stdout.Close()
	}
	for range configs {
		check(<-errs)
	}
}

func stop(dirs []string) {
	if len(dirs) == 0 {
		dirs = []string{"."}
	}
	for _, dir := range dirs {
		c := load(dir)
		code, e := control(c, http.MethodPost)
		if e != nil {
			var op *net.OpError
			if errors.As(e, &op) && op.Op == "dial" {
				fmt.Println("Proxy is not running on", c.host())
				continue
			}
			check(e)
		}
		require(code == http.StatusAccepted, "proxy did not accept the stop request")
		fmt.Println("Proxy stopping on", c.host())
	}
}

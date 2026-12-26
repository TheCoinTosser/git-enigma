package main

import (
	"compress/gzip"
	"crypto/subtle"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

func handler(c config) http.Handler {
	lock := make(chan struct{}, 1)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if e := recover(); e != nil {
				fmt.Fprintln(os.Stderr, "sync failed:", e)
				// Only return fixed guidance. Git errors may include credentials.
				msg := "Git Enigma synchronization failed. Check .git/enigma/proxy.log or foreground output."
				if auth, ok := e.(sshAuthError); ok {
					msg = auth.Error()
				}
				http.Error(w, msg, http.StatusBadGateway)
			}
		}()
		w.Header().Set("Cache-Control", "no-store")
		target := c
		for _, rem := range c.Remotes {
			if strings.HasPrefix(r.URL.Path, "/"+rem.ID+".git/") {
				target = c.selectRemote(rem)
				break
			}
		}
		base := "/" + target.ID + ".git/"
		if r.Host != c.host() || r.Header.Get("Origin") != "" || !strings.HasPrefix(r.URL.Path, base) {
			http.NotFound(w, r)
			return
		}
		u, p, ok := r.BasicAuth()
		if !ok || u != "enigma" || subtle.ConstantTimeCompare([]byte(p), []byte(c.Password)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="Git Enigma"`)
			http.Error(w, "authentication required", 401)
			return
		}
		service := strings.TrimPrefix(r.URL.Path, base)
		adv := r.Method == "GET" && service == "info/refs"
		var in io.Reader
		if adv {
			service = r.URL.Query().Get("service")
			w.Header().Set("Content-Type", "application/x-"+service+"-advertisement")
		} else {
			if r.Method != "POST" || r.Header.Get("Content-Type") != "application/x-"+service+"-request" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/x-"+service+"-result")
			in = r.Body
			if r.Header.Get("Content-Encoding") == "gzip" {
				z, e := gzip.NewReader(in)
				check(e)
				defer z.Close()
				in = z
			}
		}
		select {
		case lock <- struct{}{}:
			defer func() { <-lock }()
		case <-r.Context().Done():
			return
		}
		serveGit(target, service, true, adv, in, w)
	})
}

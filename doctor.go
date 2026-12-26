package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

func doctor(c config) {
	fmt.Println("Repository", c.Root)
	head := gitCmd(c.Root, "rev-parse", "--verify", "--quiet", "HEAD")
	if id, err := head.Output(); err == nil {
		fmt.Println("Current commit", strings.TrimSpace(string(id)))
	} else {
		fmt.Println("Current commit unavailable. Make an initial commit before pushing.")
	}
	key(c.Root)
	fmt.Println("Repository key is valid and ignored by Git.")
	c.checkRoutes()
	fmt.Println("Mode", c.Mode)
	if len(c.Remotes) == 0 {
		fmt.Println("No remotes configured. Use git enigma remote add NAME URL to add one.")
		return
	}
	if c.Mode == "proxy" {
		code, err := control(c, http.MethodGet)
		require(err == nil && code == http.StatusNoContent, "Git Enigma proxy is unavailable on "+c.host()+". Run git enigma serve and check its startup output.")
		fmt.Println("Proxy is running on", c.host())
	}
	failed := false
	for _, r := range c.Remotes {
		cmd := gitCmd(c.Root, "ls-remote", "--refs", "--", r.Name)
		cmd.Stdout = io.Discard
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "%s: could not read the encrypted remote through Git Enigma. Check host credentials, connectivity and the repository key. Plaintext history requires git enigma migrate %s --dry-run.\n", r.Name, r.Name)
			failed = true
			continue
		}
		fmt.Printf("%s: remote access and history verified.\n", upperInitial(r.Name))
	}
	require(!failed, "one or more remote checks failed")
}

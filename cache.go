package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Only wire commits and trees enter Pack. The file bytes and encrypted
// manifests are blobs, so they never enter the persistent cache.
type metadata struct {
	Tips   map[string]string
	IDs    map[string]pair
	Pack   []byte
	Chunks map[string]location
}

func (g *engine) record(id string, p pair) {
	g.Forward[p.ID] = id
	g.Reverse[id] = p
}
func cachePath(c config) string {
	return filepath.Join(filepath.Dir(configFile(c.Root)), "metadata-"+c.ID+".cache")
}
func cacheLabel(c config) string { return "cache/" + c.ID + "/" + c.Format + "/" + c.URL }
func cacheOff(c config) bool     { return c.Cache == "off" || os.Getenv("ENIGMA_NO_CACHE") == "1" }
func traceCache(format string, args ...any) {
	if os.Getenv("ENIGMA_TRACE") == "1" {
		fmt.Fprintf(os.Stderr, "enigma: "+format+"\n", args...)
	}
}
func (g *engine) loadMetadata(c config) (tips map[string]string) {
	if cacheOff(c) {
		return nil
	}
	defer func() {
		if recover() != nil {
			tips = nil
			traceCache("cache unusable, fetching full history")
		}
	}()
	b, e := os.ReadFile(cachePath(c))
	if e != nil {
		return nil
	}
	var m metadata
	check(json.Unmarshal(expand(openBox(g.a, cacheLabel(c), b)), &m))
	if len(m.Tips) == 0 {
		return nil
	}
	// A clone's advertisement can precede installation of local plaintext
	// objects. Never advertise a cached history whose plaintext tips are gone.
	var ids, updates bytes.Buffer
	for ref, id := range m.Tips {
		fmt.Fprintln(&ids, m.IDs[id].ID)
		fmt.Fprintf(&updates, "update refs/enigma/%s %s\n", ref, id)
	}
	test := gitCmd(c.Root, "cat-file", "--batch-check=%(objecttype)")
	test.Stdin = &ids
	data, e := test.Output()
	check(e)
	if bytes.Contains(data, []byte("missing")) {
		return nil
	}
	index := gitCmd(g.wire.dir, "index-pack", "--stdin")
	index.Stdin = bytes.NewReader(m.Pack)
	check(index.Run())
	set := gitCmd(g.wire.dir, "update-ref", "--stdin")
	set.Stdin = &updates
	check(set.Run())
	for id, p := range m.IDs {
		g.record(id, p)
	}
	for hash, loc := range m.Chunks {
		g.Chunks[hash] = loc
	}
	traceCache("loaded %d commit/tag mappings", len(m.IDs))
	return m.Tips
}

// Keep cache replacement atomic and independent of remote push success.
func (g *engine) saveMetadata(c config, tips map[string]string) {
	if cacheOff(c) || len(tips) == 0 {
		return
	}
	defer func() {
		if e := recover(); e != nil {
			fmt.Fprintln(os.Stderr, "enigma: could not update metadata cache:", e)
		}
	}()
	var want bytes.Buffer
	for _, id := range tips {
		fmt.Fprintln(&want, id)
	}
	list := gitCmd(g.wire.dir, "rev-list", "--objects", "--no-object-names", "--filter=blob:none", "--stdin")
	list.Stdin = &want
	names, e := list.Output()
	check(e)
	ids := map[string]pair{}
	for _, id := range strings.Fields(string(names)) {
		if p, ok := g.Reverse[id]; ok {
			ids[id] = p
		}
	}
	pack := gitCmd(g.wire.dir, "pack-objects", "--no-reuse-delta", "--stdout")
	pack.Stdin = bytes.NewReader(names)
	data, e := pack.Output()
	check(e)
	locations := map[string]location{}
	for h, l := range g.Chunks {
		if _, ok := ids[g.Forward[l.Owner]]; ok {
			locations[h] = l
		}
	}
	b := seal(g.a, cacheLabel(c), compress(marshal(metadata{tips, ids, data, locations})))
	path := cachePath(c)
	f, e := os.CreateTemp(filepath.Dir(path), "meta-*")
	check(e)
	defer os.Remove(f.Name())
	defer f.Close()
	_, e = f.Write(b)
	check(e)
	check(f.Close())
	check(os.Rename(f.Name(), path))
	traceCache("saved %d metadata bytes for %d commits/tags", len(b), len(ids))
}

// A removed remote branch must not supply a cached commit as the basis of
// a new push. Only mappings reachable from current upstream refs are usable.
func (g *engine) prune(tips map[string]string) {
	var buf bytes.Buffer
	for _, id := range tips {
		fmt.Fprintln(&buf, id)
	}
	cmd := gitCmd(g.wire.dir, "rev-list", "--stdin")
	cmd.Stdin = &buf
	b, e := cmd.Output()
	check(e)
	clear(g.Forward)
	for _, id := range strings.Fields(string(b)) {
		p, ok := g.Reverse[id]
		require(ok, "unverified remote commit")
		g.Forward[p.ID] = id
	}
}

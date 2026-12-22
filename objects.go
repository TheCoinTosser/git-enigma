package main

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

func check(e error) {
	if e != nil {
		panic(e)
	}
}
func require(ok bool, msg string) {
	if !ok {
		panic(msg)
	}
}
func random(n int) []byte   { b := make([]byte, n); _, e := rand.Read(b); check(e); return b }
func token() string         { return hex.EncodeToString(random(16)) }
func marshal(v any) []byte  { b, e := json.Marshal(v); check(e); return b }
func unhex(s string) []byte { b, e := hex.DecodeString(s); check(e); return b }

// Go's random-nonce AEAD prepends the nonce and verifies the tag on Open.
func aead(key []byte) cipher.AEAD {
	require(len(key) == 32, "expected a 32-byte key")
	block, e := aes.NewCipher(key)
	check(e)
	a, e := cipher.NewGCMWithRandomNonce(block)
	check(e)
	return a
}
func seal(a cipher.AEAD, label string, b []byte) []byte {
	return a.Seal(nil, nil, b, []byte("enigma1/"+label))
}
func openBox(a cipher.AEAD, label string, b []byte) []byte {
	p, e := a.Open(nil, nil, b, []byte("enigma1/"+label))
	require(e == nil, "wrong key or corrupted encrypted data")
	return p
}

// Read packed and quarantined Git objects through a single batch process.
type db struct {
	dir  string
	size int
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Reader
}

func (d *db) close() {
	if d.cmd != nil {
		d.in.Close()
		d.cmd.Wait()
		d.cmd = nil
	}
}
func (d *db) get(id string, kind string) []byte {
	require(len(id) == 2*d.size, "invalid object id")
	unhex(id)
	if d.cmd == nil {
		d.cmd = gitCmd(d.dir, "cat-file", "--batch")
		var e error
		d.in, e = d.cmd.StdinPipe()
		check(e)
		r, e := d.cmd.StdoutPipe()
		check(e)
		d.out = bufio.NewReader(r)
		check(d.cmd.Start())
	}
	_, e := fmt.Fprintln(d.in, id)
	check(e)
	line, e := d.out.ReadString('\n')
	check(e)
	fields := strings.Fields(line)
	require(len(fields) == 3 && fields[0] == id && fields[1] == kind, "missing or unsupported "+kind+" "+id)
	n, e := strconv.Atoi(fields[2])
	check(e)
	b := make([]byte, n+1)
	_, e = io.ReadFull(d.out, b)
	check(e)
	require(b[n] == '\n', "invalid batch response")
	return b[:n]
}
func (d *db) put(kind string, b []byte) string {
	header := []byte(fmt.Sprintf("%s %d\x00", kind, len(b)))
	var h hash.Hash = sha1.New()
	if d.size == 32 {
		h = sha256.New()
	}
	h.Write(header)
	h.Write(b)
	id := hex.EncodeToString(h.Sum(nil))
	dir := filepath.Join(d.dir, "objects", id[:2])
	check(os.MkdirAll(dir, 0700))
	f, e := os.OpenFile(filepath.Join(dir, id[2:]), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if os.IsExist(e) {
		return id
	}
	check(e)
	defer f.Close()
	w := zlib.NewWriter(f)
	_, e = w.Write(header)
	check(e)
	_, e = w.Write(b)
	check(e)
	check(w.Close())
	check(f.Close())
	return id
}

type entry struct{ mode, name, id string }

func entries(raw []byte, size int) []entry {
	var result []entry
	for len(raw) > 0 {
		mode, rest, ok := bytes.Cut(raw, []byte(" "))
		require(ok, "invalid tree")
		name, rest, ok := bytes.Cut(rest, []byte{0})
		require(ok && len(rest) >= size, "invalid tree entry")
		result = append(result, entry{string(mode), string(name), hex.EncodeToString(rest[:size])})
		raw = rest[size:]
	}
	return result
}
func flat(files map[string]string) []byte {
	var names []string
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var b bytes.Buffer
	for _, name := range names {
		b.WriteString("100644 " + name + "\x00")
		b.Write(unhex(files[name]))
	}
	return b.Bytes()
}
func validate(name string, root bool) {
	n := strings.ToLower(strings.TrimRight(name, " ."))
	require(n != "" && n != ".git" && n != "git~1" && !strings.ContainsAny(name, "/\\:"), "unsafe Git path")
	require(!root || n != keyFile, "key file found in Git history")
}

// Metadata carries exact object bytes, including signatures and non-UTF8 paths.
// The encrypted manifest authenticates every ciphertext ID and parent link.
type manifest struct {
	ID, Kind string
	Raw      []byte
	Parents  []string
	Trees    map[string][]byte
	Files    map[string]string
}
type pair struct{ ID, Kind string }

func links(kind string, raw []byte) (string, []pair) {
	headers, _, ok := bytes.Cut(raw, []byte("\n\n"))
	require(ok, "invalid Git object")
	lines := strings.Split(string(headers), "\n")
	if kind == "tag" {
		require(len(lines) >= 2 && strings.HasPrefix(lines[0], "object ") && strings.HasPrefix(lines[1], "type "), "invalid tag")
		return "", []pair{{lines[0][7:], lines[1][5:]}}
	}
	require(kind == "commit" && strings.HasPrefix(lines[0], "tree "), "only commits and annotated tags pointing to commits are supported")
	var parents []pair
	for _, line := range lines[1:] {
		if !strings.HasPrefix(line, "parent ") {
			break
		}
		parents = append(parents, pair{line[7:], "commit"})
	}
	return lines[0][5:], parents
}
func envelope(tree string, parents []string) []byte {
	s := "tree " + tree + "\n"
	for _, p := range parents {
		s += "parent " + p + "\n"
	}
	const who = " Git Enigma <enigma@localhost> 1000000000 +0000\n"
	return []byte(s + "author" + who + "committer" + who + "\nenigma-v1\n")
}

type mapping struct {
	Forward map[string]string
	Reverse map[string]pair
	Blobs   map[string]string
}

func newMap() mapping { return mapping{map[string]string{}, map[string]pair{}, map[string]string{}} }

type engine struct {
	plain, wire db
	a           cipher.AEAD
	mapping
}

func (g *engine) walk(m *manifest, tree, prefix string, encode bool, files map[string]string) {
	require(len(prefix) < 4096, "path too long")
	raw, ok := m.Trees[tree]
	if encode {
		raw = g.plain.get(tree, "tree")
		m.Trees[tree] = raw
	} else {
		require(ok && g.plain.put("tree", raw) == tree, "tree mismatch")
	}
	for _, e := range entries(raw, g.plain.size) {
		validate(e.name, prefix == "")
		path := prefix + e.name
		switch e.mode {
		case "40000":
			g.walk(m, e.id, path+"/", encode, files)
			continue
		case "160000":
			continue
		case "100644", "100755", "120000":
		default:
			panic("invalid file mode")
		}
		// Base the reuse key on both the path and the original blob.
		digest := sha256.Sum256([]byte(e.id + path))
		name := hex.EncodeToString(digest[:])
		id := g.Blobs[name]
		if encode {
			if id == "" {
				data := g.plain.get(e.id, "blob")
				p := seal(g.a, "path", []byte(path))
				content := seal(g.a, "data/"+path, data)
				id = g.wire.put("blob", append(append([]byte("GE1\x00"), p...), content...))
				g.Blobs[name] = id
			}
			m.Files[name] = id
		} else {
			if id == "" || id != m.Files[name] {
				id = m.Files[name]
				b := g.wire.get(id, "blob")
				cut := 4 + len(path) + g.a.Overhead()
				require(len(b) >= cut && string(b[:4]) == "GE1\x00", "invalid file envelope")
				require(string(openBox(g.a, "path", b[4:cut])) == path, "filename mismatch")
				require(g.plain.put("blob", openBox(g.a, "data/"+path, b[cut:])) == e.id, "content mismatch")
				g.Blobs[name] = id
			}
		}
		files[id] = id
	}
}
func (g *engine) encrypt(p pair) string {
	if id := g.Forward[p.ID]; id != "" {
		return id
	}
	require(p.Kind == "commit" || p.Kind == "tag", "unsupported ref target")
	m := manifest{ID: p.ID, Kind: p.Kind, Raw: g.plain.get(p.ID, p.Kind), Trees: map[string][]byte{}, Files: map[string]string{}}
	tree, parents := links(p.Kind, m.Raw)
	for _, parent := range parents {
		m.Parents = append(m.Parents, g.encrypt(parent))
	}
	files := map[string]string{}
	if tree != "" {
		g.walk(&m, tree, "", true, files)
	}
	files["meta"] = g.wire.put("blob", seal(g.a, "manifest", marshal(m)))
	id := g.wire.put("commit", envelope(g.wire.put("tree", flat(files)), m.Parents))
	g.Forward[p.ID] = id
	g.Reverse[id] = p
	return id
}
func (g *engine) decrypt(id string) pair {
	if p, ok := g.Reverse[id]; ok {
		return p
	}
	raw := g.wire.get(id, "commit")
	tree, _ := links("commit", raw)
	files := map[string]string{}
	for _, e := range entries(g.wire.get(tree, "tree"), g.wire.size) {
		files[e.name] = e.id
	}
	var m manifest
	check(json.Unmarshal(openBox(g.a, "manifest", g.wire.get(files["meta"], "blob")), &m))
	require(bytes.Equal(raw, envelope(tree, m.Parents)), "encrypted commit mismatch")
	root, parents := links(m.Kind, m.Raw)
	require(len(parents) == len(m.Parents), "parent count mismatch")
	for i, p := range parents {
		require(g.decrypt(m.Parents[i]) == p, "parent mismatch")
	}
	expected := map[string]string{"meta": files["meta"]}
	if root != "" {
		g.walk(&m, root, "", false, expected)
	}
	require(g.wire.put("tree", flat(expected)) == tree, "encrypted tree mismatch")
	require(g.plain.put(m.Kind, m.Raw) == m.ID, "object mismatch")
	p := pair{m.ID, m.Kind}
	g.Reverse[id] = p
	g.Forward[p.ID] = id
	return p
}

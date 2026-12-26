package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"sync"

	fastcdc "github.com/jotfs/fastcdc-go"
	"github.com/klauspost/compress/zstd"
)

const maxChunk = 64 << 10

var encoder = sync.OnceValue(func() *zstd.Encoder {
	w, e := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1), zstd.WithEncoderLevel(zstd.SpeedFastest))
	check(e)
	return w
})
var decoder = sync.OnceValue(func() *zstd.Decoder {
	r, e := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(512<<20))
	check(e)
	return r
})

func compress(b []byte) []byte {
	z := encoder().EncodeAll(b, nil)
	if len(z) > 0 && len(z) < len(b) {
		return append([]byte{1}, z...)
	}
	return append([]byte{0}, b...)
}
func expand(b []byte) []byte {
	require(len(b) > 0, "missing compression flag")
	if b[0] == 0 {
		return b[1:]
	}
	require(b[0] == 1, "unknown compression flag")
	data, e := decoder().DecodeAll(b[1:], nil)
	check(e)
	return data
}

// fastcdc-go v0.2.0 touches its global gear table even with a zero seed.
// Serialize its use, including Next, across concurrent proxy sessions.
var gear sync.Mutex

func split(data []byte, fn func(int, []byte)) {
	if len(data) <= 4096 {
		if len(data) > 0 {
			fn(0, data)
		}
		return
	}
	gear.Lock()
	defer gear.Unlock()
	r, e := fastcdc.NewChunker(bytes.NewReader(data), fastcdc.Options{MinSize: 4096, AverageSize: 16384, MaxSize: maxChunk})
	check(e)
	for {
		c, e := r.Next()
		if e == io.EOF {
			return
		}
		check(e)
		fn(c.Offset, c.Data)
	}
}

// A piece either introduces an encrypted Git blob or copies bytes from a
// verified plaintext blob in the first parent. No plaintext ID goes on the
// wire outside the authenticated, encrypted manifest.
type piece struct {
	Wire   string `json:"w,omitempty"`
	Source string `json:"s,omitempty"`
	Offset int    `json:"o,omitempty"`
	Size   int    `json:"n,omitempty"`
}
type location struct {
	Owner, Blob  string
	Offset, Size int
}
type recipe struct {
	Base  string  `json:"b,omitempty"`
	Parts []piece `json:"p"`
}
type delta struct {
	ID, Kind string
	Raw      []byte
	Parents  []string
	Trees    map[string][]byte
	Recipes  map[string]recipe
}

func fingerprint(data []byte) string { h := sha256.Sum256(data); return hex.EncodeToString(h[:]) }

// Cross-file matches must have a source reachable from this revision.
// In particular, a branch may be deleted without breaking other branches.
func (g *engine) beginRevision(parents []pair) {
	if len(parents) == 1 && parents[0].ID == g.last && g.ancestors != nil {
		return
	}
	g.ancestors = map[string]bool{}
	if len(parents) == 0 || len(g.Chunks) == 0 {
		return
	}
	args := []string{"rev-list"}
	for _, p := range parents {
		args = append(args, p.ID)
	}
	for _, id := range strings.Fields(git(g.plain.dir, args...)) {
		g.ancestors[id] = true
	}
}
func (r *recipe) copyPart(p piece) {
	if n := len(r.Parts); n > 0 {
		prev := &r.Parts[n-1]
		if prev.Wire == "" && prev.Source == p.Source && prev.Offset+prev.Size == p.Offset {
			prev.Size += p.Size
			return
		}
	}
	r.Parts = append(r.Parts, p)
}
func (g *engine) recipe(owner, id, base string, files, added map[string]string) recipe {
	var r recipe
	old := map[string]piece{}
	if base != "" {
		split(g.plain.get(base, "blob"), func(off int, b []byte) { old[fingerprint(b)] = piece{Offset: off, Size: len(b)} })
	}
	split(g.plain.get(id, "blob"), func(off int, b []byte) {
		if g.progress != nil {
			g.progress()
		}
		hash := fingerprint(b)
		if part, ok := old[hash]; ok {
			r.Base = base
			r.copyPart(part)
			return
		}
		if loc, ok := g.Chunks[hash]; ok && g.ancestors[loc.Owner] {
			r.copyPart(piece{Source: loc.Blob, Offset: loc.Offset, Size: loc.Size})
			return
		}
		wire := added[hash]
		if wire == "" {
			wire = g.wire.put("blob", seal(g.a, "chunk", compress(b)))
			added[hash] = wire
			g.Chunks[hash] = location{owner, id, off, len(b)}
		}
		files[wire] = wire
		r.Parts = append(r.Parts, piece{Wire: wire})
	})
	return r
}
func (g *engine) restore(owner, id string, r recipe, files map[string]string) {
	var base []byte
	if r.Base != "" {
		base = g.plain.get(r.Base, "blob")
	}
	var data bytes.Buffer
	var last string
	var source []byte
	for _, p := range r.Parts {
		if p.Wire != "" {
			files[p.Wire] = p.Wire
			b := expand(openBox(g.a, "chunk", g.wire.get(p.Wire, "blob")))
			require(len(b) > 0 && len(b) <= maxChunk, "bad chunk length")
			g.Chunks[fingerprint(b)] = location{owner, id, data.Len(), len(b)}
			data.Write(b)
		} else {
			from := base
			if p.Source != "" {
				if p.Source != last {
					last = p.Source
					source = g.plain.get(last, "blob")
				}
				from = source
			}
			require(p.Size > 0 && p.Offset >= 0 && p.Offset <= len(from)-p.Size, "invalid copy range")
			data.Write(from[p.Offset : p.Offset+p.Size])
		}
	}
	require(g.plain.put("blob", data.Bytes()) == id, "reconstructed file mismatch")
}
func fileMode(mode string) bool { return mode == "100644" || mode == "100755" || mode == "120000" }

// Descend only into changed directories. Tree bytes hold exact path names,
// modes and Git IDs. Every omitted subtree is inherited from the first parent.
func (g *engine) diffTree(d *delta, tree, previous, prefix string, files, added map[string]string, writing bool) {
	if tree == previous {
		return
	}
	require(len(prefix) < 4096, "path too long")
	old := map[string]entry{}
	if previous != "" {
		for _, e := range entries(g.plain.get(previous, "tree"), g.plain.size) {
			old[e.name] = e
		}
	}
	raw, seen := d.Trees[tree]
	if writing {
		if !seen {
			raw = g.plain.get(tree, "tree")
			d.Trees[tree] = raw
		}
	} else {
		require(seen && g.plain.put("tree", raw) == tree, "tree mismatch")
	}
	for _, e := range entries(raw, g.plain.size) {
		validate(e.name, prefix == "")
		prior := old[e.name]
		switch {
		case e.mode == "40000":
			if prior.mode != "40000" {
				prior.id = ""
			}
			g.diffTree(d, e.id, prior.id, prefix+e.name+"/", files, added, writing)
		case e.mode == "160000":
			continue
		case fileMode(e.mode):
			if !fileMode(prior.mode) {
				prior.id = ""
			}
			if prior.id == e.id {
				continue
			}
			r, ok := d.Recipes[e.id]
			if writing {
				if !ok {
					d.Recipes[e.id] = g.recipe(d.ID, e.id, prior.id, files, added)
				}
			} else {
				require(ok, "missing file recipe")
				g.restore(d.ID, e.id, r, files)
			}
		default:
			panic("invalid file mode")
		}
	}
}
func (g *engine) parentTree(parents []pair) string {
	if len(parents) == 0 {
		return ""
	}
	root, _ := links("commit", g.plain.get(parents[0].ID, "commit"))
	return root
}
func (g *engine) encrypt(p pair) string {
	if id := g.Forward[p.ID]; id != "" {
		return id
	}
	require(p.Kind == "commit" || p.Kind == "tag", "unsupported ref target")
	d := delta{ID: p.ID, Kind: p.Kind, Raw: g.plain.get(p.ID, p.Kind), Trees: map[string][]byte{}, Recipes: map[string]recipe{}}
	root, parents := links(p.Kind, d.Raw)
	for _, parent := range parents {
		d.Parents = append(d.Parents, g.encrypt(parent))
	}
	files := map[string]string{}
	if root != "" {
		g.beginRevision(parents)
		g.diffTree(&d, root, g.parentTree(parents), "", files, map[string]string{}, true)
		g.last = d.ID
		g.ancestors[d.ID] = true
	}
	files["meta"] = g.wire.put("blob", seal(g.a, "manifest", compress(marshal(d))))
	tree := flat(files)
	raw := envelope(g.wire.put("tree", tree), d.Parents)
	id := g.wire.put("commit", raw)
	g.record(id, p)
	return id
}

func (g *engine) decrypt(id string) pair {
	if p, ok := g.Reverse[id]; ok {
		return p
	}
	raw := g.wire.get(id, "commit")
	require(bytes.HasSuffix(raw, []byte("\n\nenigma\n")), "expected encrypted history; for a plaintext remote review git enigma migrate NAME --dry-run")
	tree, wireParents := links("commit", raw)
	// Resolve parents first to avoid holding the whole history of manifests in memory.
	for _, parent := range wireParents {
		g.decrypt(parent.ID)
	}
	var meta string
	for _, e := range entries(g.wire.get(tree, "tree"), g.wire.size) {
		if e.name == "meta" {
			meta = e.id
			break
		}
	}
	require(meta != "", "missing encrypted manifest")
	var d delta
	check(json.Unmarshal(expand(openBox(g.a, "manifest", g.wire.get(meta, "blob"))), &d))
	require(bytes.Equal(raw, envelope(tree, d.Parents)), "encrypted commit mismatch")
	root, parents := links(d.Kind, d.Raw)
	require(len(parents) == len(d.Parents), "parent count mismatch")
	for i, p := range parents {
		require(g.Reverse[d.Parents[i]] == p, "parent mismatch")
	}
	files := map[string]string{"meta": meta}
	if root != "" {
		g.diffTree(&d, root, g.parentTree(parents), "", files, nil, false)
	}
	require(g.wire.put("tree", flat(files)) == tree, "encrypted tree mismatch")
	require(g.plain.put(d.Kind, d.Raw) == d.ID, "object mismatch")
	obj := pair{d.ID, d.Kind}
	g.record(id, obj)
	return obj
}

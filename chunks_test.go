package main

import (
	"bytes"
	"math/rand"
	"testing"
)

func TestCDC(t *testing.T) {
	data := make([]byte, 1<<20)
	_, e := rand.New(rand.NewSource(4)).Read(data)
	check(e)
	known := map[string]bool{}
	split(data, func(_ int, b []byte) { known[fingerprint(b)] = true })
	fresh := 0
	split(append([]byte("single insertion"), data...), func(_ int, b []byte) {
		if len(b) > maxChunk {
			t.Fatal("chunk too large")
		}
		if !known[fingerprint(b)] {
			fresh += len(b)
		}
	})
	if fresh > len(data)/4 {
		t.Fatalf("CDC did not resynchronize: %d new bytes", fresh)
	}
	text := bytes.Repeat([]byte("abcdefghijklmnop"), 4096)
	if len(compress(text)) >= len(text)/10 {
		t.Fatal("expected Zstandard compression")
	}
	for _, b := range [][]byte{nil, text, data[:maxChunk]} {
		if !bytes.Equal(b, expand(compress(b))) {
			t.Fatal("compression round trip")
		}
	}
}

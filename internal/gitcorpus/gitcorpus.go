// Package gitcorpus builds corpora of small objects shaped like the ones a git
// pack holds (trees, commits, small blobs), for benchmarks of the decoders on
// many short streams. The synthetic corpus is deterministic; FromRepo reads the
// objects of a real repository.
package gitcorpus

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"math/rand/v2"
	"os/exec"
	"strconv"
)

var words = []string{
	"main", "util", "reader", "writer", "decode", "encode", "table", "huffman",
	"stream", "buffer", "index", "pack", "object", "tree", "commit", "blob",
	"test", "bench", "doc", "README", "LICENSE", "go.mod", "go.sum", "internal",
	"cmd", "testdata", "fuzz", "corpus", "config", "server", "client", "http",
}

func name(r *rand.Rand) string {
	n := words[r.IntN(len(words))]
	switch r.IntN(4) {
	case 0:
		return n + ".go"
	case 1:
		return n + "_" + words[r.IntN(len(words))] + ".go"
	case 2:
		return n + strconv.Itoa(r.IntN(100))
	}
	return n
}

func oid(r *rand.Rand, b []byte) []byte {
	var h [20]byte
	for i := range h {
		h[i] = byte(r.Uint32())
	}
	return append(b, h[:]...)
}

func hexOID(r *rand.Rand) string {
	var h [20]byte
	for i := range h {
		h[i] = byte(r.Uint32())
	}
	return hex.EncodeToString(h[:])
}

// Tree is the body of a tree object of n entries.
func Tree(r *rand.Rand, n int) []byte {
	var b []byte
	for range n {
		mode := "100644"
		if r.IntN(5) == 0 {
			mode = "40000"
		}
		b = append(b, mode...)
		b = append(b, ' ')
		b = append(b, name(r)...)
		b = append(b, 0)
		b = oid(r, b)
	}
	return b
}

// Commit is the body of a commit object.
func Commit(r *rand.Rand) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "tree %s\n", hexOID(r))
	for range 1 + r.IntN(2) {
		fmt.Fprintf(&b, "parent %s\n", hexOID(r))
	}
	ts := 1700000000 + r.IntN(1e8)
	fmt.Fprintf(&b, "author A. Developer <dev@example.org> %d +0100\n", ts)
	fmt.Fprintf(&b, "committer A. Developer <dev@example.org> %d +0100\n\n", ts+r.IntN(1000))
	fmt.Fprintf(&b, "%s: %s the %s %s\n", words[r.IntN(len(words))], words[r.IntN(len(words))],
		words[r.IntN(len(words))], words[r.IntN(len(words))])
	for range r.IntN(6) {
		b.WriteString("\n")
		for range 3 + r.IntN(10) {
			b.WriteString(words[r.IntN(len(words))])
			b.WriteByte(' ')
		}
		b.WriteString("\n")
	}
	return b.Bytes()
}

// Blob is a small source-like blob of about n bytes.
func Blob(r *rand.Rand, n int) []byte {
	var b bytes.Buffer
	for b.Len() < n {
		indent := r.IntN(3)
		for range indent {
			b.WriteByte('\t')
		}
		switch r.IntN(4) {
		case 0:
			fmt.Fprintf(&b, "func (z *%s) %s(p []byte) (int, error) {\n", words[r.IntN(len(words))], words[r.IntN(len(words))])
		case 1:
			fmt.Fprintf(&b, "if err := %s.%s(); err != nil {\n", words[r.IntN(len(words))], words[r.IntN(len(words))])
		case 2:
			fmt.Fprintf(&b, "%s := %s[%d:]\n", words[r.IntN(len(words))], words[r.IntN(len(words))], r.IntN(4096))
		default:
			b.WriteString("}\n")
		}
	}
	return b.Bytes()
}

// Synthetic returns n objects in the proportions of a small source repository:
// mostly trees, then commits, then small blobs, from tens of bytes to a few KiB.
func Synthetic(seed uint64, n int) [][]byte {
	r := rand.New(rand.NewPCG(seed, 0x9e3779b97f4a7c15))
	objs := make([][]byte, 0, n)
	for range n {
		switch k := r.IntN(10); {
		case k < 5:
			objs = append(objs, Tree(r, 1+r.IntN(40)))
		case k < 8:
			objs = append(objs, Commit(r))
		default:
			objs = append(objs, Blob(r, 30+r.IntN(4000)))
		}
	}
	return objs
}

// FromRepo returns the bodies of every object of the git repository at dir
// (git cat-file --batch-all-objects), skipping those larger than maxSize.
func FromRepo(dir string, maxSize int) ([][]byte, error) {
	out, err := exec.Command(gitBin, "-C", dir, "cat-file", "--batch-all-objects", "--batch").Output()
	if err != nil {
		return nil, fmt.Errorf("gitcorpus: %s: %w", dir, err)
	}
	return parseBatch(bytes.NewReader(out), maxSize)
}

// gitBin is the git program FromRepo runs; a test points it elsewhere.
var gitBin = "git"

// parseBatch reads the output of git cat-file --batch: per object a header
// "<oid> <type> <size>\n", then size bytes and a newline. It keeps the bodies
// of at most maxSize bytes.
func parseBatch(r io.Reader, maxSize int) ([][]byte, error) {
	br := bufio.NewReader(r)
	var objs [][]byte
	for {
		line, err := br.ReadBytes('\n')
		if err == io.EOF && len(line) == 0 {
			return objs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("gitcorpus: header %q: %w", line, err)
		}
		f := bytes.Fields(line)
		if len(f) != 3 {
			return nil, fmt.Errorf("gitcorpus: unexpected header %q", line)
		}
		size, err := strconv.Atoi(string(f[2]))
		if err != nil || size < 0 {
			return nil, fmt.Errorf("gitcorpus: header %q: bad size", line)
		}
		// Read what is there rather than allocate what the header claims.
		body, err := io.ReadAll(io.LimitReader(br, int64(size)+1))
		if err != nil {
			return nil, err
		}
		if len(body) != size+1 || body[size] != '\n' {
			return nil, fmt.Errorf("gitcorpus: object %s: %d of %d bytes and a newline", f[0], len(body), size)
		}
		if size <= maxSize {
			objs = append(objs, body[:size])
		}
	}
}

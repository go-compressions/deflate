package zlib

import (
	"bytes"
	"io"
	"math"
	"runtime"
	"slices"
	"testing"

	"github.com/go-compressions/deflate"
	"github.com/go-compressions/deflate/internal/gitcorpus"
)

// TestReaderFootprint holds ReaderFootprint to the heap a sized reader keeps.
func TestReaderFootprint(t *testing.T) {
	data := bytes.Repeat([]byte("footprint of a sized zlib reader. "), 20000)
	z := compress(t, data, nil, 6)
	scratch := make([]byte, 4096)
	const n = 128
	for _, chunk := range []int{deflate.MinOutChunk, 32 << 10, deflate.DefaultOutChunk} {
		srcs := make([]*bytes.Reader, n)
		for i := range srcs {
			srcs[i] = bytes.NewReader(z)
		}
		// The median of five measures: a single one also counts whatever else
		// the process allocated or freed meanwhile.
		var measures [5]int
		for m := range measures {
			keep := make([]io.ReadCloser, n)
			var before, after runtime.MemStats
			runtime.GC()
			runtime.GC()
			runtime.ReadMemStats(&before)
			for i := range keep {
				srcs[i].Reset(z)
				r, err := NewReaderSize(srcs[i], chunk)
				if err != nil {
					t.Fatal(err)
				}
				for err == nil {
					_, err = r.Read(scratch)
				}
				if err != io.EOF {
					t.Fatal(err)
				}
				keep[i] = r
			}
			runtime.GC()
			runtime.GC()
			runtime.ReadMemStats(&after)
			runtime.KeepAlive(keep)
			runtime.KeepAlive(srcs)
			measures[m] = int(int64(after.HeapAlloc)-int64(before.HeapAlloc)) / n
		}
		slices.Sort(measures[:])
		got := measures[len(measures)/2]
		want := ReaderFootprint(chunk)
		t.Logf("chunk %d: footprint %d, measured %d", chunk, want, got)
		if got < want-128 || got > want+128 {
			t.Errorf("chunk %d: a reader holds %d bytes, ReaderFootprint says %d", chunk, got, want)
		}
	}
}

func TestNewReaderSize(t *testing.T) {
	objs := gitcorpus.Synthetic(3, 50)
	objs = append(objs, bytes.Repeat([]byte("large object "), 100000))
	for _, chunk := range []int{math.MinInt, 0, 32 << 10, math.MaxInt} {
		r, err := NewReaderSize(bytes.NewReader(compress(t, nil, nil, 6)), chunk)
		if err != nil {
			t.Fatal(err)
		}
		if got := r.(*reader).chunk; got < deflate.MinOutChunk {
			t.Fatalf("chunk %d kept as %d", chunk, got)
		}
		for _, o := range objs {
			if err := r.(Resetter).Reset(bytes.NewReader(compress(t, o, nil, 6)), nil); err != nil {
				t.Fatal(err)
			}
			if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, o) {
				t.Fatalf("chunk %d: err=%v, %d bytes, want %d", chunk, err, len(got), len(o))
			}
		}
	}
	if r, err := NewReaderSize(bytes.NewReader([]byte{1, 2}), 0); r != nil || err != ErrHeader {
		t.Fatalf("bad header: %v, %v", r, err)
	}
}

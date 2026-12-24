package deflate

import (
	"bufio"
	"bytes"
	stdflate "compress/flate"
	"errors"
	"io"
	"math"
	"runtime"
	"slices"
	"testing"
	"testing/iotest"
)

func TestSizedShape(t *testing.T) {
	for _, c := range []struct{ ask, chunk, in, total int }{
		{math.MinInt, MinOutChunk, MinOutChunk, 40 << 10},
		{-1, MinOutChunk, MinOutChunk, 40 << 10},
		{0, MinOutChunk, MinOutChunk, 40 << 10},
		{MinOutChunk - 1, MinOutChunk, MinOutChunk, 40 << 10},
		{MinOutChunk + 1, MinOutChunk + 1, MinOutChunk + 1, 48 << 10},
		{32 << 10, 32 << 10, 16 << 10, 80 << 10},
		{DefaultOutChunk, DefaultOutChunk, 16 << 10, 304 << 10},
		{DefaultOutChunk + 1, DefaultOutChunk, 16 << 10, 304 << 10},
		{math.MaxInt, DefaultOutChunk, 16 << 10, 304 << 10},
	} {
		chunk, in, total := sizedShape(c.ask)
		if chunk != c.chunk || in != c.in || total != c.total {
			t.Errorf("sizedShape(%d) = %d, %d, %d, want %d, %d, %d", c.ask, chunk, in, total, c.chunk, c.in, c.total)
		}
		r := NewReaderSize(bytes.NewReader(nil), c.ask).(*decompressor)
		if len(r.st.bufs.in) != c.in || cap(r.st.bufs.in) != c.in ||
			len(r.st.bufs.out) != windowSize+c.chunk || cap(r.st.bufs.out) != windowSize+c.chunk {
			t.Errorf("NewReaderSize(%d): in %d, out %d", c.ask, len(r.st.bufs.in), len(r.st.bufs.out))
		}
	}
}

// TestPoolMissIsOneAllocation: the buffers of NewReader cost one allocation
// when the pool is empty, as before they were sliced.
func TestPoolMissIsOneAllocation(t *testing.T) {
	var b *streamBufs
	if n := testing.AllocsPerRun(5, func() { b = streamPool.New().(*streamBufs) }); n != 1 {
		t.Errorf("%v allocations", n)
	}
	if len(b.in) != streamInSize || len(b.out) != streamOutSize {
		t.Errorf("in %d, out %d", len(b.in), len(b.out))
	}
}

// retained is the heap held by each of the values mk returns. It is the median
// of five measures: a single one also counts whatever else the process
// allocated or freed meanwhile (169 bytes a value, once, on a loaded host).
// mk is called again for the same i in each measure.
func retained(mk func(i int) any) int {
	var got [5]int
	for i := range got {
		got[i] = retainedOnce(mk)
	}
	slices.Sort(got[:])
	return got[len(got)/2]
}

func retainedOnce(mk func(i int) any) int {
	const n = 128
	keep := make([]any, n)
	var before, after runtime.MemStats
	// Twice: a sync.Pool survives one collection.
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&before)
	for i := range keep {
		keep[i] = mk(i)
	}
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(keep)
	return int(int64(after.HeapAlloc)-int64(before.HeapAlloc)) / n
}

// TestReaderFootprint measures what a sized reader holds after decoding a
// stream larger than its buffers, and holds ReaderFootprint to it.
func TestReaderFootprint(t *testing.T) {
	data := bytes.Repeat(corpus()["mixed"], 4)
	data = data[:min(len(data), 600<<10)]
	z := compressStd(t, data, 6, 0)
	scratch := make([]byte, 4096)
	for _, chunk := range []int{MinOutChunk, 10000, 32 << 10, 64 << 10, DefaultOutChunk} {
		srcs := make([]*bytes.Reader, 128)
		for i := range srcs {
			srcs[i] = bytes.NewReader(z)
		}
		got := retained(func(i int) any {
			srcs[i].Reset(z)
			r := NewReaderSize(srcs[i], chunk)
			// The source is allocated outside the measure; so is the
			// buffer read into.
			for {
				if _, err := r.Read(scratch); err != nil {
					if err != io.EOF {
						t.Fatal(err)
					}
					return r
				}
			}
		})
		want := ReaderFootprint(chunk)
		t.Logf("chunk %d: footprint %d, measured %d", chunk, want, got)
		if got < want-128 || got > want+128 {
			t.Errorf("chunk %d: a reader holds %d bytes, ReaderFootprint says %d", chunk, got, want)
		}
	}
	if f := ReaderFootprint(32 << 10); f > 100<<10 {
		t.Errorf("ReaderFootprint(32 KiB) = %d, over 100 KiB", f)
	}
	// For the record: a default reader in the middle of a stream.
	srcs := make([]*bytes.Reader, 128)
	for i := range srcs {
		srcs[i] = bytes.NewReader(z)
	}
	t.Logf("NewReader, mid-stream: %d", retained(func(i int) any {
		srcs[i].Reset(z)
		r := NewReader(srcs[i])
		if _, err := r.Read(scratch); err != nil {
			t.Fatal(err)
		}
		return r
	}))
}

// TestReaderSizeKeepsItsBuffers: a sized reader's buffers stay with it past
// the end of a stream, a failure and Close. Returned to the pool, they would
// leave the reader to decode through buffers of another size, and hand
// NewReader a chunk smaller than its own.
func TestReaderSizeKeepsItsBuffers(t *testing.T) {
	z := compressStd(t, bytes.Repeat([]byte("abcdefghij"), 10000), 6, 0)
	r := NewReaderSize(bytes.NewReader(z), MinOutChunk).(*decompressor)
	own := r.st.bufs
	check := func(when string) {
		t.Helper()
		if r.st.bufs != own || len(own.out) != windowSize+MinOutChunk {
			t.Fatalf("after %s the reader no longer holds its own buffers", when)
		}
	}
	for _, c := range []struct {
		name string
		z    []byte
		err  error
	}{{"the end of a stream", z, nil}, {"a failure", []byte{0x07}, ErrHeader}, {"a second stream", z, nil}} {
		if err := r.Reset(bytes.NewReader(c.z), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(r); err != c.err {
			t.Fatalf("%s: %v", c.name, err)
		}
		check(c.name)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	check("Close")
}

// TestReaderSizeEqualsReader: a sized reader gives the bytes and the error
// NewReader gives, over every kind of source, reused through Reset.
func TestReaderSizeEqualsReader(t *testing.T) {
	c := corpus()
	var large []byte
	for _, k := range []string{"text", "mixed", "skewed", "random", "text", "abcdef"} {
		large = append(large, c[k]...)
	}
	inputs := [][]byte{nil, []byte("a"), c["abcdef"], c["random"], large}
	for _, chunk := range []int{MinOutChunk, 32 << 10} {
		r := NewReaderSize(bytes.NewReader(nil), chunk)
		for _, data := range inputs {
			for _, level := range []int{stdflate.NoCompression, stdflate.BestSpeed, stdflate.BestCompression} {
				z := compressStd(t, data, level, 0)
				for name, mk := range sources(z) {
					if testing.Short() && len(data) > 1<<16 && name != "bytes.Reader" {
						continue
					}
					if err := r.(Resetter).Reset(mk(), nil); err != nil {
						t.Fatal(err)
					}
					got, err := readAllSizes(r, randomSize(1, 70000))
					if err != nil || !bytes.Equal(got, data) {
						t.Fatalf("chunk %d level %d source %s: err=%v, %d bytes, want %d",
							chunk, level, name, err, len(got), len(data))
					}
					if n, err := r.Read(make([]byte, 8)); n != 0 || err != io.EOF {
						t.Fatalf("after the end: %d, %v", n, err)
					}
				}
			}
		}
		if err := r.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		// Usable again after Close and a failure.
		for _, z := range [][]byte{{0x07}, compressStd(t, large, 6, 0)} {
			if err := r.(Resetter).Reset(iotest.HalfReader(bytes.NewReader(z)), nil); err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(r)
			if len(z) == 1 && err != ErrHeader || len(z) > 1 && (err != nil || !bytes.Equal(got, large)) {
				t.Fatalf("reuse: err=%v, %d bytes", err, len(got))
			}
		}
	}
}

func TestReaderSizeDictionary(t *testing.T) {
	dict := []byte("the quick brown fox jumps over the lazy dog")
	data := bytes.Repeat(dict, 500)
	var buf bytes.Buffer
	w, _ := stdflate.NewWriterDict(&buf, 9, dict)
	_, _ = w.Write(data)
	_ = w.Close()
	r := NewReaderSize(bytes.NewReader(nil), MinOutChunk)
	if err := r.(Resetter).Reset(bytes.NewReader(buf.Bytes()), dict); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("err=%v, %d bytes", err, len(got))
	}
}

// TestReaderSizeExactReads: a source that lends its buffer, or that can seek
// back, is left on the byte after the stream.
func TestReaderSizeExactReads(t *testing.T) {
	const trailer = "TRAILER"
	for _, size := range []int{0, 1, 100, 5000, 200000} {
		data := bytes.Repeat([]byte("abcdefghij"), size/10+1)[:size]
		for _, level := range []int{stdflate.NoCompression, 6} {
			z := append(compressStd(t, data, level, 0), trailer...)
			for name, src := range map[string]io.Reader{
				"bytes.Reader": bytes.NewReader(z),
				"bufio":        bufio.NewReader(bytes.NewReader(z)),
				"bufio1024":    bufio.NewReaderSize(bytes.NewReader(z), 1024),
				"bufio64K":     bufio.NewReaderSize(bytes.NewReader(z), 1<<16),
				"bufio16":      bufio.NewReaderSize(bytes.NewReader(z), 16),
			} {
				got, err := io.ReadAll(NewReaderSize(src, MinOutChunk))
				if err != nil || !bytes.Equal(got, data) {
					t.Fatalf("size %d, %s: err=%v, %d bytes", size, name, err, len(got))
				}
				if rest, err := io.ReadAll(src); err != nil || string(rest) != trailer {
					t.Fatalf("size %d, %s: left %d bytes, err=%v", size, name, len(rest), err)
				}
			}
		}
	}
}

func TestReaderSizeResetAllocatesNothing(t *testing.T) {
	data := bytes.Repeat([]byte("abcdefghij 0123456789 "), 10000)
	z := compressStd(t, data, 6, 0)
	src := bytes.NewReader(z)
	br := bufio.NewReader(src)
	r := NewReaderSize(br, 32<<10)
	out := make([]byte, 4096)
	if n := testing.AllocsPerRun(20, func() {
		src.Reset(z)
		br.Reset(src)
		_ = r.(Resetter).Reset(br, nil)
		for {
			if _, err := r.Read(out); err != nil {
				if err != io.EOF {
					t.Fatal(err)
				}
				return
			}
		}
	}); n != 0 {
		t.Errorf("Reset and decode: %v allocations", n)
	}
}

// FuzzNewReaderSize holds a sized reader, whatever its size and source, to
// NewReader over the same source, and every failure of a stream held in memory
// to ErrCorrupt or io.ErrUnexpectedEOF.
func FuzzNewReaderSize(f *testing.F) {
	for i, s := range fastSeeds(f) {
		f.Add(s, []int{0, 5000, 32 << 10, -1}[i%4], uint8(i))
	}
	f.Fuzz(func(t *testing.T, src []byte, chunk int, mode uint8) {
		source := func() io.Reader {
			switch mode % 4 {
			case 0:
				return bytes.NewReader(src)
			case 1:
				return iotest.OneByteReader(plainReader{bytes.NewReader(src)})
			case 2:
				return bufio.NewReaderSize(bytes.NewReader(src), 1024+int(mode))
			default:
				return &bare{data: src}
			}
		}
		const ceiling = 1 << 20
		read := func(r io.Reader) ([]byte, error) {
			return io.ReadAll(io.LimitReader(r, ceiling))
		}
		want, werr := read(NewReader(source()))
		got, err := read(NewReaderSize(source(), chunk))
		if err != werr || !bytes.Equal(got, want) {
			t.Fatalf("sized: err=%v, %d bytes; NewReader: err=%v, %d bytes", err, len(got), werr, len(want))
		}
		if err != nil && err != io.ErrUnexpectedEOF && !errors.Is(err, ErrCorrupt) {
			t.Fatalf("unclassified error %v", err)
		}
	})
}

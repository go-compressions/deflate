package deflate

import (
	"bufio"
	"bytes"
	cflate "compress/flate"
	"errors"
	"io"
	"os"
	"runtime/debug"
	"testing"
	"testing/iotest"

	"github.com/go-compressions/deflate/internal/gitcorpus"
)

// streamOf is the table decoder behind r, nil when r reads a byte at a time.
func streamOf(r io.Reader) *streamReader {
	z := r.(*decompressor)
	if z.slow {
		return nil
	}
	return &z.st
}

func flateCompress(t testing.TB, b, dict []byte, level int) []byte {
	var buf bytes.Buffer
	w, err := cflate.NewWriterDict(&buf, level, dict)
	if err != nil {
		t.Fatal(err)
	}
	w.Write(b)
	w.Close()
	return buf.Bytes()
}

// smallStreams is the synthetic git corpus, compressed one stream per object
// at the default level, and the streams laid end to end as in a pack.
func smallStreams(t testing.TB, n int) (objs, streams [][]byte, pack []byte) {
	objs = gitcorpus.Synthetic(1, n)
	if dir := os.Getenv("DEFLATE_GITREPO"); dir != "" {
		var err error
		if objs, err = gitcorpus.FromRepo(dir, 1<<20); err != nil {
			t.Fatal(err)
		}
	}
	for _, o := range objs {
		s := flateCompress(t, o, nil, cflate.DefaultCompression)
		streams = append(streams, s)
		pack = append(pack, s...)
		pack = append(pack, 0xde, 0xad, 0xbe, 0xef) // what follows a stream: a trailer
	}
	return objs, streams, pack
}

// TestResetDecodesConsecutiveStreams decodes a pack of streams with one reader
// reset for each, over every kind of source, and checks that the reader stops
// exactly at the end of each stream on the sources it reads exactly.
func TestResetDecodesConsecutiveStreams(t *testing.T) {
	objs, streams, pack := smallStreams(t, 300)
	sources := map[string]func([]byte) io.Reader{
		"bufio":    func(b []byte) io.Reader { return bufio.NewReaderSize(bytes.NewReader(b), 4096) },
		"bytes":    func(b []byte) io.Reader { return bytes.NewReader(b) },
		"bytebyte": func(b []byte) io.Reader { return bareBytes{bytes.NewReader(b)} },
	}
	for name, mk := range sources {
		t.Run(name, func(t *testing.T) {
			src := mk(pack)
			var z io.ReadCloser
			for i, o := range objs {
				if z == nil {
					z = NewReader(src)
				} else if err := z.(Resetter).Reset(src, nil); err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(z)
				if err != nil {
					t.Fatalf("object %d: %v", i, err)
				}
				if !bytes.Equal(got, o) {
					t.Fatalf("object %d: got %d bytes, want %d", i, len(got), len(o))
				}
				var tr [4]byte
				if _, err := io.ReadFull(src, tr[:]); err != nil || tr != [4]byte{0xde, 0xad, 0xbe, 0xef} {
					t.Fatalf("object %d (%d-byte stream): trailer %x, %v", i, len(streams[i]), tr, err)
				}
			}
		})
	}
	t.Run("oneshot", func(t *testing.T) {
		z := NewReader(bytes.NewReader(nil))
		for i, o := range objs {
			z.(Resetter).Reset(iotest.HalfReader(bytes.NewReader(streams[i])), nil)
			got, err := io.ReadAll(z)
			if err != nil || !bytes.Equal(got, o) {
				t.Fatalf("object %d: %v", i, err)
			}
		}
	})
}

// TestSmallBufioIsReadExactly: a *bufio.Reader of any size is read up to the
// end of the stream and no further, the way compress/flate reads it, so what
// follows (a zlib trailer, the next pack entry) is still there. Below
// minPeekBuffer that takes the byte-at-a-time decoder; at minPeekBuffer the
// table decoder must never find the buffer too small, even for the largest
// dynamic headers, which random data with many distinct matches produces.
func TestSmallBufioIsReadExactly(t *testing.T) {
	objs, streams, _ := smallStreams(t, 200)
	rng := uint64(1)
	for _, n := range []int{300, 5000, 70000} {
		b := make([]byte, n)
		for i := range b {
			rng = rng*6364136223846793005 + 1442695040888963407
			b[i] = byte(rng >> 56)
			if i > 100 && rng&3 == 0 {
				b[i] = b[i-1-int(rng>>40)%min(i, 30000)]
			}
		}
		for _, lvl := range []int{cflate.BestSpeed, cflate.BestCompression, cflate.HuffmanOnly} {
			objs = append(objs, b)
			streams = append(streams, flateCompress(t, b, nil, lvl))
		}
	}
	// The largest Peek the table decoder asks for must stay below
	// minPeekBuffer with room to spare.
	maxPeek := 0
	for i := range objs {
		// One byte per Read: the buffer holds only what was asked for.
		src := &peekMeter{Reader: bufio.NewReaderSize(iotest.OneByteReader(bytes.NewReader(streams[i])), 64<<10)}
		io.Copy(io.Discard, NewReader(src))
		maxPeek = max(maxPeek, src.max)
	}
	t.Logf("largest Peek: %d bytes", maxPeek)
	if maxPeek > 600 {
		t.Fatalf("the decoder asked for a %d-byte Peek, more than a dynamic header", maxPeek)
	}
	for _, size := range []int{16, 64, 127, minPeekBuffer - 1, minPeekBuffer, 4096} {
		for i, o := range objs {
			src := bufio.NewReaderSize(bytes.NewReader(append(bytes.Clone(streams[i]), 1, 2, 3, 4)), size)
			got, err := io.ReadAll(NewReader(src))
			if err != nil || !bytes.Equal(got, o) {
				t.Fatalf("bufio %d, stream %d: %d bytes of %d, %v", size, i, len(got), len(o), err)
			}
			var tr [4]byte
			if _, err := io.ReadFull(src, tr[:]); err != nil || tr != [4]byte{1, 2, 3, 4} {
				t.Fatalf("bufio %d, stream %d: read past the stream: %x, %v", size, i, tr, err)
			}
		}
	}
	// A lending source that hides its size stays on the table decoder. When
	// its buffer cannot hold the bytes kept, the decoder takes them and reads
	// the source normally: the output is still right.
	full := 0
	for i, o := range objs {
		src := &sizelessPeeker{b: bufio.NewReaderSize(bytes.NewReader(streams[i]), 16), full: &full}
		got, err := io.ReadAll(NewReader(src))
		if err != nil || !bytes.Equal(got, o) {
			t.Fatalf("sizeless peeker, stream %d: %d bytes of %d, %v", i, len(got), len(o), err)
		}
	}
	if full == 0 {
		t.Fatal("a 16-byte lending buffer never answered bufio.ErrBufferFull")
	}
	// A lending source that ends or fails inside the stream: the decoder
	// reports it, never a clean end.
	last := streams[len(streams)-1]
	cut := bufio.NewReaderSize(bytes.NewReader(last[:len(last)/2]), 4096)
	if _, err := io.ReadAll(NewReader(cut)); err != io.ErrUnexpectedEOF {
		t.Fatalf("truncated stream through a bufio: %v, want io.ErrUnexpectedEOF", err)
	}
	boom := errors.New("boom")
	failing := bufio.NewReaderSize(io.MultiReader(bytes.NewReader(last[:len(last)/2]), iotest.ErrReader(boom)), 4096)
	if _, err := io.ReadAll(NewReader(failing)); err != boom {
		t.Fatalf("failing source through a bufio: %v, want %v", err, boom)
	}
}

// sizelessPeeker lends a *bufio.Reader's buffer but has neither Size nor
// ReadByte, so its buffer size cannot be checked; it counts the Peeks that
// found the buffer too small.
type sizelessPeeker struct {
	b    *bufio.Reader
	full *int
}

func (p *sizelessPeeker) Read(q []byte) (int, error) { return p.b.Read(q) }
func (p *sizelessPeeker) Discard(n int) (int, error) { return p.b.Discard(n) }
func (p *sizelessPeeker) Buffered() int              { return p.b.Buffered() }
func (p *sizelessPeeker) Peek(n int) ([]byte, error) {
	b, err := p.b.Peek(n)
	if err == bufio.ErrBufferFull {
		*p.full++
	}
	return b, err
}

// peekMeter is a *bufio.Reader that records the largest Peek asked of it
// beyond what it already holds: the bytes the decoder could not do without.
type peekMeter struct {
	*bufio.Reader
	max int
}

func (p *peekMeter) Peek(n int) ([]byte, error) {
	if n > p.Buffered() {
		p.max = max(p.max, n)
	}
	return p.Reader.Peek(n)
}

// bareBytes is an io.ByteReader that can neither lend its buffer nor seek.
type bareBytes struct{ r *bytes.Reader }

func (b bareBytes) Read(p []byte) (int, error) { return b.r.Read(p) }
func (b bareBytes) ReadByte() (byte, error)    { return b.r.ReadByte() }

// TestResetAfterError: a reader left in an error, or mid-stream, decodes the
// next stream from scratch.
func TestResetAfterError(t *testing.T) {
	good := flateCompress(t, bytes.Repeat([]byte("abcdefgh"), 5000), nil, 6)
	z := NewReader(bytes.NewReader([]byte{0xff, 0xff, 0xff}))
	if _, err := io.ReadAll(z); err == nil {
		t.Fatal("garbage decoded")
	}
	for _, src := range []io.Reader{bufio.NewReader(bytes.NewReader(good)), bareBytes{bytes.NewReader(good)}} {
		z.(Resetter).Reset(src, nil)
		got, err := io.ReadAll(z)
		if err != nil || len(got) != 40000 {
			t.Fatalf("%T: %d bytes, %v", src, len(got), err)
		}
	}
	// Reset in the middle of a stream.
	z.(Resetter).Reset(bytes.NewReader(good), nil)
	var one [100]byte
	io.ReadFull(z, one[:])
	z.(Resetter).Reset(bytes.NewReader(good), nil)
	if got, err := io.ReadAll(z); err != nil || len(got) != 40000 {
		t.Fatalf("after a partial read: %d bytes, %v", len(got), err)
	}
	// Reset after Close.
	z.Close()
	z.(Resetter).Reset(bytes.NewReader(good), nil)
	if got, err := io.ReadAll(z); err != nil || len(got) != 40000 {
		t.Fatalf("after Close: %d bytes, %v", len(got), err)
	}
}

// TestDict decodes streams written with a preset dictionary, against
// compress/flate, on both decoders, with dictionaries shorter and longer than
// the window.
func TestDict(t *testing.T) {
	objs := gitcorpus.Synthetic(7, 50)
	for _, dlen := range []int{1, 100, windowSize, windowSize + 1000} {
		var dict []byte
		for len(dict) < dlen {
			dict = append(dict, objs[len(dict)%len(objs)]...)
		}
		dict = dict[:dlen]
		msg := append(append([]byte{}, dict[dlen/2:]...), objs[3]...)
		c := flateCompress(t, msg, dict, 9)
		for _, src := range []io.Reader{bytes.NewReader(c), bareBytes{bytes.NewReader(c)}, iotest.OneByteReader(bytes.NewReader(c))} {
			got, err := io.ReadAll(NewReaderDict(src, dict))
			if err != nil || !bytes.Equal(got, msg) {
				t.Fatalf("dict %d, %T: %d bytes, %v", dlen, src, len(got), err)
			}
		}
		// A one-byte dictionary is too short for a match: only longer ones
		// are certain to be referenced.
		if _, err := io.ReadAll(NewReader(bytes.NewReader(c))); dlen > 1 && err != ErrDistance {
			t.Fatalf("dict %d: decoded without its dictionary: %v", dlen, err)
		}
	}
}

// TestResetAllocs: decoding a stream with a reset reader allocates nothing.
func TestResetAllocs(t *testing.T) {
	_, _, pack := smallStreams(t, 200)
	br := bufio.NewReaderSize(nil, 16<<10)
	z := NewReader(bytes.NewReader(nil))
	buf := make([]byte, 64<<10)
	pr := bytes.NewReader(pack)
	// A finished stream hands its buffers to a sync.Pool, which a garbage
	// collection may empty; that is the pool's contract, not a per-stream
	// cost, so collections are held off while counting.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	allocs := testing.AllocsPerRun(5, func() {
		pr.Reset(pack)
		br.Reset(pr)
		for range 200 {
			z.(Resetter).Reset(br, nil)
			for {
				_, err := z.Read(buf)
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			br.Discard(4)
		}
	})
	// One allocation per stream makes this 200 or more. Below that, the count
	// is not the reader's: a loaded host showed a stray handful, and under
	// -race sync.Pool drops a quarter of what it is given.
	if allocs >= 100 {
		t.Fatalf("%v allocations for 200 streams", allocs)
	}
}

// TestResetAllocsByteSource: the bit-at-a-time decoder, which reads a bare
// io.ByteReader or a bufio.Reader too small to peek a dynamic header, allocates
// nothing per stream either. Its dynamic block headers used to allocate four
// times (three symbol tables and the code lengths); only streams whose first
// block is dynamic are counted, so fixed-Huffman data cannot hide that.
func TestResetAllocsByteSource(t *testing.T) {
	objs, streams, _ := smallStreams(t, 200)
	var dynamic [][]byte
	for _, s := range streams {
		if len(s) > 0 && s[0]>>1&3 == 2 {
			dynamic = append(dynamic, s)
		}
	}
	if len(dynamic) < len(objs)/4 {
		t.Fatalf("only %d of %d streams start with a dynamic block", len(dynamic), len(objs))
	}
	buf := make([]byte, 64<<10)
	pr := bytes.NewReader(nil)
	small := bufio.NewReaderSize(pr, 16)
	for _, src := range []struct {
		name  string
		r     io.Reader
		reset func(s []byte)
	}{
		{"bare io.ByteReader", bareBytes{pr}, func(s []byte) { pr.Reset(s) }},
		{"16-byte bufio.Reader", small, func(s []byte) { pr.Reset(s); small.Reset(pr) }},
	} {
		z := NewReader(bytes.NewReader(nil))
		decodeAll := func() {
			for _, s := range dynamic {
				src.reset(s)
				z.(Resetter).Reset(src.r, nil)
				if !z.(*decompressor).slow {
					t.Fatalf("%s: read by the table decoder", src.name)
				}
				for {
					_, err := z.Read(buf)
					if err == io.EOF {
						break
					}
					if err != nil {
						t.Fatalf("%s: %v", src.name, err)
					}
				}
			}
		}
		decodeAll() // the first reset allocates the window, once per reader
		if allocs := testing.AllocsPerRun(5, decodeAll); allocs != 0 {
			t.Errorf("%s: %v allocations for %d streams", src.name, allocs, len(dynamic))
		}
	}
}

// BenchmarkSmallStreams decodes a pack of small streams, one after another, as
// a git object reader does: one reader reset per stream over one bufio.Reader.
func BenchmarkSmallStreams(b *testing.B) {
	objs, _, pack := smallStreams(b, 4000)
	total := 0
	for _, o := range objs {
		total += len(o)
	}
	buf := make([]byte, 32<<10)
	run := func(b *testing.B, z io.Reader, reset func(io.Reader)) {
		br := bufio.NewReaderSize(nil, 16<<10)
		pr := bytes.NewReader(pack)
		b.SetBytes(int64(total))
		b.ReportAllocs()
		for b.Loop() {
			pr.Reset(pack)
			br.Reset(pr)
			for range objs {
				reset(br)
				for {
					_, err := z.Read(buf)
					if err == io.EOF {
						break
					}
					if err != nil {
						b.Fatal(err)
					}
				}
				br.Discard(4)
			}
		}
	}
	b.Run("ours", func(b *testing.B) {
		z := NewReader(bytes.NewReader(nil))
		run(b, z, func(r io.Reader) { z.(Resetter).Reset(r, nil) })
	})
	b.Run("stdlib", func(b *testing.B) {
		z := cflate.NewReader(bytes.NewReader(nil))
		run(b, z, func(r io.Reader) { z.(cflate.Resetter).Reset(r, nil) })
	})
}

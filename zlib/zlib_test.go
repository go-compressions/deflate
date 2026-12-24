package zlib

import (
	"bufio"
	"bytes"
	stdflate "compress/flate"
	stdzlib "compress/zlib"
	"errors"
	"flag"
	"fmt"
	"hash/adler32"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"
	"testing/iotest"

	"github.com/go-compressions/deflate"
	"github.com/go-compressions/deflate/internal/gitcorpus"
)

func compress(t testing.TB, b, dict []byte, level int) []byte {
	var buf bytes.Buffer
	w, err := stdzlib.NewWriterLevelDict(&buf, level, dict)
	if err != nil {
		t.Fatal(err)
	}
	w.Write(b)
	w.Close()
	return buf.Bytes()
}

func TestAdler32(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for _, n := range []int{0, 1, 7, 8, 9, 5551, 5552, 5553, 100000} {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(rng.Uint32())
		}
		if n == 100000 {
			for i := range b {
				b[i] = 0xff // the worst case for overflow
			}
		}
		if got, want := update(1, b), adler32.Checksum(b); got != want {
			t.Fatalf("n=%d: %08x, want %08x", n, got, want)
		}
		// in pieces
		a := uint32(1)
		for i := 0; i < n; i += 1000 {
			a = update(a, b[i:min(i+1000, n)])
		}
		if a != adler32.Checksum(b) {
			t.Fatalf("n=%d in pieces: %08x", n, a)
		}
	}
}

// bareBytes is an io.ByteReader that can neither lend its buffer nor seek.
type bareBytes struct{ r *bytes.Reader }

func (b bareBytes) Read(p []byte) (int, error) { return b.r.Read(p) }
func (b bareBytes) ReadByte() (byte, error)    { return b.r.ReadByte() }

// TestConsecutiveStreams decodes git objects laid end to end, as in a pack,
// with one reader reset per stream, over each kind of source.
func TestConsecutiveStreams(t *testing.T) {
	objs := gitcorpus.Synthetic(3, 300)
	objs = append(objs, nil, bytes.Repeat([]byte("tree "), 30000))
	var pack []byte
	for i, o := range objs {
		pack = append(pack, compress(t, o, nil, i%10)...)
	}
	sources := map[string]func() io.Reader{
		"bufio": func() io.Reader { return bufio.NewReaderSize(bytes.NewReader(pack), 4096) },
		"bytes": func() io.Reader { return bytes.NewReader(pack) },
		"bare":  func() io.Reader { return bareBytes{bytes.NewReader(pack)} },
	}
	for name, mk := range sources {
		t.Run(name, func(t *testing.T) {
			src := mk()
			var z io.ReadCloser
			for i, o := range objs {
				var err error
				if z == nil {
					z, err = NewReader(src)
				} else {
					err = z.(Resetter).Reset(src, nil)
				}
				if err != nil {
					t.Fatalf("object %d: %v", i, err)
				}
				got, err := io.ReadAll(z)
				if err != nil || !bytes.Equal(got, o) {
					t.Fatalf("object %d: %d bytes of %d, %v", i, len(got), len(o), err)
				}
				if err := z.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if n, _ := src.Read(make([]byte, 1)); n != 0 {
				t.Fatal("bytes left after the last stream")
			}
		})
	}
}

// TestErrors holds every failure to compress/zlib's error.
func TestErrors(t *testing.T) {
	good := compress(t, []byte("hello, hello, hello"), nil, 6)
	dict := []byte("hello, ")
	withDict := compress(t, []byte("hello, hello, hello"), dict, 6)
	flip := func(b []byte, i int) []byte {
		c := bytes.Clone(b)
		c[i] ^= 0x01
		return c
	}
	cases := []struct {
		name string
		in   []byte
		dict []byte
		want error
	}{
		{"empty", nil, nil, io.ErrUnexpectedEOF},
		{"one byte", good[:1], nil, io.ErrUnexpectedEOF},
		// 0x7918 = 31×1000: FCHECK holds, only the method (9, not 8) is wrong.
		{"method", []byte{0x79, 0x18}, nil, ErrHeader},
		{"window", []byte{0x88, 0x1c}, nil, ErrHeader},
		{"fcheck", flip(good, 1), nil, ErrHeader},
		{"no trailer", good[:len(good)-4], nil, io.ErrUnexpectedEOF},
		{"short trailer", good[:len(good)-1], nil, io.ErrUnexpectedEOF},
		{"checksum", flip(good, len(good)-1), nil, ErrChecksum},
		{"dict missing", withDict, nil, ErrDictionary},
		{"dict wrong", withDict, []byte("bye"), ErrDictionary},
		{"dictid short", withDict[:4], dict, io.ErrUnexpectedEOF},
		{"good", good, nil, nil},
		{"dict", withDict, dict, nil},
		{"reserved block type", []byte{0x78, 0x9c, 0x07}, nil, deflate.ErrHeader},
	}
	for _, c := range cases {
		_, want := readAllStd(c.in, c.dict)
		stdWant := c.want
		if c.want == ErrHeader || c.want == ErrChecksum || c.want == ErrDictionary {
			stdWant = stdErr(c.want)
		}
		var flateErr stdflate.CorruptInputError
		if c.want == deflate.ErrHeader && errors.As(want, &flateErr) {
			stdWant = want
		}
		if !errors.Is(want, stdWant) {
			t.Fatalf("%s: compress/zlib says %v, the test %v", c.name, want, c.want)
		}
		_, got := readAll(c.in, c.dict)
		if got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
		corrupt := c.want == ErrHeader || c.want == ErrChecksum || c.want == deflate.ErrHeader
		if errors.Is(got, deflate.ErrCorrupt) != corrupt {
			t.Errorf("%s: %v classifies as corrupt: %v, want %v", c.name, got, !corrupt, corrupt)
		}
		checkAfterEnd(t, c.name, c.in, c.dict)
	}
}

// TestSentinelMessages: the sentinels that became comparable to
// deflate.ErrCorrupt read as they did.
func TestSentinelMessages(t *testing.T) {
	for err, want := range map[error]string{
		ErrChecksum: "zlib: invalid checksum",
		ErrHeader:   "zlib: invalid header",
	} {
		if got := err.Error(); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// checkAfterEnd holds what compress/zlib does around a stream's end: a header
// error comes from NewReaderDict itself, with no reader; once a stream has
// ended, every Read repeats its last error; Close returns that error unless it
// is io.EOF.
func checkAfterEnd(t *testing.T, name string, in, dict []byte) {
	t.Helper()
	z, err := NewReaderDict(bytes.NewReader(in), dict)
	sz, serr := stdzlib.NewReaderDict(bytes.NewReader(in), dict)
	if (err == nil) != (serr == nil) || (err != nil) != (z == nil) {
		t.Errorf("%s: NewReaderDict gives (%v, %v), compress/zlib an error %v", name, z, err, serr)
		return
	}
	if err != nil {
		return
	}
	_, end := io.ReadAll(z)
	_, sEnd := io.ReadAll(sz)
	if end == nil {
		end = io.EOF // io.ReadAll swallows it
	}
	if sEnd == nil {
		sEnd = io.EOF
	}
	for i := range 2 {
		if n, err := z.Read(make([]byte, 8)); n != 0 || err != end {
			t.Errorf("%s: Read %d after the end: %d, %v; want 0, %v", name, i, n, err, end)
		}
	}
	wantClose := end
	if end == io.EOF {
		wantClose = nil
	}
	if err := z.Close(); err != wantClose {
		t.Errorf("%s: Close = %v, want %v", name, err, wantClose)
	}
	if (sz.Close() == nil) != (wantClose == nil) || (sEnd == io.EOF) != (end == io.EOF) {
		t.Errorf("%s: compress/zlib ends with %v, ours with %v", name, sEnd, end)
	}
}

func readAll(in, dict []byte) ([]byte, error) {
	z, err := NewReaderDict(bytes.NewReader(in), dict)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(z)
}

func readAllStd(in, dict []byte) ([]byte, error) {
	z, err := stdzlib.NewReaderDict(bytes.NewReader(in), dict)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(z)
}

// TestResetAllocs: a reset reader allocates nothing per stream, for a source
// that is an io.ByteReader and for one it has to buffer.
func TestResetAllocs(t *testing.T) {
	// The fuzzing engine's coverage instrumentation costs an allocation of
	// its own; the count is asserted by every run that is not fuzzing.
	if f := flag.Lookup("test.fuzz"); f != nil && f.Value.String() != "" {
		t.Skip("allocations are not counted under -fuzz")
	}
	objs := gitcorpus.Synthetic(5, 200)
	var pack []byte
	for _, o := range objs {
		pack = append(pack, compress(t, o, nil, 6)...)
	}
	buf := make([]byte, 64<<10)
	drain := func(z io.Reader) {
		for {
			_, err := z.Read(buf)
			if err == io.EOF {
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	pr := bytes.NewReader(pack)
	br := bufio.NewReaderSize(pr, 16<<10)
	z, _ := NewReader(bytes.NewReader(compress(t, nil, nil, 6)))
	// A finished stream hands its buffers to a sync.Pool, which a garbage
	// collection may empty: under a loaded parallel suite one did, and the
	// next Reset allocated. That is the pool's contract, not a per-stream
	// cost, so collections are held off while counting.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	allocs := testing.AllocsPerRun(5, func() {
		pr.Reset(pack)
		br.Reset(pr)
		for range objs {
			if err := z.(Resetter).Reset(br, nil); err != nil {
				t.Fatal(err)
			}
			drain(z)
		}
	})
	// One allocation per stream makes this len(objs) or more. Below that, the
	// count is not the reader's: on a loaded host the run saw a stray handful
	// (1 here, which AllocsPerRun rounds down from 5-9 over 1000 streams), and
	// under -race sync.Pool drops a quarter of what it is given (about 45).
	if allocs >= float64(len(objs))/2 {
		t.Fatalf("bufio source: %v allocations for %d streams", allocs, len(objs))
	}
	// A source that is no io.ByteReader goes through the reader's own
	// bufio.Reader, kept across resets: one stream per source here, since it
	// reads ahead.
	one := compress(t, objs[0], nil, 6)
	sr := bytes.NewReader(one)
	plain := iotest.HalfReader(sr)
	allocs = testing.AllocsPerRun(50, func() {
		sr.Reset(one)
		if err := z.(Resetter).Reset(plain, nil); err != nil {
			t.Fatal(err)
		}
		drain(z)
	})
	if allocs != 0 {
		t.Fatalf("plain source: %v allocations per stream", allocs)
	}
}

func zlibSeeds(t testing.TB) [][]byte {
	var seeds [][]byte
	for i, o := range gitcorpus.Synthetic(9, 12) {
		seeds = append(seeds, compress(t, o, nil, []int{0, 1, 6, 9, -2}[i%5]))
	}
	seeds = append(seeds, compress(t, []byte("dictionary dictionary"), []byte("dictionary"), 9))
	seeds = append(seeds, []byte{0x78, 0x9c}, []byte{0x78, 0xda, 0x03, 0x00}, nil)
	return seeds
}

// TestWriteFuzzSeeds regenerates the committed corpus:
// DEFLATE_WRITE_SEEDS=1 go test ./zlib -run TestWriteFuzzSeeds.
func TestWriteFuzzSeeds(t *testing.T) {
	if os.Getenv("DEFLATE_WRITE_SEEDS") == "" {
		t.Skip("set DEFLATE_WRITE_SEEDS=1 to rewrite testdata/fuzz")
	}
	dir := filepath.Join("testdata", "fuzz", "FuzzAgreesWithStdlib")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i, s := range zlibSeeds(t) {
		body := fmt.Sprintf("go test fuzz v1\n[]byte(%q)\nuint8(%d)\n", s, i%3)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("seed%02d", i)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// FuzzAgreesWithStdlib holds the reader to compress/zlib on any input: the
// same bytes, and an error exactly when it errs, of the same zlib kind. The
// header is parsed here, so the fuzzer reaches it on every input. The stream
// is read twice in a row, the second time through Reset, from a source chosen
// by src.
func FuzzAgreesWithStdlib(f *testing.F) {
	for i, s := range zlibSeeds(f) {
		f.Add(s, uint8(i%3))
	}
	dict := []byte("dictionary")
	f.Fuzz(func(t *testing.T, in []byte, src uint8) {
		if len(in) > 1<<16 {
			return
		}
		want, werr := readAllStdLimited(in, dict)
		source := func() io.Reader {
			switch src % 3 {
			case 0:
				return bytes.NewReader(in)
			case 1:
				// bufio's smallest buffer: the trailer must still be read.
				return bufio.NewReaderSize(bytes.NewReader(in), 16)
			}
			return bareBytes{bytes.NewReader(in)}
		}
		z, gerr := NewReaderDict(source(), dict)
		var got []byte
		for pass := 0; pass < 2; pass++ {
			if pass == 1 {
				if z == nil {
					return // the header failed: nothing to reset
				}
				gerr = z.(Resetter).Reset(source(), dict)
			}
			got = nil
			if gerr == nil {
				got, gerr = io.ReadAll(io.LimitReader(z, 1<<22))
			}
			// The one deliberate difference: a code reduced to a single
			// length-1 codeword decodes from both bit values here, as in
			// libdeflate, while compress/flate (like C zlib) refuses the
			// bit value 1. The deflate layer is then judged by the Adler-32
			// alone, and the output still agrees up to where flate stopped.
			var corrupt stdflate.CorruptInputError
			loneCodeword := errors.As(werr, &corrupt) && (gerr == nil || gerr == ErrChecksum)
			if !loneCodeword && (gerr == nil) != (werr == nil) {
				t.Fatalf("pass %d: error %v, compress/zlib %v", pass, gerr, werr)
			}
			for _, e := range []error{ErrHeader, ErrChecksum, ErrDictionary} {
				if !loneCodeword && (gerr == e) != errors.Is(werr, stdErr(e)) {
					t.Fatalf("pass %d: error %v, compress/zlib %v", pass, gerr, werr)
				}
			}
			// On an error each reader may hand out a different amount of
			// the data decoded before it; that data must agree.
			n := min(len(got), len(want))
			if gerr == nil && len(got) != len(want) || !bytes.Equal(got[:n], want[:n]) {
				t.Fatalf("pass %d: %d bytes, compress/zlib %d (error %v)", pass, len(got), len(want), gerr)
			}
		}
	})
}

func readAllStdLimited(in, dict []byte) ([]byte, error) {
	z, err := stdzlib.NewReaderDict(bytes.NewReader(in), dict)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(io.LimitReader(z, 1<<22))
}

func stdErr(e error) error {
	switch e {
	case ErrHeader:
		return stdzlib.ErrHeader
	case ErrChecksum:
		return stdzlib.ErrChecksum
	}
	return stdzlib.ErrDictionary
}

// BenchmarkSmallStreams decodes git objects laid end to end, one reset reader
// per stream over one bufio.Reader, the way a git object reader does; ours and
// compress/zlib alternate round by round.
func BenchmarkSmallStreams(b *testing.B) {
	objs := gitcorpus.Synthetic(1, 4000)
	if dir := os.Getenv("DEFLATE_GITREPO"); dir != "" {
		var err error
		if objs, err = gitcorpus.FromRepo(dir, 1<<20); err != nil {
			b.Fatal(err)
		}
	}
	var pack []byte
	total := 0
	for _, o := range objs {
		pack = append(pack, compress(b, o, nil, 6)...)
		total += len(o)
	}
	buf := make([]byte, 32<<10)
	newStd := func(r io.Reader) (io.ReadCloser, error) { return stdzlib.NewReader(r) }
	newSized := func(r io.Reader) (io.ReadCloser, error) { return NewReaderSize(r, 32<<10) }
	for _, impl := range []struct {
		name string
		new  func(io.Reader) (io.ReadCloser, error)
	}{{"ours", NewReader}, {"ours-32K", newSized}, {"stdlib", newStd}} {
		b.Run(impl.name, func(b *testing.B) {
			br := bufio.NewReaderSize(nil, 16<<10)
			pr := bytes.NewReader(pack)
			z, _ := impl.new(bytes.NewReader(compress(b, nil, nil, 6)))
			b.SetBytes(int64(total))
			b.ReportAllocs()
			for b.Loop() {
				pr.Reset(pack)
				br.Reset(pr)
				for range objs {
					if err := z.(stdzlib.Resetter).Reset(br, nil); err != nil {
						b.Fatal(err)
					}
					for {
						_, err := z.Read(buf)
						if err == io.EOF {
							break
						}
						if err != nil {
							b.Fatal(err)
						}
					}
				}
			}
		})
	}
	if cReference != nil {
		b.Run("C-zlib", func(b *testing.B) {
			b.SetBytes(int64(total))
			b.ReportAllocs()
			cReference(b, pack, len(objs), buf)
		})
	}
}

// cReference, set by zlibref_test.go under -tags zlibref, runs the C zlib over
// the pack of BenchmarkSmallStreams.
var cReference func(b *testing.B, pack []byte, count int, buf []byte)

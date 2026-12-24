package deflate

import (
	"bytes"
	stdflate "compress/flate"
	"io"
	"testing"
)

// TestReaderFootprintBareByteReader measures what a sized reader holds over a
// bare io.ByteReader, in the middle of a stream larger than its buffers, made
// of stored blocks or of compressed ones.
func TestReaderFootprintBareByteReader(t *testing.T) {
	data := bytes.Repeat(corpus()["mixed"], 4)
	data = data[:min(len(data), 300<<10)]
	scratch := make([]byte, 4096)
	for _, level := range []int{stdflate.NoCompression, 6} {
		z := compressStd(t, data, level, 0)
		for _, chunk := range []int{MinOutChunk, 32 << 10, DefaultOutChunk} {
			srcs := make([]*bare, 128)
			for i := range srcs {
				srcs[i] = &bare{data: z}
			}
			got := retained(func(i int) any {
				srcs[i].pos = 0
				r := NewReaderSize(srcs[i], chunk)
				for n := 0; n < len(data)/2; {
					m, err := r.Read(scratch)
					if err != nil {
						t.Fatal(err)
					}
					n += m
				}
				return r
			})
			want := ReaderFootprint(chunk)
			t.Logf("level %d chunk %d: footprint %d, measured %d", level, chunk, want, got)
			if got < want-128 || got > want+128 {
				t.Errorf("level %d chunk %d: a reader holds %d bytes, ReaderFootprint says %d", level, chunk, got, want)
			}
		}
	}
}

// TestBareByteReaderExactAndReset: a sized reader leaves a bare io.ByteReader
// on the byte after the stream, goes from one kind of source to another and
// lets go of the last one.
func TestBareByteReaderExactAndReset(t *testing.T) {
	const trailer = "TRAILER"
	data := bytes.Repeat([]byte("abcdefghij 0123456789 "), 3000)
	r := NewReaderSize(bytes.NewReader(nil), MinOutChunk)
	for _, level := range []int{stdflate.NoCompression, stdflate.HuffmanOnly, 6} {
		z := append(compressStd(t, data, level, 0), trailer...)
		src := &bare{data: z}
		for _, in := range []io.Reader{src, bytes.NewReader(z)} {
			if err := r.(Resetter).Reset(in, nil); err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(r)
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("level %d, %T: err=%v, %d bytes", level, in, err, len(got))
			}
		}
		if rest := string(z[src.pos:]); rest != trailer {
			t.Fatalf("level %d: left %q", level, rest)
		}
	}
	if err := r.(Resetter).Reset(bytes.NewReader(nil), nil); err != nil {
		t.Fatal(err)
	}
	if d := r.(*decompressor); d.by.src != nil {
		t.Errorf("the reader still holds %T", d.by.src)
	}
}

// BenchmarkBareByteReader is the cost of a source read with ReadByte.
func BenchmarkBareByteReader(b *testing.B) {
	data := bytes.Repeat(corpus()["mixed"], 4)
	data = data[:min(len(data), 300<<10)]
	for name, level := range map[string]int{"stored": stdflate.NoCompression, "dynamic": 6, "flushed": -3} {
		var z []byte
		if level == -3 {
			// A sync flush every 512 bytes: many dynamic headers.
			z = compressStd(b, data, 6, 512)
		} else {
			z = compressStd(b, data, level, 0)
		}
		b.Run(name, func(b *testing.B) {
			src := &bare{data: z}
			r := NewReaderSize(src, 32<<10)
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				src.pos = 0
				_ = r.(Resetter).Reset(src, nil)
				if n, err := io.Copy(io.Discard, r); err != nil || n != int64(len(data)) {
					b.Fatal(n, err)
				}
			}
		})
	}
}

// TestBareByteReaderNeverOutgrows: the byte decoder of a sized reader works in
// the output buffer it was lent, whatever the blocks expand to, and a Reset in
// the middle of a stored block leaves nothing of it behind.
func TestBareByteReaderNeverOutgrows(t *testing.T) {
	data := append(make([]byte, 200<<10), corpus()["mixed"]...)
	for _, level := range []int{stdflate.NoCompression, stdflate.HuffmanOnly, 9} {
		z := compressStd(t, data, level, 0)
		for _, chunk := range []int{MinOutChunk, 32 << 10} {
			r := NewReaderSize(&bare{data: z}, chunk)
			d := r.(*decompressor)
			var got []byte
			p := make([]byte, 1000)
			for {
				n, err := r.Read(p)
				got = append(got, p[:n]...)
				if &d.by.buf[:1][0] != &d.st.bufs.out[0] {
					t.Fatalf("level %d chunk %d: buffer replaced after %d bytes", level, chunk, len(got))
				}
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if !bytes.Equal(got, data) {
				t.Fatalf("level %d chunk %d: %d bytes differ", level, chunk, len(got))
			}
			_ = r.(Resetter).Reset(&bare{data: z}, nil)
			if _, err := r.Read(p); err != nil {
				t.Fatal(err)
			}
			_ = r.(Resetter).Reset(&bare{data: compressStd(t, []byte("short"), 6, 0)}, nil)
			if got, err := io.ReadAll(r); err != nil || string(got) != "short" {
				t.Fatalf("after Reset: %q, %v", got, err)
			}
		}
	}
}

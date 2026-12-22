package deflate

import (
	"bufio"
	"bytes"
	"io"
	"testing"
)

// writeCodeword writes a Huffman codeword of n bits, most significant bit
// first, with the encoder's bitWriter (which packs least significant first).
func writeCodeword(w *bitWriter, c uint32, n uint) {
	var r uint32
	for i := uint(0); i < n; i++ {
		r = r<<1 | (c>>i)&1
	}
	w.writeBits(r, n)
}

// canonical assigns the codewords of RFC 1951 §3.2.2 to code lengths.
func canonical(lengths []uint) []uint32 {
	var count [16]uint32
	for _, l := range lengths {
		count[l]++
	}
	count[0] = 0
	var next [16]uint32
	code := uint32(0)
	for b := 1; b < 16; b++ {
		code = (code + count[b-1]) << 1
		next[b] = code
	}
	codes := make([]uint32, len(lengths))
	for s, l := range lengths {
		if l != 0 {
			codes[s] = next[l]
			next[l]++
		}
	}
	return codes
}

// twoSymbolBlock is one final dynamic block holding the literal 'A'. Its
// code-length code has three symbols: 0 and litLen of length 2, 18 of length
// clLen. Its literal code has two symbols ('A' and end-of-block) of length
// litLen; its one distance code has length 0, an empty code, which RFC 1951
// allows. Length 1 makes the code-length code and the literal code complete;
// length 2 leaves part of each unassigned, yet the block never reads an
// unassigned codeword. The distance code is complete either way, so an
// incomplete literal code is refused by the literal check alone.
func twoSymbolBlock(clLen, litLen uint) []byte {
	var w bitWriter
	w.writeBits(1, 1)  // BFINAL
	w.writeBits(2, 2)  // dynamic Huffman
	w.writeBits(0, 5)  // HLIT: 257 literal/length codes
	w.writeBits(0, 5)  // HDIST: 1 distance code
	w.writeBits(14, 4) // HCLEN: 18 code-length codes, up to symbol 1
	clLengths := make([]uint, 19)
	clLengths[0], clLengths[litLen], clLengths[18] = 2, 2, clLen
	cl := canonical(clLengths)
	for _, s := range []int{16, 17, 18, 0, 8, 7, 9, 6, 10, 5, 11, 4, 12, 3, 13, 2, 14, 1} {
		w.writeBits(uint32(clLengths[s]), 3)
	}
	sym := func(s int) { writeCodeword(&w, cl[s], clLengths[s]) }
	zeros := func(n int) { sym(18); w.writeBits(uint32(n-11), 7) }
	zeros(65)                    // literals 0-64
	sym(int(litLen))             // 'A'
	zeros(138)                   // 66-203
	zeros(52)                    // 204-255
	sym(int(litLen))             // end of block
	sym(0)                       // distance 0: no code
	writeCodeword(&w, 0, litLen) // 'A'
	writeCodeword(&w, 1, litLen) // end of block
	w.alignByte()
	return w.out
}

// TestIncompleteCodeNeverReached: a code-length or literal code that is
// incomplete is refused at the header, on every source, even when the block
// would never have read the hole. The control proves the stream otherwise well
// formed.
func TestIncompleteCodeNeverReached(t *testing.T) {
	for _, c := range []struct {
		name          string
		clLen, litLen uint
		want          string
		err           error
	}{
		{"complete", 1, 1, "A", nil},
		{"incomplete code-length code", 2, 1, "", ErrHuffman},
		{"incomplete literal code", 1, 2, "", ErrHuffman},
	} {
		in := twoSymbolBlock(c.clLen, c.litLen)
		for name, src := range map[string]io.Reader{
			"bytes":    bytes.NewReader(in),
			"bytebyte": bareBytes{bytes.NewReader(in)},
		} {
			got, err := io.ReadAll(NewReader(src))
			if err != c.err || string(got) != c.want {
				t.Errorf("%s, %s: %q, error %v; want %q, %v", c.name, name, got, err, c.want, c.err)
			}
		}
	}
}

// TestReadAfterClose: both decoders answer errClosed once closed mid-stream,
// and deliver nothing more of what they had decoded.
func TestReadAfterClose(t *testing.T) {
	in := compressStd(t, bytes.Repeat([]byte("deflate guards "), 8000), 6, 0)
	for name, src := range map[string]io.Reader{
		"bytes":    bytes.NewReader(in),
		"bytebyte": bareBytes{bytes.NewReader(in)},
	} {
		r := NewReader(src)
		buf := make([]byte, 10)
		if _, err := io.ReadFull(r, buf); err != nil || string(buf) != "deflate gu" {
			t.Fatalf("%s: %q, error %v before Close", name, buf, err)
		}
		if err := r.Close(); err != nil {
			t.Fatalf("%s: Close: %v", name, err)
		}
		if n, err := r.Read(buf); n != 0 || err != errClosed {
			t.Errorf("%s: read after Close: %d bytes, error %v; want 0, %v", name, n, err, errClosed)
		}
	}
}

// TestExactByteSource lists which sources the bit-at-a-time decoder reads.
func TestExactByteSource(t *testing.T) {
	for _, c := range []struct {
		name string
		r    io.Reader
		want bool
	}{
		{"plain io.Reader", struct{ io.Reader }{bytes.NewReader(nil)}, false},
		{"bare io.ByteReader", bareBytes{bytes.NewReader(nil)}, true},
		{"bytes.Reader (seeker)", bytes.NewReader(nil), false},
		{"bufio of 16 bytes", bufio.NewReaderSize(bytes.NewReader(nil), 16), true},
		{"bufio of 4 KiB", bufio.NewReaderSize(bytes.NewReader(nil), 4096), false},
	} {
		if got := exactByteSource(c.r); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// TestParkedDecoderHoldsNothing: a reader on the table path keeps no window
// for the bit-at-a-time decoder, and that parked decoder refuses to read; a
// reader on the bit-at-a-time path parks the table decoder the same way.
func TestParkedDecoderHoldsNothing(t *testing.T) {
	in := compressStd(t, []byte("parked"), 6, 0)
	z := NewReaderDict(bytes.NewReader(in), nil).(*decompressor)
	for i := 0; i < 2; i++ {
		if c := cap(z.by.buf); c != 0 {
			t.Fatalf("reset %d: the parked bit-at-a-time decoder holds %d bytes", i, c)
		}
		if n, err := z.by.Read(make([]byte, 8)); n != 0 || err != errClosed {
			t.Errorf("reset %d: parked bit-at-a-time read: %d, %v; want 0, %v", i, n, err, errClosed)
		}
		z.Reset(bytes.NewReader(in), nil)
	}
	z.Reset(bareBytes{bytes.NewReader(in)}, nil)
	if n, err := z.st.Read(make([]byte, 8)); n != 0 || err != errClosed {
		t.Errorf("parked table read: %d, %v; want 0, %v", n, err, errClosed)
	}
}

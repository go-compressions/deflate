package deflate

import (
	"bufio"
	"bytes"
	"compress/flate"
	"errors"
	"fmt"
	"io"
	"testing"
	"testing/iotest"
)

// decoders are the ways in: the one-shot decoder and the streaming reader over
// sources that hand it the input in different pieces.
func decoders(t *testing.T) map[string]func([]byte) ([]byte, error) {
	read := func(r io.Reader, size int) ([]byte, error) {
		return io.ReadAll(NewReaderSize(r, size))
	}
	return map[string]func([]byte) ([]byte, error){
		"Inflate": func(z []byte) ([]byte, error) { return Inflate(nil, z) },
		"reader": func(z []byte) ([]byte, error) {
			return read(bytes.NewReader(z), DefaultOutChunk)
		},
		"small": func(z []byte) ([]byte, error) {
			return read(bytes.NewReader(z), MinOutChunk)
		},
		"one byte": func(z []byte) ([]byte, error) {
			return read(iotest.OneByteReader(bytes.NewReader(z)), MinOutChunk)
		},
		"bufio": func(z []byte) ([]byte, error) {
			return read(bufio.NewReaderSize(bytes.NewReader(z), 16), MinOutChunk)
		},
		"byte reader": func(z []byte) ([]byte, error) {
			return read(&byteOnly{t: t, data: z}, MinOutChunk)
		},
	}
}

// Every strict prefix of a good stream is a truncated input, never a corrupt
// one.
func TestEveryPrefixIsTruncatedNotCorrupt(t *testing.T) {
	var text bytes.Buffer
	for i := range 200 {
		fmt.Fprintf(&text, "line %d of %d some text\n", i*i%977, i)
	}
	for _, level := range []int{flate.HuffmanOnly, flate.NoCompression, flate.BestSpeed, 6, flate.BestCompression} {
		for _, data := range [][]byte{text.Bytes(), text.Bytes()[:90]} {
			var buf bytes.Buffer
			w, err := flate.NewWriter(&buf, level)
			if err != nil {
				t.Fatal(err)
			}
			w.Write(data)
			w.Close()
			z := buf.Bytes()
			for name, decode := range decoders(t) {
				for k := range len(z) {
					got, err := decode(z[:k])
					if !errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, ErrCorrupt) {
						t.Fatalf("level %d, %s, %d of %d bytes: %v", level, name, k, len(z), err)
					}
					if !bytes.HasPrefix(data, got) {
						t.Fatalf("level %d, %s, %d of %d bytes: %d bytes out, not all of them the data's", level, name, k, len(z), len(got))
					}
				}
			}
		}
	}
}

// handWriter packs a deflate stream by hand.
type handWriter struct {
	b []byte
	n uint
}

// bits writes the n low bits of v, least significant first.
func (w *handWriter) bits(v uint32, n uint) {
	for i := range n {
		if w.n%8 == 0 {
			w.b = append(w.b, 0)
		}
		w.b[len(w.b)-1] |= byte(v>>i&1) << (w.n % 8)
		w.n++
	}
}

// code writes a Huffman code of n bits, most significant first.
func (w *handWriter) code(c uint32, n uint) {
	for i := n; i > 0; i-- {
		w.bits(c>>(i-1), 1)
	}
}

// reservedDistanceFirst is a dynamic block whose shortest distance code, the
// one that zeros select, is the reserved symbol 30: n literals and one match of
// three bytes.
func reservedDistanceFirst(n int) []byte {
	w := &handWriter{}
	w.bits(1, 1) // final
	w.bits(2, 2) // dynamic
	w.bits(1, 5) // 258 literal and length codes
	w.bits(30, 5)
	w.bits(14, 4)
	// Code lengths 0, 1 and 2 are written "0", "10" and "11".
	for _, s := range []int{16, 17, 18, 0, 8, 7, 9, 6, 10, 5, 11, 4, 12, 3, 13, 2, 14, 1} {
		w.bits(map[int]uint32{0: 1, 1: 2, 2: 2}[s], 3)
	}
	lens := make([]int, 258+31)
	lens['a'], lens[256], lens[257] = 1, 2, 2
	lens[258+0], lens[258+1], lens[258+30] = 2, 2, 1
	for _, l := range lens {
		switch l {
		case 0:
			w.code(0, 1)
		case 1:
			w.code(2, 2)
		default:
			w.code(3, 2)
		}
	}
	for range n {
		w.code(0, 1) // 'a'
	}
	w.code(3, 2) // length 3
	w.code(2, 2) // distance 1
	w.code(2, 2) // end of block
	return w.b
}

// A header cut where the zeros past the end read as "repeat the previous code
// length", with no previous one.
func TestCutBeforeTheFirstCodeLengthIsTruncated(t *testing.T) {
	w := &handWriter{}
	for range 3 { // empty fixed blocks
		w.bits(0, 1)
		w.bits(1, 2)
		w.code(0, 7)
	}
	w.bits(1, 1) // final
	w.bits(2, 2) // dynamic
	w.bits(0, 5)
	w.bits(0, 5)
	w.bits(7, 4) // 11 code length code lengths, ending on a byte
	for _, s := range []int{16, 17, 18, 0, 8, 7, 9, 6, 10, 5, 11} {
		w.bits(map[int]uint32{16: 1, 17: 1}[s], 3)
	}
	if w.n%8 != 0 {
		t.Fatalf("the header ends %d bits into a byte", w.n%8)
	}
	for name, decode := range decoders(t) {
		_, err := decode(w.b)
		if !errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, ErrCorrupt) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// What the decoder makes of a block must not depend on where the input was cut
// into pieces, and a source that fails at such a cut keeps its own error.
func TestZerosPastACutDecideNothing(t *testing.T) {
	sourceErr := errors.New("the disk went away")
	for n := 1; n <= 16; n++ {
		z := reservedDistanceFirst(n)
		want := bytes.Repeat([]byte("a"), n+3)
		for name, decode := range decoders(t) {
			got, err := decode(z)
			if err != nil || !bytes.Equal(got, want) {
				t.Fatalf("n=%d, %s: %q, %v", n, name, got, err)
			}
			for k := range len(z) {
				_, err := decode(z[:k])
				if !errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, ErrCorrupt) {
					t.Fatalf("n=%d, %s, %d of %d bytes: %v", n, name, k, len(z), err)
				}
			}
		}
		for k := range len(z) {
			src := io.MultiReader(bytes.NewReader(z[:k]), iotest.ErrReader(sourceErr))
			_, err := io.ReadAll(NewReaderSize(src, MinOutChunk))
			if !errors.Is(err, sourceErr) || errors.Is(err, ErrCorrupt) {
				t.Fatalf("n=%d, source failing after %d bytes: %v", n, k, err)
			}
		}
	}
}

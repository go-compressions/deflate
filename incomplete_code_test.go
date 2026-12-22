package deflate

import (
	"bufio"
	"bytes"
	stdflate "compress/flate"
	"io"
	"testing"
	"testing/iotest"
)

// TestIncompleteCodeWhateverTheSource holds every source to one verdict on a
// dynamic header whose code is incomplete. A source read byte by byte goes
// through the bit-at-a-time reader, which used to accept such a code and
// decode until it reached the hole; the table-driven decoder, zlib and
// libdeflate refuse it at once. Found by zlib's FuzzAgreesWithStdlib.
func TestIncompleteCodeWhateverTheSource(t *testing.T) {
	in := []byte("\x04\xc0\xb1n\xe38\x13\a\xf0\x9a\xf3\x14\x7fw&a'16\xc9~1\xc1+\x80Ky͵ \n\x89#B\xdc%Aa<\xc2~a\xa0w\xbf000\xa7\xff\x0600000")
	sources := map[string]func() io.Reader{
		"bytes":    func() io.Reader { return bytes.NewReader(in) },
		"bufio16":  func() io.Reader { return bufio.NewReaderSize(bytes.NewReader(in), 16) },
		"bytebyte": func() io.Reader { return bareBytes{bytes.NewReader(in)} },
		"half":     func() io.Reader { return iotest.HalfReader(bytes.NewReader(in)) },
	}
	for name, src := range sources {
		got, err := io.ReadAll(NewReader(src()))
		if err != ErrHuffman || len(got) != 0 {
			t.Errorf("%s: %d bytes, error %v; want 0 bytes, %v", name, len(got), err, ErrHuffman)
		}
	}
}

// TestLoneCodewordFromBitOne pins the one difference with compress/flate (and
// C zlib): a distance code reduced to one length-1 codeword (symbol 10 here)
// is read from the bit value 1 later in the block. libdeflate decodes it, and
// so do both our decoders; compress/flate stops there. Found by zlib's
// FuzzAgreesWithStdlib; TestAgreesWithLibdeflate checks it as seed58.
func TestLoneCodewordFromBitOne(t *testing.T) {
	in := []byte("\x8c\xcbKj\x031\f\x00нO\xa1} \xc8\x1f\x8d\xec,J)\xbd\x88-i\x92$\xccx0n\xc8\xf1\xbb\xe8\x05\xba\x7f0000000000000000000000,17\xfb\xe707\xedw\x000000")
	whole, err := InflateLimit(nil, in, 1<<10)
	if err != nil || len(whole) != 92 {
		t.Fatalf("whole buffer: %d bytes, error %v; want 92", len(whole), err)
	}
	for name, src := range map[string]io.Reader{
		"bytes":   bytes.NewReader(in),
		"bufio16": bufio.NewReaderSize(bytes.NewReader(in), 16),
	} {
		got, err := io.ReadAll(NewReader(src))
		if err != nil || !bytes.Equal(got, whole) {
			t.Errorf("%s: %d bytes, error %v; want the whole-buffer result", name, len(got), err)
		}
	}
	std, err := io.ReadAll(stdflate.NewReader(bytes.NewReader(in)))
	if err == nil || !bytes.Equal(std, whole[:len(std)]) {
		t.Errorf("compress/flate: %d bytes, error %v; want a prefix and an error", len(std), err)
	}
}

// TestLoneLengthOneCodeword: a dynamic block whose distance code is a single
// length-1 codeword decodes from both bit values, on both decoders.
func TestLoneLengthOneCodewordBothPaths(t *testing.T) {
	var h huffDecoder
	lens := make([]int, 30)
	lens[7] = 1
	if err := h.build(lens); err != nil {
		t.Fatal(err)
	}
	if err := h.complete(true); err != nil {
		t.Fatal(err)
	}
	for _, bit := range []byte{0, 1} {
		z := &reader{src: bytes.NewReader([]byte{bit})}
		sym, err := z.decode(&h)
		if err != nil || sym != 7 {
			t.Fatalf("bit %d: symbol %d, error %v; want 7", bit, sym, err)
		}
	}
	for _, c := range []struct {
		name       string
		lens       map[int]int
		allowEmpty bool
		want       error
	}{
		{"empty distance code", nil, true, nil},
		{"empty literal code", nil, false, ErrHuffman},
		{"lone length-2 codeword", map[int]int{3: 2}, true, ErrHuffman},
		{"two length-2 codewords", map[int]int{3: 2, 4: 2}, true, ErrHuffman},
		{"complete", map[int]int{3: 1, 4: 2, 5: 2}, false, nil},
	} {
		lens := make([]int, 30)
		for s, l := range c.lens {
			lens[s] = l
		}
		var h huffDecoder
		if err := h.build(lens); err != nil {
			t.Fatal(err)
		}
		if err := h.complete(c.allowEmpty); err != c.want {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
	}
}

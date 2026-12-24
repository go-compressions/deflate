package deflate

import (
	stdflate "compress/flate"
	"errors"
	"io"
	"testing"
	"time"
)

// bitsOf packs (value, width) pairs LSB-first, as DEFLATE does, and pads to a
// whole byte.
func bitsOf(pairs ...[2]int) []byte {
	var out []byte
	var acc, n uint
	for _, p := range pairs {
		acc |= uint(p[0]) << n
		n += uint(p[1])
		for n >= 8 {
			out = append(out, byte(acc))
			acc >>= 8
			n -= 8
		}
	}
	if n > 0 {
		out = append(out, byte(acc))
	}
	return out
}

// TestInflateFastErrors pins which error each malformed stream gets, so that
// every refusal in the block parsers is exercised.
func TestInflateFastErrors(t *testing.T) {
	for _, c := range errorCases() {
		// A decoder that ignored one of these errors would loop on the
		// implicit zero bytes forever; make that a failure, not a hang.
		type result struct {
			out []byte
			err error
		}
		done := make(chan result, 1)
		go func() {
			out, err := InflateLimit(nil, c.src, 1<<20)
			done <- result{out, err}
		}()
		var out []byte
		var err error
		select {
		case r := <-done:
			out, err = r.out, r.err
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: no answer in 3s", c.name)
		}
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v (out %q)", c.name, err, c.want, out)
		}
	}
	// A stored block whose payload is complete decodes.
	if out, err := InflateLimit(nil, storedBlock(1, 5, 5^0xffff, "hello"), 100); err != nil || string(out) != "hello" {
		t.Errorf("good stored block: %q, %v", out, err)
	}
}

// storedBlock is a stored block with the given LEN, NLEN and payload.
func storedBlock(final int, n, nn int, payload string) []byte {
	b := bitsOf([2]int{final, 1}, [2]int{0, 2})
	b = append(b, byte(n), byte(n>>8), byte(nn), byte(nn>>8))
	return append(b, payload...)
}

type errorCase struct {
	name string
	src  []byte
	want error
}

// errorCases is every refusal of the block parsers: the corrupt streams and
// the truncated ones (want io.ErrUnexpectedEOF).
func errorCases() []errorCase {
	stored := storedBlock
	// A fixed block whose first symbol is literal/length 286, which no length uses.
	var lit286 bitStream
	lit286.put(1, 1)
	lit286.put(1, 2)
	lit286.code(0xc6, 8)
	lit286.put(0, 24)
	// A fixed block matching before the start of the output.
	var far bitStream
	far.put(1, 1)
	far.put(1, 2)
	far.code(1, 7) // length symbol 257
	far.code(0, 5) // distance 1, with nothing decoded yet
	far.put(0, 24)
	// A fixed block naming distance symbol 30.
	var dist30 bitStream
	dist30.put(1, 1)
	dist30.put(1, 2)
	dist30.code(0x30+'a', 8)
	dist30.code(1, 7)
	dist30.code(30, 5)
	dist30.put(0, 24)
	precode := func(lens ...int) []byte {
		p := [][2]int{{1, 1}, {2, 2}, {0, 5}, {0, 5}, {len(lens) - 4, 4}}
		for _, l := range lens {
			p = append(p, [2]int{l, 3})
		}
		return bitsOf(p...)
	}
	// A header whose literal/length code is valid ('a' and end-of-block, one
	// bit each) and whose offset code has the given lengths.
	offsetCode := func(dist ...uint8) []byte {
		var syms []clSym
		for i := 0; i < 257; i++ {
			l := uint8(0)
			if i == 'a' || i == 256 {
				l = 1
			}
			syms = append(syms, clSym{sym: l})
		}
		for _, l := range dist {
			syms = append(syms, clSym{sym: l})
		}
		return craftDynamicHeader(257, len(dist), syms, func(*bitWriter) {})
	}
	return []errorCase{
		{"reserved literal/length symbol", lit286.out, ErrHuffman},
		{"distance too far back", far.out, ErrDistance},
		{"reserved distance symbol", dist30.out, ErrHuffman},
		{"reserved distance symbol, dynamic", reservedDistanceDynamic(), ErrHuffman},
		// The next two name no codeword, and nothing follows: corrupt, not cut.
		{"reserved distance symbol, last bytes", []byte{0x42, 0x3c}, ErrHuffman},
		{"match with an empty offset code, last bytes", noOffsetCode(), ErrHuffman},
		{"empty input", nil, io.ErrUnexpectedEOF},
		{"header only", []byte{0x01}, io.ErrUnexpectedEOF},
		{"reserved block type", bitsOf([2]int{1, 1}, [2]int{3, 2}), ErrHeader},
		{"stored, LEN/NLEN mismatch", stored(1, 5, 5, "hello"), ErrStored},
		{"stored, LEN and NLEN cut", append(bitsOf([2]int{1, 1}, [2]int{0, 2}), 5, 0), io.ErrUnexpectedEOF},
		{"stored, payload cut", stored(1, 5, 5^0xffff, "he"), io.ErrUnexpectedEOF},
		{"stored, not final, then nothing", stored(0, 2, 2^0xffff, "hi"), io.ErrUnexpectedEOF},
		{"precode over-subscribed", precode(1, 1, 1, 1), errOversubscribed},
		{"precode incomplete", precode(2, 0, 0, 0), ErrHuffman},
		{"precode cut", precode(3, 3, 3, 3)[:3], io.ErrUnexpectedEOF},
		{"precode empty", precode(0, 0, 0, 0), ErrHuffman},
		{"repeat previous with no previous", precode(1, 0, 0, 0), ErrCodeLength},
		{"repeat overruns, input cut", precode(0, 0, 1, 0), io.ErrUnexpectedEOF},
		{"lengths run into the implicit zeros", precode(0, 0, 0, 1), io.ErrUnexpectedEOF},
		{"offset code over-subscribed", offsetCode(1, 1, 1), errOversubscribed},
		{"offset code incomplete", offsetCode(2), ErrHuffman},
		// An incomplete literal/length code (end-of-block alone, two bits) and an
		// over-subscribed offset code: every decoder names the offset code.
		{"both codes bad", bothCodesBad(), errOversubscribed},
		{"literal/length code over-subscribed", litOversubscribed(), errOversubscribed},
	}
}

// TestInflateFastEveryPrefixIsRefused cuts valid streams of every kind at every
// byte: the decoder must refuse each strict prefix of a stream whose last block
// is final, and never hang or return success.
func TestInflateFastEveryPrefixIsRefused(t *testing.T) {
	c := corpus()
	for _, name := range []string{"one", "abab", "abcdef", "skewed", "mixed"} {
		d := c[name]
		if len(d) > 3000 {
			d = d[:3000]
		}
		for _, lvl := range []int{stdflate.NoCompression, stdflate.BestCompression, stdflate.HuffmanOnly} {
			z := compressStd(t, d, lvl, 0)
			for k := 0; k < len(z); k++ {
				out, err := InflateLimit(nil, z[:k], 1<<20)
				if err == nil {
					t.Fatalf("%s level %d: prefix %d/%d decoded without error (%d bytes)", name, lvl, k, len(z), len(out))
				}
				// Zero bytes are fed past the end, so a cut inside a block can
				// meet a corrupt symbol before the cut is noticed (libdeflate
				// does the same); any refusal is acceptable, success is not.
			}
		}
	}
}

// TestBuildTableRefusesATableTooSmallForItsSubtables: a complete code with
// codewords longer than the table's index width needs subtables; a table that
// cannot hold them is refused rather than overrun, and the right size builds.
func TestBuildTableRefusesATableTooSmallForItsSubtables(t *testing.T) {
	// Lengths 1..14 once, 15 twice: a complete code of 16 symbols.
	lens := make([]uint8, 16)
	for i := range 14 {
		lens[i] = uint8(i + 1)
	}
	lens[14], lens[15] = 15, 15
	results := make([]uint32, 16)
	sorted := make([]uint16, 16)
	small := make([]uint32, 1<<litTableBits+1)
	if err := buildTable(small, lens, results, litTableBits, maxCodeLen, sorted, false); !errors.Is(err, ErrHuffman) {
		t.Errorf("undersized table: err = %v, want ErrHuffman", err)
	}
	if err := buildTable(make([]uint32, litEnough), lens, results, litTableBits, maxCodeLen, sorted, false); err != nil {
		t.Errorf("table of litEnough entries: %v", err)
	}
}

// bothCodesBad is a dynamic header whose two codes are both refused, for
// different reasons.
func bothCodesBad() []byte {
	syms := make([]clSym, 256)
	syms = append(syms, clSym{sym: 2}, clSym{sym: 1}, clSym{sym: 1}, clSym{sym: 1})
	return craftDynamicHeader(257, 3, syms, func(*bitWriter) {})
}

// litOversubscribed is a dynamic header with three one-bit literal codes and a
// good offset code.
func litOversubscribed() []byte {
	syms := make([]clSym, 258)
	syms[0], syms[1], syms[256], syms[257] = clSym{sym: 1}, clSym{sym: 1}, clSym{sym: 1}, clSym{sym: 1}
	return craftDynamicHeader(257, 1, syms, func(*bitWriter) {})
}

// noOffsetCode is a dynamic block with no distance code whose first symbol is
// a length, followed by one bit and the end of the input.
func noOffsetCode() []byte {
	var syms []clSym
	for i := 0; i < 258; i++ {
		l := uint8(0)
		switch i {
		case 'a':
			l = 1
		case 256, 257:
			l = 2
		}
		syms = append(syms, clSym{sym: l})
	}
	syms = append(syms, clSym{sym: 0})
	return craftDynamicHeader(258, 1, syms, func(bw *bitWriter) {
		bw.writeBits(3, 2) // length symbol 257
		bw.writeBits(0, 1)
	})
}

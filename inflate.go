package deflate

import (
	"errors"
	"io"
)

// Errors returned by the decoder for malformed input.
// Each matches [ErrCorrupt].
var (
	ErrHeader     error = &corruptError{msg: "deflate: invalid block header (reserved BTYPE)"}
	ErrStored     error = &corruptError{msg: "deflate: corrupt stored block length"}
	ErrHuffman    error = &corruptError{msg: "deflate: invalid Huffman code"}
	ErrCodeLength error = &corruptError{msg: "deflate: invalid code-length sequence"}
	ErrDistance   error = &corruptError{msg: "deflate: distance too far back"}
)

// reader is the streaming DEFLATE decoder returned by NewReader.
type reader struct {
	src io.ByteReader

	// bit accumulator, filled LSB first.
	b  uint32
	nb uint

	// buf holds decoded bytes: [dropped | history | undelivered]. rpos is the
	// index of the next byte to hand to Read. Bytes before rpos that are older
	// than windowSize are periodically compacted away.
	buf  []byte
	rpos int

	litHuff  huffDecoder
	distHuff huffDecoder
	clHuff   huffDecoder // code-length code of a dynamic header, kept for reuse

	// yield is how much undelivered output may pile up before decoding stops
	// for Read: pendingLimit, which a sized reader lowers so that buf never
	// outgrows the buffer it was given.
	yield  int
	stored int // bytes of a stored block still to copy

	final   bool  // last block already started
	inBlock bool  // a Huffman block was interrupted to let Read drain buf
	eof     bool  // stream fully decoded
	err     error // sticky error
}

// pendingLimit is how much undelivered output a Huffman block may pile up
// before it yields to Read. A block has no size limit in the format and expands
// up to 1032:1 (a 258-byte match costs two bits), so decoding it in one go held
// ~1 GiB of output for every MiB of input even when the caller wanted one byte.
// A match is not split, so the buffer may pass this by at most maxMatch bytes.
const pendingLimit = 1 << 16

// yieldAt is the length of buf at which decoding stops for Read.
func (z *reader) yieldAt() int {
	return z.rpos + z.yield
}

// NewReader returns an io.ReadCloser that decompresses the raw DEFLATE (RFC
// 1951) stream read from r. It is the inverse of NewWriter and also reads
// streams produced by compress/flate. Close never returns an error; it exists
// so the reader satisfies io.ReadCloser.
//
// The decoder reads r in chunks, so it may read past the end of the stream, as
// compress/flate does when r is not an io.ByteReader. It reads exactly the
// bytes of the stream, leaving the rest for the caller (a gzip or zlib trailer,
// a following stream), when r is a *bufio.Reader, a *bytes.Reader or a
// *strings.Reader; any other io.ByteReader is read a byte at a time, slowly,
// for the same reason.
//
// The returned ReadCloser also implements [Resetter], so one reader can decode
// many streams without allocating.
func NewReader(r io.Reader) io.ReadCloser {
	return NewReaderDict(r, nil)
}

// newByteReader is the bit-at-a-time decoder, the only one that reads a bare
// io.ByteReader byte by byte and so never past the end of the stream.
func newByteReader(br io.ByteReader) *reader {
	return &reader{src: br, buf: make([]byte, 0, windowSize), yield: pendingLimit}
}

// Close drops undelivered output; later reads fail with errClosed, as the
// table decoder's do (io.EOF once the stream was read to its end).
func (z *reader) Close() error {
	z.rpos = len(z.buf)
	if z.err == nil {
		z.err = errClosed
	}
	return nil
}

// moreBits pulls one byte into the accumulator.
func (z *reader) moreBits() error {
	c, err := z.src.ReadByte()
	if err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return err
	}
	z.b |= uint32(c) << z.nb
	z.nb += 8
	return nil
}

// bits reads n (0..16) bits LSB first.
func (z *reader) bits(n uint) (uint32, error) {
	for z.nb < n {
		if err := z.moreBits(); err != nil {
			return 0, err
		}
	}
	v := z.b & (1<<n - 1)
	z.b >>= n
	z.nb -= n
	return v, nil
}

// decode reads one symbol using the count/symbol method.
func (z *reader) decode(h *huffDecoder) (int, error) {
	code, first, index := 0, 0, 0
	for l := 1; l <= maxCodeLen; l++ {
		if z.nb < 1 {
			if err := z.moreBits(); err != nil {
				return 0, err
			}
		}
		code |= int(z.b & 1)
		z.b >>= 1
		z.nb--
		count := int(h.count[l])
		if code-first < count {
			return int(h.symbol[index+code-first]), nil
		}
		index += count
		if index == len(h.symbol) {
			// No codeword is longer: the bits name nothing, and reading on
			// would report a cut where the stream is corrupt.
			break
		}
		first += count
		first <<= 1
		code <<= 1
	}
	return 0, ErrHuffman
}

// fixed Huffman decoders are shared across all readers.
var fixedLit, fixedDist huffDecoder

func init() {
	litLengths := make([]int, 288)
	for i := 0; i < 144; i++ {
		litLengths[i] = 8
	}
	for i := 144; i < 256; i++ {
		litLengths[i] = 9
	}
	for i := 256; i < 280; i++ {
		litLengths[i] = 7
	}
	for i := 280; i < 288; i++ {
		litLengths[i] = 8
	}
	_ = fixedLit.build(litLengths)
	distLengths := make([]int, 30)
	for i := range distLengths {
		distLengths[i] = 5
	}
	_ = fixedDist.build(distLengths)
}

// readBlockHeader begins a block and prepares Huffman decoders. It returns the
// block type (0 stored, 1 fixed, 2 dynamic).
func (z *reader) readBlock() error {
	hdr, err := z.bits(3)
	if err != nil {
		return err
	}
	z.final = hdr&1 == 1
	typ := hdr >> 1
	switch typ {
	case 0:
		return z.storedBlock()
	case 1:
		z.litHuff = fixedLit
		z.distHuff = fixedDist
		return z.huffmanBlock()
	case 2:
		if err := z.dynamicTables(); err != nil {
			return err
		}
		return z.huffmanBlock()
	default:
		return ErrHeader
	}
}

// storedBlock copies a type-0 block verbatim.
func (z *reader) storedBlock() error {
	// Discard bits up to the next byte boundary.
	z.b = 0
	z.nb = 0
	nlen := [4]byte{}
	for i := 0; i < 4; i++ {
		c, err := z.src.ReadByte()
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return err
		}
		nlen[i] = c
	}
	length := int(nlen[0]) | int(nlen[1])<<8
	comp := int(nlen[2]) | int(nlen[3])<<8
	if length^0xffff != comp {
		return ErrStored
	}
	z.stored = length
	return z.copyStored()
}

// copyStored copies what is left of a stored block, returning early, as
// huffmanBlock does, once yieldAt is reached.
func (z *reader) copyStored() error {
	n := min(z.stored, z.yieldAt()-len(z.buf))
	for i := 0; i < n; i++ {
		c, err := z.src.ReadByte()
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return err
		}
		z.buf = append(z.buf, c)
	}
	z.stored -= n
	return nil
}

// dynamicTables reads a type-2 block header and builds its Huffman decoders.
func (z *reader) dynamicTables() error {
	hlit, err := z.bits(5)
	if err != nil {
		return err
	}
	hdist, err := z.bits(5)
	if err != nil {
		return err
	}
	hclen, err := z.bits(4)
	if err != nil {
		return err
	}
	nlit := int(hlit) + 257
	ndist := int(hdist) + 1
	ncode := int(hclen) + 4

	var clLengths [numCodeLen]int
	for i := 0; i < ncode; i++ {
		v, err := z.bits(3)
		if err != nil {
			return err
		}
		clLengths[codeLengthOrder[i]] = int(v)
	}
	clHuff := &z.clHuff
	if err := clHuff.build(clLengths[:]); err != nil {
		return err
	}
	if err := clHuff.complete(false); err != nil {
		return err
	}

	// HLIT names at most 288 literal/length codes, HDIST at most 32 distance
	// codes. A local array, zeroed here: symbol 17 and 18 leave runs of zeros.
	var lengthsBuf [maxHuffSyms + 32]int
	lengths := lengthsBuf[:nlit+ndist]
	for n := 0; n < len(lengths); {
		sym, err := z.decode(clHuff)
		if err != nil {
			return err
		}
		switch {
		case sym < 16:
			lengths[n] = sym
			n++
		case sym == 16:
			if n == 0 {
				return ErrCodeLength
			}
			rep, err := z.bits(2)
			if err != nil {
				return err
			}
			cnt := int(rep) + 3
			if n+cnt > len(lengths) {
				return ErrCodeLength
			}
			prev := lengths[n-1]
			for i := 0; i < cnt; i++ {
				lengths[n] = prev
				n++
			}
		case sym == 17:
			rep, err := z.bits(3)
			if err != nil {
				return err
			}
			cnt := int(rep) + 3
			if n+cnt > len(lengths) {
				return ErrCodeLength
			}
			n += cnt
		default: // sym == 18
			rep, err := z.bits(7)
			if err != nil {
				return err
			}
			cnt := int(rep) + 11
			if n+cnt > len(lengths) {
				return ErrCodeLength
			}
			n += cnt
		}
	}
	// Distances first, the order of the table decoder: when both codes are bad,
	// the two report the same error.
	if err := z.distHuff.build(lengths[nlit:]); err != nil {
		return err
	}
	if err := z.distHuff.complete(true); err != nil {
		return err
	}
	if err := z.litHuff.build(lengths[:nlit]); err != nil {
		return err
	}
	return z.litHuff.complete(false)
}

// huffmanBlock decodes literals and back-references until end-of-block.
//
// It returns early, with z.inBlock set, once yieldAt is reached;
// fill resumes it, with the same tables, after Read has drained them.
func (z *reader) huffmanBlock() error {
	z.inBlock = false
	yieldAt := z.yieldAt()
	for {
		if len(z.buf) >= yieldAt {
			z.inBlock = true
			return nil
		}
		sym, err := z.decode(&z.litHuff)
		if err != nil {
			return err
		}
		switch {
		case sym < 256:
			z.buf = append(z.buf, byte(sym))
		case sym == endBlock:
			return nil
		default:
			if sym > 285 {
				return ErrHuffman
			}
			li := sym - 257
			extra, err := z.bits(uint(lengthExtra[li]))
			if err != nil {
				return err
			}
			length := int(lengthBase[li]) + int(extra)

			dsym, err := z.decode(&z.distHuff)
			if err != nil {
				return err
			}
			if dsym >= numDist {
				return ErrHuffman
			}
			dextra, err := z.bits(uint(distExtra[dsym]))
			if err != nil {
				return err
			}
			dist := int(distBase[dsym]) + int(dextra)
			if dist > len(z.buf) {
				return ErrDistance
			}
			start := len(z.buf) - dist
			for i := 0; i < length; i++ {
				z.buf = append(z.buf, z.buf[start+i])
			}
		}
	}
}

// fill decodes more blocks until at least some undelivered output exists or the
// stream ends.
func (z *reader) fill() {
	for z.rpos >= len(z.buf) && !z.eof && z.err == nil {
		var err error
		switch {
		case z.stored > 0:
			err = z.copyStored()
		case z.inBlock:
			err = z.huffmanBlock()
		case z.final:
			z.eof = true
			return
		default:
			err = z.readBlock()
		}
		if err != nil {
			z.err = err
			return
		}
	}
}

func (z *reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, z.err
	}
	if z.rpos >= len(z.buf) {
		z.fill()
	}
	if z.rpos >= len(z.buf) {
		if z.eof {
			return 0, io.EOF
		}
		return 0, z.err
	}
	n := copy(p, z.buf[z.rpos:])
	z.rpos += n
	z.compact()
	return n, nil
}

// compact drops delivered bytes that are older than the back-reference window.
func (z *reader) compact() {
	if z.rpos > windowSize && len(z.buf)-z.rpos < z.rpos {
		keep := len(z.buf) - windowSize
		if keep > z.rpos {
			keep = z.rpos
		}
		if keep > 0 {
			n := copy(z.buf, z.buf[keep:])
			z.buf = z.buf[:n]
			z.rpos -= keep
		}
	}
}

// Inflate decompresses a whole DEFLATE stream from src, appending the result to
// dst and returning the extended slice. The result grows by at most
// [DefaultMaxOutput] bytes; use [InflateLimit] for another ceiling.
func Inflate(dst, src []byte) ([]byte, error) {
	return InflateLimit(dst, src, DefaultMaxOutput)
}

// DefaultMaxOutput is the most bytes [Inflate] appends: 1 GiB. DEFLATE turns
// two bits into 258 bytes (a length-258, distance-1 match), so a megabyte of
// input legitimately expands to a gigabyte and only a ceiling bounds the result.
const DefaultMaxOutput = 1 << 30

// ErrTooLarge reports a stream that would decompress past the ceiling.
var ErrTooLarge = errors.New("deflate: decompressed size past the ceiling")

// InflateLimit is [Inflate] stopping with [ErrTooLarge] as soon as the stream
// would append more than maxOut bytes to dst; the bytes up to the ceiling are
// returned with the error. Decoding is incremental, so nothing past the ceiling
// is decoded, let alone allocated.
func InflateLimit(dst, src []byte, maxOut int) ([]byte, error) {
	out, _, err := inflateBuf(dst, src, maxOut)
	return out, err
}

// InflatePrefix is [InflateLimit] for a DEFLATE stream that is followed by
// something else, such as the Adler-32 of a zlib stream or the CRC-32 and size
// of a gzip member. It also returns n, the number of bytes of src the stream
// occupies (its last byte is partly used when the final block ends mid-byte);
// src[n:] is the trailer. n is meaningful only when err is nil.
func InflatePrefix(dst, src []byte, maxOut int) (out []byte, n int, err error) {
	return inflateBuf(dst, src, maxOut)
}

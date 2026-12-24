package deflate

import (
	"io"
	"unsafe"
)

const (
	// DefaultOutChunk is the output chunk of [NewReader], and the largest
	// [NewReaderSize] accepts.
	DefaultOutChunk = streamOutSize - windowSize
	// MinOutChunk is the smallest output chunk [NewReaderSize] uses.
	MinOutChunk = 1 << 12

	// maxSizedInSize bounds the input buffer of a sized reader.
	maxSizedInSize = 1 << 14

	// pageSize is what the runtime rounds an allocation over 32 KiB up to.
	pageSize = 1 << 13
)

// sizedState is the fixed state of a sized reader but for its buffer.
type sizedState struct {
	decompressor
	bufs streamBufs
}

// sizedShape clamps outChunk and gives the lengths of the input buffer and of
// the single allocation that holds it and the output buffer.
func sizedShape(outChunk int) (chunk, in, total int) {
	chunk = min(max(outChunk, MinOutChunk), DefaultOutChunk)
	in = min(chunk, maxSizedInSize)
	total = (in + windowSize + chunk + pageSize - 1) &^ (pageSize - 1)
	return chunk, in, total
}

// NewReaderSize is [NewReader] with a smaller fixed footprint, for a program
// that counts its memory: the reader decodes outChunk bytes of output at a
// time (on top of the 32 KiB window) instead of [DefaultOutChunk], and reads a
// source that does not lend its buffer in pieces of min(outChunk, 16 KiB)
// instead of 64 KiB. outChunk is clamped to [[MinOutChunk], [DefaultOutChunk]],
// so no value is refused.
//
// The buffers belong to the reader, not to a pool: they are allocated here,
// kept by [Resetter].Reset, which therefore allocates nothing, and freed with
// the reader. [ReaderFootprint] gives their size.
//
// A smaller chunk costs speed on streams whose output exceeds it, since the
// window is moved once per chunk; see the README for figures.
//
// The footprint does not cover a bare io.ByteReader (one that can neither seek
// nor lend a buffer with Peek), which is decoded a byte at a time by a decoder
// whose memory outChunk does not affect, so as to never read past the stream.
func NewReaderSize(r io.Reader, outChunk int) io.ReadCloser {
	chunk, in, total := sizedShape(outChunk)
	s := new(sizedState)
	b := make([]byte, total)
	s.bufs.in = b[:in:in]
	// The output buffer is exactly the window and a chunk; what rounding up to
	// whole pages leaves over is slack the runtime would not give back anyway.
	s.bufs.out = b[in : in+windowSize+chunk : in+windowSize+chunk]
	s.st.bufs, s.st.keep = &s.bufs, true
	s.Reset(r, nil)
	return &s.decompressor
}

// ReaderFootprint is the number of bytes of heap a reader made by
// NewReaderSize(r, outChunk) holds, from its creation until it is dropped,
// whatever it decodes: its buffers, decode tables and state. It does not count
// the source, a preset dictionary (copied into the window) or the decoder of a
// bare io.ByteReader (see [NewReaderSize]).
func ReaderFootprint(outChunk int) int {
	_, _, total := sizedShape(outChunk)
	return total + allocSize(int(unsafe.Sizeof(sizedState{})))
}

// allocSize is what the runtime takes from the heap for an object of n bytes
// holding pointers, n over 512 and at most 32 KiB: it adds an 8-byte header
// and rounds up to a size class, which append reveals.
func allocSize(n int) int {
	return cap(append([]byte(nil), make([]byte, n+8)...))
}

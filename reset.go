package deflate

import "io"

// Resetter resets a ReadCloser returned by [NewReader] or [NewReaderDict] to
// read a new stream from r, as if it were new, keeping its buffers. It has the
// method set of compress/flate's Resetter, so code written against that
// interface needs no change.
type Resetter interface {
	// Reset discards any buffered data and state and starts reading a new
	// stream from r, with dict as its preset dictionary (nil for none). It
	// always returns nil.
	Reset(r io.Reader, dict []byte) error
}

// NewReaderDict is [NewReader] with a preset dictionary: the stream may refer
// back into the last 32 KiB of dict as if dict had been decoded just before it.
// dict is copied; the caller may reuse it.
func NewReaderDict(r io.Reader, dict []byte) io.ReadCloser {
	z := new(decompressor)
	z.Reset(r, dict)
	return z
}

// decompressor is the io.ReadCloser and Resetter that NewReader returns. It
// picks, per stream, the decoder that reads its source exactly: the table
// decoder for most sources, the bit-at-a-time one for a bare io.ByteReader. A
// sized reader lends the latter its output buffer, so that it holds no memory
// beyond what it was made with.
type decompressor struct {
	slow bool
	st   streamReader
	by   reader
}

// minPeekBuffer is the smallest buffer a lending source (a *bufio.Reader) must
// have for the table decoder to read it exactly. The decoder asks to keep the
// input of a dynamic block header until the whole header is decoded: at most
// 17 bits of counts, 19×3 bits of code-length codes and 286+32 code lengths of
// 7+7 bits each, 567 bytes, plus the 8 bytes of the bit buffer. With a smaller
// buffer Peek fails with bufio.ErrBufferFull and the table decoder would have
// to read past the stream.
const minPeekBuffer = 1024

// exactByteSource reports whether r must be read one byte at a time to never
// read past the end of the stream: an io.ByteReader that can neither be seeked
// back nor lend a buffer of minPeekBuffer bytes.
func exactByteSource(r io.Reader) bool {
	if _, ok := r.(io.ByteReader); !ok {
		return false
	}
	if _, peek := r.(peeker); peek {
		sz, ok := r.(interface{ Size() int })
		return ok && sz.Size() < minPeekBuffer
	}
	_, seek := r.(io.Seeker)
	return !seek
}

func (z *decompressor) Reset(r io.Reader, dict []byte) error {
	if len(dict) > windowSize {
		dict = dict[len(dict)-windowSize:]
	}
	exact := exactByteSource(r)
	z.slow = exact
	if z.slow {
		z.st.Close() // parked: a pooled reader's buffers go back, its reads fail
		z.st.r, z.st.pk, z.st.sk = nil, nil, nil
		if z.st.keep { // a sized reader
			z.by.buf = z.st.bufs.out[:0]
		}
		// exactByteSource said io.ByteReader; were it wrong, br is nil and
		// the reader answers errClosed rather than crashing.
		br, _ := r.(io.ByteReader)
		z.by.reset(br, dict)
		if z.st.keep {
			z.by.yield = cap(z.by.buf) - windowSize - maxMatch
		}
	} else {
		z.by.reset(nil, nil)
		z.st.reset(r, dict)
	}
	return nil
}

func (z *decompressor) Read(p []byte) (int, error) {
	if z.slow {
		return z.by.Read(p)
	}
	return z.st.Read(p)
}

func (z *decompressor) Close() error {
	if z.slow {
		return z.by.Close()
	}
	return z.st.Close()
}

// reset makes z read a new stream from br; dict, at most windowSize bytes,
// is history the stream may refer back into.
func (z *reader) reset(br io.ByteReader, dict []byte) {
	buf := z.buf[:0]
	*z = reader{src: br, yield: pendingLimit}
	if br == nil {
		z.err = errClosed
		return // parked: the decompressor reads through the table decoder
	}
	if cap(buf) == 0 {
		buf = make([]byte, 0, windowSize)
	}
	z.buf = append(buf, dict...)
	z.rpos = len(z.buf)
}

// reset makes z read a new stream from r, keeping no state from the last one;
// dict, at most windowSize bytes, is history the stream may refer back into.
func (z *streamReader) reset(r io.Reader, dict []byte) {
	bufs, keep := z.bufs, z.keep
	*z = streamReader{r: r, bufs: bufs, keep: keep}
	if z.bufs == nil {
		z.bufs = streamPool.Get().(*streamBufs)
	}
	z.s.stream = true
	z.s.out = z.bufs.out
	z.s.limit = len(z.s.out)
	if pk, ok := r.(peeker); ok {
		z.pk = pk
	} else if _, ok := r.(io.ByteReader); ok {
		z.sk, _ = r.(io.Seeker)
	}
	n := copy(z.s.out, dict)
	z.s.op, z.rpos = n, n
}

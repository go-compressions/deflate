// Package zlib reads the zlib format (RFC 1950): a two-byte header, a deflate
// stream (RFC 1951) and the Adler-32 of the decoded data.
//
// Its API is compress/zlib's reading half, so a caller switches by changing the
// import path: [NewReader], [NewReaderDict], [Resetter], [ErrChecksum],
// [ErrDictionary] and [ErrHeader] behave as theirs. The differences are that a
// reader reset with [Resetter.Reset] allocates nothing, where compress/zlib
// allocates a new checksum (and a bufio.Reader for a source that is not an
// io.ByteReader) each time, and that a corrupt deflate stream fails with one of
// the sentinel errors of github.com/go-compressions/deflate (ErrHuffman,
// ErrDistance, ...) rather than a flate.CorruptInputError.
package zlib

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"

	"github.com/go-compressions/deflate"
)

var (
	// ErrChecksum is returned when the Adler-32 of the decoded data does not
	// match the stream's trailer.
	// It matches [deflate.ErrCorrupt].
	ErrChecksum error = corruptError("zlib: invalid checksum")
	// ErrDictionary is returned when the stream names a preset dictionary
	// other than the one given.
	ErrDictionary = errors.New("zlib: invalid dictionary")
	// ErrHeader is returned when the stream does not start with a valid zlib
	// header. It matches [deflate.ErrCorrupt].
	ErrHeader error = corruptError("zlib: invalid header")
)

// corruptError is a sentinel that matches deflate.ErrCorrupt.
type corruptError string

func (e corruptError) Error() string { return string(e) }

// Is reports whether e is a kind of target.
func (e corruptError) Is(target error) bool { return target == deflate.ErrCorrupt }

// Resetter resets a ReadCloser returned by [NewReader] or [NewReaderDict] to
// read a new stream from r, keeping its buffers.
type Resetter interface {
	// Reset discards any buffered data and state and reads the header of a
	// new stream from r, returning what NewReaderDict would.
	Reset(r io.Reader, dict []byte) error
}

const (
	cmDeflate = 8 // the compression method of RFC 1950 section 2.2
	maxCINFO  = 7 // log2(window size) - 8, at most a 32 KiB window
)

// NewReader reads the zlib stream in r. If r is not an io.ByteReader it is
// read through a bufio.Reader, which may read past the end of the stream.
// The ReadCloser also implements [Resetter].
func NewReader(r io.Reader) (io.ReadCloser, error) {
	return NewReaderDict(r, nil)
}

// NewReaderDict is [NewReader] with a preset dictionary, used only if the
// stream names it; a stream naming another one fails with [ErrDictionary].
func NewReaderDict(r io.Reader, dict []byte) (io.ReadCloser, error) {
	z := new(reader)
	if err := z.Reset(r, dict); err != nil {
		return nil, err
	}
	return z, nil
}

type reader struct {
	r       io.Reader     // the source, or own wrapping it
	own     *bufio.Reader // kept across resets for a source that is no io.ByteReader
	chunk   int           // NewReaderSize's output chunk; 0 for NewReader
	inflate io.ReadCloser
	adler   uint32
	err     error
	scratch [4]byte
}

func (z *reader) Reset(r io.Reader, dict []byte) error {
	z.err = nil
	z.adler = 1
	if _, ok := r.(io.ByteReader); ok {
		z.r = r
	} else {
		if z.own == nil {
			z.own = bufio.NewReader(r)
		} else {
			z.own.Reset(r)
		}
		z.r = z.own
	}
	if z.err = z.readFull(2); z.err != nil {
		return z.err
	}
	h := binary.BigEndian.Uint16(z.scratch[:2])
	if z.scratch[0]&0x0f != cmDeflate || z.scratch[0]>>4 > maxCINFO || h%31 != 0 {
		z.err = ErrHeader
		return z.err
	}
	haveDict := z.scratch[1]&0x20 != 0
	if haveDict {
		if z.err = z.readFull(4); z.err != nil {
			return z.err
		}
		if binary.BigEndian.Uint32(z.scratch[:4]) != update(1, dict) {
			z.err = ErrDictionary
			return z.err
		}
	} else {
		dict = nil
	}
	if z.inflate == nil {
		if z.chunk != 0 {
			z.inflate = deflate.NewReaderSize(z.r, z.chunk)
		} else {
			z.inflate = deflate.NewReader(z.r)
		}
	}
	z.inflate.(deflate.Resetter).Reset(z.r, dict)
	return nil
}

// readFull reads n bytes of header or trailer into scratch; an end of input
// there is an io.ErrUnexpectedEOF.
func (z *reader) readFull(n int) error {
	_, err := io.ReadFull(z.r, z.scratch[:n])
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return err
}

func (z *reader) Read(p []byte) (int, error) {
	if z.err != nil {
		return 0, z.err
	}
	n, err := z.inflate.Read(p)
	z.adler = update(z.adler, p[:n])
	if err != io.EOF {
		z.err = err
		return n, err
	}
	if z.err = z.readFull(4); z.err != nil {
		return n, z.err
	}
	if binary.BigEndian.Uint32(z.scratch[:4]) != z.adler {
		z.err = ErrChecksum
		return n, z.err
	}
	z.err = io.EOF
	return n, io.EOF
}

// Close does not close the source. It returns the error that stopped the
// stream, if any other than io.EOF; the checksum is verified only by reading
// to io.EOF.
func (z *reader) Close() error {
	if z.err != nil && z.err != io.EOF {
		return z.err
	}
	z.err = z.inflate.Close()
	return z.err
}

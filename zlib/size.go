package zlib

import (
	"io"
	"unsafe"

	"github.com/go-compressions/deflate"
)

// NewReaderSize is [NewReader] over a [deflate.NewReaderSize] reader: the
// fixed footprint is smaller, [ReaderFootprint] gives it, and Reset keeps the
// size. outChunk is clamped as deflate.NewReaderSize does.
//
// A source that is not an io.ByteReader is wrapped, as by NewReader, in a
// bufio.Reader, which adds its 4 KiB buffer to the footprint and may read past
// the end of the stream.
func NewReaderSize(r io.Reader, outChunk int) (io.ReadCloser, error) {
	// max keeps a non-positive size from meaning "not sized" below.
	z := &reader{chunk: max(outChunk, deflate.MinOutChunk)}
	if err := z.Reset(r, nil); err != nil {
		return nil, err
	}
	return z, nil
}

// ReaderFootprint is the number of bytes of heap a reader made by
// NewReaderSize(r, outChunk) holds, for a source that is an io.ByteReader:
// this package's state and [deflate.ReaderFootprint].
func ReaderFootprint(outChunk int) int {
	// Under 512 bytes the runtime adds no header: the size class is that of
	// the struct.
	n := int(unsafe.Sizeof(reader{}))
	return deflate.ReaderFootprint(outChunk) + cap(append([]byte(nil), make([]byte, n)...))
}

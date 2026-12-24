package deflate

import "errors"

// ErrCorrupt is what every error reporting a malformed stream matches:
// errors.Is(err, ErrCorrupt) is true for [ErrHeader], [ErrStored],
// [ErrHuffman], [ErrCodeLength], [ErrDistance] and the over-subscribed Huffman
// code (which also matches ErrHuffman), and for the ErrHeader and ErrChecksum
// of the zlib package.
//
// It does not match what is not evidence of malformed bytes: an error of the
// underlying source, which is passed through unchanged (a source that is itself
// a decompressor keeps its own classification); io.ErrUnexpectedEOF,
// the end of the input inside a stream, which a source cut short (a partial
// download, a file still being written) produces from good bytes and which a
// source may also return itself; [ErrTooLarge], a limit of the caller; and
// zlib's ErrDictionary, a dictionary other than the one the stream names. A
// caller for whom a truncated stream is corrupt tests for both.
var ErrCorrupt = errors.New("deflate: corrupt stream")

// corruptError is a sentinel that matches ErrCorrupt, and also when set.
type corruptError struct {
	msg  string
	also error
}

func (e *corruptError) Error() string { return e.msg }

// Is reports whether e is a kind of target.
func (e *corruptError) Is(target error) bool {
	return target == ErrCorrupt || (e.also != nil && target == e.also)
}

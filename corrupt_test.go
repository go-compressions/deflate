package deflate

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

// decodePaths is every way the package decodes a stream: the whole-buffer
// decoder, and NewReader and NewReaderSize over the table decoder and over the
// bit-at-a-time one.
func decodePaths(src []byte) map[string]func() error {
	drain := func(r io.Reader) error {
		_, err := io.ReadAll(io.LimitReader(r, 1<<20))
		return err
	}
	return map[string]func() error{
		"Inflate":        func() error { _, err := Inflate(nil, src); return err },
		"NewReader":      func() error { return drain(NewReader(bytes.NewReader(src))) },
		"NewReader/bare": func() error { return drain(NewReader(&bare{data: src})) },
		"sized":          func() error { return drain(NewReaderSize(bytes.NewReader(src), MinOutChunk)) },
		"sized/plain": func() error {
			return drain(NewReaderSize(plainReader{bytes.NewReader(src)}, MinOutChunk))
		},
		"sized/bare": func() error { return drain(NewReaderSize(&bare{data: src}, MinOutChunk)) },
	}
}

// TestErrCorruptEveryPath: every malformed stream matches ErrCorrupt and keeps
// matching its own sentinel; a truncated one does not.
func TestErrCorruptEveryPath(t *testing.T) {
	for _, c := range errorCases() {
		corrupt := c.want != io.ErrUnexpectedEOF
		for path, decode := range decodePaths(c.src) {
			err := decode()
			if err == nil || errors.Is(err, ErrCorrupt) != corrupt {
				t.Errorf("%s, %s: err = %v, corrupt should be %v", c.name, path, err, corrupt)
			}
			if !corrupt && err != io.ErrUnexpectedEOF {
				t.Errorf("%s, %s: err = %v, want io.ErrUnexpectedEOF", c.name, path, err)
			}
		}
	}
}

func TestErrCorruptSentinels(t *testing.T) {
	for _, err := range []error{ErrHeader, ErrStored, ErrHuffman, ErrCodeLength, ErrDistance, errOversubscribed} {
		if !errors.Is(err, ErrCorrupt) || !errors.Is(err, err) || err.Error() == "" {
			t.Errorf("%v does not classify as corrupt", err)
		}
	}
	if !errors.Is(errOversubscribed, ErrHuffman) {
		t.Error("errOversubscribed does not match ErrHuffman")
	}
	if errors.Is(ErrHeader, ErrHuffman) || errors.Is(ErrHeader, io.ErrUnexpectedEOF) || errors.Is(ErrCorrupt, ErrHeader) {
		t.Error("sentinels match each other")
	}
	for _, err := range []error{ErrTooLarge, io.ErrUnexpectedEOF, errBoom} {
		if errors.Is(err, ErrCorrupt) {
			t.Errorf("%v classifies as corrupt", err)
		}
	}
}

// TestSourceErrorsAreNotCorrupt: what the source returns reaches the caller as
// it is, whatever the point of the stream it interrupts.
func TestSourceErrorsAreNotCorrupt(t *testing.T) {
	z := compressStd(t, bytes.Repeat([]byte("abcdefgh"), 2000), 6, 0)
	for cut := 0; cut < len(z); cut += 5 {
		for _, src := range []io.Reader{
			&errByteReader{data: z[:cut]},
			io.MultiReader(bytes.NewReader(z[:cut]), &failingReader{}),
		} {
			_, err := io.ReadAll(NewReaderSize(src, MinOutChunk))
			if !errors.Is(err, errBoom) || errors.Is(err, ErrCorrupt) {
				t.Fatalf("cut %d, %T: err = %v, want the source's", cut, src, err)
			}
		}
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errBoom }

//go:build zlibref

package zlibref

/*
#cgo LDFLAGS: -lz
#include <stdlib.h>
#include <zlib.h>

static z_stream *zr_new(void) {
	z_stream *s = calloc(1, sizeof(z_stream));
	if (s == NULL) return NULL;
	if (inflateInit(s) != Z_OK) { free(s); return NULL; }
	return s;
}

static void zr_free(z_stream *s) {
	inflateEnd(s);
	free(s);
}

// zr_inflate_all decodes count consecutive zlib streams from in[0:n], each
// one into buf (reused, as a reader's caller would), and returns 0, or the
// 1-based index of the stream that failed.
static int zr_inflate_all(z_stream *s, unsigned char *in, size_t n, int count,
                          unsigned char *buf, size_t cap) {
	size_t off = 0;
	for (int i = 0; i < count; i++) {
		if (inflateReset(s) != Z_OK) return i + 1;
		s->next_in = in + off;
		s->avail_in = (uInt)(n - off);
		int ret;
		do {
			s->next_out = buf;
			s->avail_out = (uInt)cap;
			ret = inflate(s, Z_NO_FLUSH);
		} while (ret == Z_OK);
		if (ret != Z_STREAM_END) return i + 1;
		off = n - s->avail_in;
	}
	return 0;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"unsafe"
)

// Decoder holds one C z_stream, reset before every stream.
type Decoder struct{ s *C.z_stream }

// New allocates a Decoder; Close frees it.
func New() (*Decoder, error) {
	s := C.zr_new()
	if s == nil {
		return nil, errors.New("zlibref: inflateInit failed")
	}
	return &Decoder{s: s}, nil
}

// Close frees the C state.
func (d *Decoder) Close() {
	if d.s != nil {
		C.zr_free(d.s)
		d.s = nil
	}
}

// InflateAll decodes count consecutive zlib streams from pack, each into buf.
func (d *Decoder) InflateAll(pack []byte, count int, buf []byte) error {
	if len(pack) == 0 || len(buf) == 0 {
		return errors.New("zlibref: empty pack or buffer")
	}
	if r := C.zr_inflate_all(d.s, (*C.uchar)(unsafe.Pointer(&pack[0])), C.size_t(len(pack)),
		C.int(count), (*C.uchar)(unsafe.Pointer(&buf[0])), C.size_t(len(buf))); r != 0 {
		return fmt.Errorf("zlibref: stream %d failed", int(r))
	}
	return nil
}

// Version is the C library's zlibVersion().
func Version() string { return C.GoString(C.zlibVersion()) }

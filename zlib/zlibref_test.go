//go:build zlibref

package zlib

import (
	"testing"

	"github.com/go-compressions/deflate/internal/zlibref"
)

// With -tags zlibref, BenchmarkSmallStreams gains a third column, the C zlib
// decoding the same pack, run in the same invocation as the two Go readers so
// the rounds interleave.
func init() {
	cReference = func(b *testing.B, pack []byte, count int, buf []byte) {
		d, err := zlibref.New()
		if err != nil {
			b.Fatal(err)
		}
		defer d.Close()
		b.Logf("C zlib %s", zlibref.Version())
		for b.Loop() {
			if err := d.InflateAll(pack, count, buf); err != nil {
				b.Fatal(err)
			}
		}
	}
}

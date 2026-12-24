package zlib_test

import (
	"bytes"
	stdzlib "compress/zlib"
	"fmt"
	"io"

	"github.com/go-compressions/deflate/zlib"
)

func ExampleNewReaderSize() {
	var src bytes.Buffer
	w := stdzlib.NewWriter(&src)
	w.Write([]byte("hello, hello, hello"))
	w.Close()

	// The zlib reader reads the stream header at once, so it can fail.
	zr, err := zlib.NewReaderSize(&src, 32<<10)
	if err != nil {
		fmt.Println(err)
		return
	}
	out, err := io.ReadAll(zr)
	fmt.Println(string(out), err)
	// Output: hello, hello, hello <nil>
}

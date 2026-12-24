package deflate_test

import (
	"bytes"
	"fmt"
	"io"

	"github.com/go-compressions/deflate"
)

func ExampleNewReaderSize() {
	src := bytes.NewReader(deflate.Deflate(nil, []byte("hello, hello, hello")))

	r := deflate.NewReaderSize(src, 32<<10)
	out, err := io.ReadAll(r)
	fmt.Println(string(out), err)
	fmt.Println(deflate.ReaderFootprint(32<<10) < 128<<10)
	// Output:
	// hello, hello, hello <nil>
	// true
}

package gitcorpus

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

var errBoom = errors.New("boom")

// TestParseBatch: well-formed output gives the bodies not larger than
// maxSize; every malformed or failing input is an error, never a panic, a
// silent stop or an allocation of what a header claims.
func TestParseBatch(t *testing.T) {
	two := "1111 blob 3\nabc\n2222 tree 6\nabcdef\n"
	for _, c := range []struct {
		name string
		in   io.Reader
		max  int
		want []string
		err  error // nil: success; errBoom: that error; errAny: any error
	}{
		{"empty", strings.NewReader(""), 10, nil, nil},
		{"both kept", strings.NewReader(two), 10, []string{"abc", "abcdef"}, nil},
		{"larger one skipped", strings.NewReader(two), 5, []string{"abc"}, nil},
		{"empty body", strings.NewReader("3333 blob 0\n\n"), 10, []string{""}, nil},
		{"header cut short", strings.NewReader("1111 blob 3"), 10, nil, errAny},
		{"missing object", strings.NewReader("1111 missing\n"), 10, nil, errAny},
		// Atoi gives 0 with its error: the "\n" would be a valid empty body,
		// so without the guard this case answers one object instead of an
		// error.
		{"size not a number", strings.NewReader("1111 blob x\n\n"), 10, nil, errAny},
		{"negative size", strings.NewReader("1111 blob -1\n"), 10, nil, errAny},
		{"huge size", strings.NewReader("1111 blob 9223372036854775806\nabc\n"), 10, nil, errAny},
		{"largest size, +1 wraps", strings.NewReader("1111 blob 9223372036854775807\nabc\n"), 10, nil, errAny},
		{"body cut short", strings.NewReader("1111 blob 5\nab"), 10, nil, errAny},
		{"no newline after body", strings.NewReader("1111 blob 2\nabX"), 10, nil, errAny},
		{"header read fails", iotest.ErrReader(errBoom), 10, nil, errBoom},
		{"body read fails", io.MultiReader(strings.NewReader("1111 blob 5\nab"), iotest.ErrReader(errBoom)), 10, nil, errBoom},
	} {
		objs, err := parseNoPanic(c.in, c.max)
		switch {
		case c.err == nil && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.err == errAny && err == nil, c.err == errBoom && !errors.Is(err, errBoom):
			t.Errorf("%s: error %v, want %v", c.name, err, c.err)
		}
		if err != nil {
			if objs != nil {
				t.Errorf("%s: %d objects beside error %v", c.name, len(objs), err)
			}
			continue
		}
		if len(objs) != len(c.want) {
			t.Errorf("%s: %d objects, want %d", c.name, len(objs), len(c.want))
			continue
		}
		for i, o := range objs {
			if string(o) != c.want[i] {
				t.Errorf("%s: object %d = %q, want %q", c.name, i, o, c.want[i])
			}
		}
	}
}

var errAny = errors.New("any error")

// parseNoPanic turns a panic of parseBatch into an error that no case
// expects, so a malformed header that crashes the parser fails one case by
// an assertion instead of taking the whole test binary down.
func parseNoPanic(r io.Reader, maxSize int) (objs [][]byte, err error) {
	defer func() {
		if p := recover(); p != nil {
			// Non-nil objects beside an error fail every case.
			objs, err = [][]byte{}, fmt.Errorf("parseBatch panicked: %v", p)
		}
	}()
	return parseBatch(r, maxSize)
}

// TestFromRepoFails: a git that cannot run, or a directory that is no
// repository, is an error.
func TestFromRepoFails(t *testing.T) {
	defer func(g string) { gitBin = g }(gitBin)
	gitBin = filepath.Join(t.TempDir(), "no-such-git")
	if objs, err := FromRepo(t.TempDir(), 10); err == nil || objs != nil {
		t.Errorf("missing git: %d objects, error %v; want an error", len(objs), err)
	}
	gitBin = "git"
	if _, err := exec.LookPath(gitBin); err != nil {
		t.Skip("no git on this host:", err)
	}
	if objs, err := FromRepo(filepath.Join(t.TempDir(), "absent"), 10); err == nil || objs != nil {
		t.Errorf("no repository: %d objects, error %v; want an error", len(objs), err)
	}
}

// TestFromRepo reads back the one object written into a new repository.
func TestFromRepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on this host:", err)
	}
	dir := t.TempDir()
	body := filepath.Join(dir, "body")
	if err := os.WriteFile(body, []byte("hello gitcorpus\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "hash-object", "-w", body}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	objs, err := FromRepo(dir, 1<<10)
	if err != nil || len(objs) != 1 || string(objs[0]) != "hello gitcorpus\n" {
		t.Fatalf("%q, error %v; want the one object", objs, err)
	}
}

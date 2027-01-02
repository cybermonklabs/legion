package dispatchcli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clikit"
)

type countingReader struct {
	io.Reader
	count int64
}

func (r *countingReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.count += int64(n)
	return n, err
}

func TestReadFileBounds(t *testing.T) {
	for _, pair := range []struct {
		flag  string
		limit int64
	}{
		{"query-file", 1048576},
		{"body-file", 27262976},
	} {
		for _, extra := range []int64{0, 1, 2} {
			length := pair.limit + extra
			t.Run(fmt.Sprintf("%s/%d", pair.flag, length), func(t *testing.T) {
				file, err := os.CreateTemp(t.TempDir(), "input")
				if err != nil {
					t.Fatal(err)
				}
				name := file.Name()
				if err := file.Truncate(length); err != nil {
					t.Fatal(err)
				}
				if err := file.Close(); err != nil {
					t.Fatal(err)
				}
				for _, path := range []string{name, "-"} {
					input, err := os.Open(name)
					if err != nil {
						t.Fatal(err)
					}
					reader := &countingReader{Reader: input}
					files := fileReader{stdin: reader, open: func(got string) (io.ReadCloser, error) {
						if got != name {
							t.Fatalf("Opened %q, want %q", got, name)
						}
						return struct {
							io.Reader
							io.Closer
						}{reader, input}, nil
					}}
					got, readErr := files.readFile(pair.flag, path, pair.limit)
					input.Close()
					if reader.count != min(length, pair.limit+1) {
						t.Errorf("Read %d bytes from %q", reader.count, path)
					}
					if extra == 0 {
						if readErr != nil || int64(len(got)) != pair.limit {
							t.Errorf("At the limit: %d bytes, %v", len(got), readErr)
						}
						continue
					}
					var failure *clikit.CommandError
					if !errors.As(readErr, &failure) || failure.Exit != 2 || !strings.Contains(strings.Join(failure.Problem.Problems, " "), fmt.Sprintf("%d", pair.limit)) || !strings.Contains(strings.Join(failure.Problem.Problems, " "), "--"+pair.flag) {
						t.Errorf("Over the limit: %#v", readErr)
					}
				}
			})
		}
	}
}

func TestReadTextReportsStdinPathsAndEncoding(t *testing.T) {
	for _, path := range []string{"/dev/stdin", "/dev/fd/0", "/proc/self/fd/0"} {
		t.Run(filepath.Base(filepath.Dir(path))+"/"+filepath.Base(path), func(t *testing.T) {
			files := fileReader{}
			_, err := ReadTextValue("query", path, "", files.readFile)
			var refusal *clikit.CommandError
			if !errors.As(err, &refusal) || refusal.Exit != 2 || !strings.Contains(strings.Join(refusal.Problem.Problems, " "), "--query-file -") {
				t.Fatalf("Inline %q: %#v", path, err)
			}
			for _, text := range []string{"read " + path, path + " is stdin", "read " + path + " instead"} {
				got, err := ReadTextValue("query", text, "", files.readFile)
				if err != nil || got != text {
					t.Errorf("Prose %q: %q, %v", text, got, err)
				}
			}
		})
	}
	for _, test := range []struct{ input, code string }{{"zero\x00byte", "NUL_CHARACTER"}, {"bad\xffbytes", "INVALID_UTF8"}} {
		for _, path := range []string{"", "-"} {
			files := fileReader{stdin: strings.NewReader(test.input)}
			_, err := ReadTextValue("query", test.input, path, files.readFile)
			var refusal *clikit.CommandError
			if !errors.As(err, &refusal) || refusal.Exit != 1 || refusal.Problem.Code != test.code {
				t.Errorf("Text %q via %q: %#v", test.input, path, err)
			}
		}
	}
	for _, path := range []string{"", "-"} {
		input := "a\x00\xff\xffz\x00"
		files := fileReader{stdin: strings.NewReader(input)}
		got, err := ReadTextValue("observed", input, path, files.readFile)
		if err != nil || got != "a���z�" {
			t.Errorf("Observed text via %q = %q, %v", path, got, err)
		}
	}
}

func TestReadTextRefusesABareDash(t *testing.T) {
	for _, flag := range []string{"run", "--body", "observed"} {
		name := "--" + strings.TrimPrefix(flag, "--")
		want := name + ` - sends the one character "-". ` + name + "-file <path> reads " + name + " from a file, and " + name + "-file - reads it from stdin. One flag of a call may read stdin."
		_, err := ReadTextValue(flag, "-", "", fileReader{stdin: strings.NewReader("stdin text")}.readFile)
		var refusal *clikit.CommandError
		if !errors.As(err, &refusal) || refusal.Exit != 2 || len(refusal.Problem.Problems) != 1 || refusal.Problem.Problems[0] != want {
			t.Errorf("Inline - for %s: %#v", flag, err)
		}
	}
	if got, err := ReadTextValue("run", "", "-", fileReader{stdin: strings.NewReader("stdin text")}.readFile); err != nil || got != "stdin text" {
		t.Errorf("--run-file - = %q, %v", got, err)
	}
	for _, text := range []string{"--", "- ", " -", "-x", "a - b"} {
		if got, err := ReadTextValue("run", text, "", fileReader{}.readFile); err != nil || got != text {
			t.Errorf("Inline %q = %q, %v", text, got, err)
		}
	}
}

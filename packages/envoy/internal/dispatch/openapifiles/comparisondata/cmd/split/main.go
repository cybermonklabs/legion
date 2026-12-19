// Command split runs the retained old Go openapifiles.Split of R44 row N-7112-4 on an OpenAPI
// document read from stdin and writes the resulting map of relative file paths to UTF-8 contents
// as JSON on stdout, so the TypeScript comparison test invokes the real old Go Split via `go run`.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/internal/dispatch/openapifiles/sameoutput"
)

func main() {
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintf(os.Stderr, "split: read stdin: %v\n", err)
		os.Exit(1)
	}
	files, err := sameoutput.Split(data)
	if err != nil {
		fmt.Fprintf(os.Stderr, "split: %v\n", err)
		os.Exit(1)
	}
	out := make(map[string]string, len(files))
	for name, body := range files {
		out[filepath.ToSlash(name)] = string(body)
	}
	if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
		fmt.Fprintf(os.Stderr, "split: encode output: %v\n", err)
		os.Exit(1)
	}
}

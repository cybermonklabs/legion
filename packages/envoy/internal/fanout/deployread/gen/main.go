// Command gen writes the deploy read's recorded windows (internal/fanout/deployread/cases) into the
// directory it is given, in place of everything that directory held:
//
//	go -C packages/envoy run ./internal/fanout/deployread/gen internal/fanout/deployread/testdata/windows
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/sjawhar/envoy/internal/fanout/deployread/cases"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: gen <directory of the recorded windows>")
		os.Exit(2)
	}
	if err := write(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

// write puts the windows in a fresh directory beside dir first, so a generator that fails leaves
// dir as it was.
func write(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	fresh, err := os.MkdirTemp(filepath.Dir(dir), filepath.Base(dir)+".")
	if err != nil {
		return err
	}
	if err := cases.Write(fresh); err != nil {
		return errors.Join(err, os.RemoveAll(fresh))
	}
	if err := os.Chmod(fresh, 0o755); err != nil {
		return errors.Join(err, os.RemoveAll(fresh))
	}
	if err := os.RemoveAll(dir); err != nil {
		return errors.Join(err, os.RemoveAll(fresh))
	}
	return os.Rename(fresh, dir)
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/provenance"
)

func execute(ctx context.Context, args []string, stdout io.Writer) error {
	options := provenance.Options{}
	for len(args) > 0 && strings.HasPrefix(args[0], "--") {
		switch args[0] {
		case "--no-lazy-fetch":
			ctx = gitx.WithoutLazyFetch(ctx)
			args = args[1:]
		case "--mode", "--head", "--scan-root":
			if len(args) < 2 || args[1] == "" || strings.HasPrefix(args[1], "--") {
				return fmt.Errorf("%s requires a value", args[0])
			}
			switch args[0] {
			case "--mode":
				options.Mode = args[1]
			case "--head":
				options.Head = args[1]
			case "--scan-root":
				options.ScanRoot = args[1]
			}
			args = args[2:]
		default:
			return fmt.Errorf("unknown option %s", args[0])
		}
	}
	if len(args) < 3 {
		return fmt.Errorf("usage: crossing-provenance [--no-lazy-fetch] [--mode head|merged-range] [--head <commit>] [--scan-root <path>] <checkout> <base> <list path>...")
	}
	document, err := provenance.Read(ctx, args[0], args[1], args[2:], options)
	if err != nil {
		return err
	}
	return json.NewEncoder(stdout).Encode(document)
}

func main() {
	if err := execute(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "crossing-provenance: "+err.Error())
		os.Exit(1)
	}
}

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
	if len(args) > 0 && args[0] == "--no-lazy-fetch" {
		ctx = gitx.WithoutLazyFetch(ctx)
		args = args[1:]
	}
	if len(args) < 3 || strings.HasPrefix(args[0], "--") {
		return fmt.Errorf("usage: crossing-provenance [--no-lazy-fetch] <checkout> <base> <list path>...")
	}
	document, err := provenance.Read(ctx, args[0], args[1], args[2:])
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

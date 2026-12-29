package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"

	"github.com/sjawhar/legion/tools/reuse/proof"
	"github.com/sjawhar/legion/tools/reuse/proof/enum"
)

const (
	codeAgree    = 0
	codeDisagree = 1
	codeError    = 2
	codeUnknown  = 3
)

var errUnknownLines = errors.New("the golden oracle does not hold every line of the bound")

func checkAgainstGolden(goldenPath, unknownOut string, out io.Writer) (code int) {
	if goldenPath == "" {
		fmt.Fprintln(out, "-check reads the golden oracle named by -oracle")
		return codeError
	}
	golden, err := ReadGolden(goldenPath)
	if err != nil {
		fmt.Fprintln(out, err)
		return codeError
	}
	defer func() {
		if panicked := recover(); panicked != nil {
			fmt.Fprintf(out, "the enumeration panicked: %v\n%s", panicked, debug.Stack())
			code = codeDisagree
		}
	}()
	walker, err := enum.New()
	if err != nil {
		fmt.Fprintf(out, "the records of the bound: %v\n", err)
		return codeDisagree
	}
	var unknown []string
	seen, err := walker.Compare(enum.WholeBound, golden.Lines, func(lines []string) ([]enum.Outcome, error) {
		if len(lines) == 0 {
			return nil, nil
		}
		unknown = lines
		return nil, errUnknownLines
	})
	switch {
	case errors.Is(err, errUnknownLines):
		if err := writeUnknown(unknownOut, unknown, out); err != nil {
			fmt.Fprintln(out, err)
			return codeError
		}
		fmt.Fprintf(out, "the golden oracle does not hold %d lines of the bound\n", len(unknown))
		return codeUnknown
	case err != nil:
		fmt.Fprintf(out, "after %d of %d requests: %v\n", seen.Requests, enum.Product, err)
		return codeDisagree
	}
	fmt.Fprintf(out, "%d requests, %d lines, 0 disagreements\n", seen.Requests, len(golden.Lines))
	return codeAgree
}

func writeUnknown(path string, lines []string, out io.Writer) error {
	if path == "" {
		for _, line := range lines {
			fmt.Fprintf(out, "unknown line %q\n", line)
		}
		return nil
	}
	return os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func readUnknown(path string) ([]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var lines []string
	for line := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines, nil
}

// LeanOracle is the proved rule, built once per run and asked for the lines a golden does not hold.
type LeanOracle struct {
	dir    string
	oracle *proof.Oracle
}

func buildLeanOracle(ctx context.Context, dir string) (*LeanOracle, error) {
	sources, work := dir+"/lean", dir+"/olean"
	if err := proof.MaterializeSources(sources); err != nil {
		return nil, err
	}
	built, err := proof.Build(ctx, sources, work)
	if err != nil {
		return nil, err
	}
	return &LeanOracle{dir: dir, oracle: proof.NewOracle(built)}, nil
}

// Outcomes answers each line with the proved rule.
func (l *LeanOracle) Outcomes(ctx context.Context, lines []string) ([]enum.Outcome, error) {
	return l.oracle.Outcomes(ctx, lines)
}

func buildGolden(ctx context.Context, oracle *LeanOracle) (Golden, error) {
	walker, err := enum.New()
	if err != nil {
		return Golden{}, fmt.Errorf("the records of the bound: %w", err)
	}
	seen, err := walker.Compare(enum.WholeBound, nil, func(lines []string) ([]enum.Outcome, error) {
		return oracle.Outcomes(ctx, lines)
	})
	if err != nil {
		return Golden{}, fmt.Errorf("after %d of %d requests: %w", seen.Requests, enum.Product, err)
	}
	return Golden{Product: enum.Product, Lines: seen.Proved}, nil
}

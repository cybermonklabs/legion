package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/tools/reuse/proof/enum"
)

// Golden is the outcome the proved rule gives every line of the bound, with the declared size of
// the bound it was built for. A checker reads one and compares the shipped decision against it,
// so a mutant costs a Go compile and a walk and no Lean build.
type Golden struct {
	Product int
	Lines   map[string]enum.Outcome
}

const goldenMark = "reuse-mutation-oracle 1"

// WriteGolden writes a golden oracle: a header holding the SHA-256 of the body, the declared size
// of the bound and the count of lines, then one `<outcome>` tab `<line>` record per line, sorted.
func WriteGolden(path string, golden Golden) error {
	body, err := goldenBody(golden.Lines)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(body)
	var out bytes.Buffer
	fmt.Fprintf(&out, "%s\nproduct %d\nlines %d\nsha256 %s\n", goldenMark, golden.Product, len(golden.Lines), hex.EncodeToString(sum[:]))
	out.Write(body)
	return os.WriteFile(path, out.Bytes(), 0o644)
}

func goldenBody(lines map[string]enum.Outcome) ([]byte, error) {
	var body bytes.Buffer
	for _, line := range slices.Sorted(maps.Keys(lines)) {
		if strings.ContainsRune(line, '\n') {
			return nil, fmt.Errorf("the line %q holds a newline, which a golden record cannot carry", line)
		}
		token, err := outcomeToken(lines[line])
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&body, "%s\t%s\n", token, line)
	}
	return body.Bytes(), nil
}

func outcomeToken(outcome enum.Outcome) (string, error) {
	if !outcome.Reuse {
		if outcome.Result != "" {
			return "", fmt.Errorf("the outcome %+v runs the unit and names a result", outcome)
		}
		return "run", nil
	}
	return "reuse:" + outcome.Result, nil
}

func parseOutcome(token string) (enum.Outcome, error) {
	if token == "run" {
		return enum.Outcome{}, nil
	}
	result, ok := strings.CutPrefix(token, "reuse:")
	if !ok {
		return enum.Outcome{}, fmt.Errorf("a golden record names the outcome %q", token)
	}
	return enum.Outcome{Reuse: true, Result: result}, nil
}

// ReadGolden reads a golden oracle and refuses one whose body does not hash to the header's
// SHA-256, whose declared size of the bound is not the one this binary enumerates, or whose body
// does not hold the count of lines the header declares.
func ReadGolden(path string) (Golden, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Golden{}, err
	}
	header, body, err := splitGolden(data)
	if err != nil {
		return Golden{}, fmt.Errorf("%s: %w", path, err)
	}
	if sum := sha256.Sum256(body); !bytes.Equal(sum[:], header.sum) {
		return Golden{}, fmt.Errorf("%s: the body hashes to %s, the header declares %s",
			path, hex.EncodeToString(sum[:]), hex.EncodeToString(header.sum))
	}
	if header.product != enum.Product {
		return Golden{}, fmt.Errorf("%s: the golden was built for a bound of %d requests, this binary enumerates %d",
			path, header.product, enum.Product)
	}
	lines := map[string]enum.Outcome{}
	for record := range strings.SplitSeq(strings.TrimSuffix(string(body), "\n"), "\n") {
		if record == "" {
			continue
		}
		token, line, found := strings.Cut(record, "\t")
		if !found {
			return Golden{}, fmt.Errorf("%s: the record %q names no line", path, record)
		}
		outcome, err := parseOutcome(token)
		if err != nil {
			return Golden{}, fmt.Errorf("%s: %w", path, err)
		}
		if _, held := lines[line]; held {
			return Golden{}, fmt.Errorf("%s: the line %q is held twice", path, line)
		}
		lines[line] = outcome
	}
	if len(lines) != header.lines {
		return Golden{}, fmt.Errorf("%s: the body holds %d lines, the header declares %d", path, len(lines), header.lines)
	}
	return Golden{Product: header.product, Lines: lines}, nil
}

type goldenHeader struct {
	product int
	lines   int
	sum     []byte
}

func splitGolden(data []byte) (goldenHeader, []byte, error) {
	var header goldenHeader
	rest := data
	for _, field := range []string{"", "product", "lines", "sha256"} {
		line, more, found := bytes.Cut(rest, []byte("\n"))
		if !found {
			return header, nil, fmt.Errorf("the header ends before its %s line", field)
		}
		rest = more
		text := string(line)
		if field == "" {
			if text != goldenMark {
				return header, nil, fmt.Errorf("the first line is %q, not %q", text, goldenMark)
			}
			continue
		}
		value, ok := strings.CutPrefix(text, field+" ")
		if !ok {
			return header, nil, fmt.Errorf("the header line %q does not begin %q", text, field+" ")
		}
		if field == "sha256" {
			sum, err := hex.DecodeString(value)
			if err != nil || len(sum) != sha256.Size {
				return header, nil, fmt.Errorf("the header names the hash %q", value)
			}
			header.sum = sum
			continue
		}
		count, err := strconv.Atoi(value)
		if err != nil {
			return header, nil, fmt.Errorf("the header names %s %q", field, value)
		}
		if field == "product" {
			header.product = count
		} else {
			header.lines = count
		}
	}
	return header, rest, nil
}

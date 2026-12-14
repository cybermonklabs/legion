package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
)

type target struct {
	Label           string
	Manual, Quality bool
}

// bazelQuery reads one streamed rule per result, with its tags only, under the startup options
// of the command that follows it, so the query does not restart the Bazel server.
// Query files avoid command-line limits and preserve quoted target-pattern syntax.
func bazelQuery(bazel, root, scratch, expression string, startup ...string) ([]target, error) {
	file, err := os.CreateTemp(scratch, "query-*.txt")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	if _, err := file.WriteString(expression + "\n"); err != nil {
		file.Close()
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	args := append(slices.Clone(startup), "query", "--output=streamed_jsonproto", "--proto:output_rule_attrs=tags", "--noproto:rule_inputs_and_outputs", "--noproto:locations", "--order_output=no", "--query_file="+file.Name())
	cmd := exec.Command(bazel, args...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	targets, readErr := decodeQuery(out)
	if readErr != nil {
		_, _ = io.Copy(io.Discard, out)
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("%s query %s: %w: %s", bazel, expression, err, lastLines(stderr.String(), 5))
	}
	return targets, readErr
}

func decodeQuery(reader io.Reader) ([]target, error) {
	decoder := json.NewDecoder(reader)
	var targets []target
	for {
		var item struct {
			Type string `json:"type"`
			Rule struct {
				Name      string `json:"name"`
				Attribute []struct {
					Name    string   `json:"name"`
					Strings []string `json:"stringListValue"`
				} `json:"attribute"`
			} `json:"rule"`
		}
		err := decoder.Decode(&item)
		if errors.Is(err, io.EOF) {
			return targets, nil
		}
		if err != nil {
			return nil, err
		}
		if item.Type != "RULE" || !strings.HasPrefix(item.Rule.Name, "//") {
			return nil, fmt.Errorf("query returned a non-repository rule")
		}
		manual, quality := false, false
		for _, attr := range item.Rule.Attribute {
			if attr.Name == "tags" {
				manual = slices.Contains(attr.Strings, "manual")
				quality = slices.Contains(attr.Strings, "quality")
			}
		}
		targets = append(targets, target{Label: item.Rule.Name, Manual: manual, Quality: quality})
	}
}

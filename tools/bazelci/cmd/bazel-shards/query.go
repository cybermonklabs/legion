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

// target is one target a query gives: its label, and whether it is tagged manual.
type target struct {
	Label  string
	Manual bool
}

// queryFlags make `bazel query` print one JSON object a target (streamed_jsonproto), each with
// its tags and nothing else the plan does not read, in no particular order: the plan sorts.
var queryFlags = []string{
	"--output=streamed_jsonproto",
	"--proto:output_rule_attrs=tags",
	"--noproto:rule_inputs_and_outputs",
	"--noproto:locations",
	"--order_output=no",
}

// queryTarget is the part of one streamed_jsonproto line the plan reads.
type queryTarget struct {
	Type string `json:"type"`
	Rule struct {
		Name      string `json:"name"`
		Attribute []struct {
			Name            string   `json:"name"`
			StringListValue []string `json:"stringListValue"`
		} `json:"attribute"`
	} `json:"rule"`
}

// bazelQuery runs `<bazel> query <queryFlags> --query_file=<file>` in root, the expression in a
// file of the scratch directory so no command line limits its length.
func bazelQuery(bazel, root, scratch, expr string) ([]target, error) {
	queryFile, err := os.CreateTemp(scratch, "query-*.txt")
	if err != nil {
		return nil, err
	}
	defer os.Remove(queryFile.Name())
	if _, err := queryFile.WriteString(expr + "\n"); err != nil {
		queryFile.Close()
		return nil, err
	}
	if err := queryFile.Close(); err != nil {
		return nil, err
	}
	args := append(append([]string{"query"}, queryFlags...), "--query_file="+queryFile.Name())
	cmd := exec.Command(bazel, args...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%s does not run: %v", bazel, err)
	}
	targets, readErr := decodeQuery(stdout)
	if readErr != nil {
		// Drain the rest so the command ends, and report the reading's error after its own.
		_, _ = io.Copy(io.Discard, stdout)
	}
	if err := cmd.Wait(); err != nil {
		return nil, fmt.Errorf("%s %s (query %s): %v: %s", bazel, strings.Join(args, " "), expr, err, lastLines(stderr.String(), 5))
	}
	if readErr != nil {
		return nil, fmt.Errorf("%s query (query %s): %v", bazel, expr, readErr)
	}
	return targets, nil
}

// decodeQuery reads streamed_jsonproto: one JSON object a target. A target that is no rule is
// refused: a pattern names rules, and a file in a configuration's targets is a mistake to see.
func decodeQuery(r io.Reader) ([]target, error) {
	decoder := json.NewDecoder(r)
	var out []target
	for {
		var t queryTarget
		err := decoder.Decode(&t)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("reading bazel query --output=streamed_jsonproto: %v", err)
		}
		if t.Type != "RULE" || t.Rule.Name == "" {
			return nil, fmt.Errorf("the query gave a target of type %s, and a configuration's patterns name rules", t.Type)
		}
		manual := false
		for _, attr := range t.Rule.Attribute {
			if attr.Name == "tags" && slices.Contains(attr.StringListValue, "manual") {
				manual = true
			}
		}
		out = append(out, target{Label: t.Rule.Name, Manual: manual})
	}
}

func lastLines(text string, n int) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// bazelInputFiles uses the same graph as Bazel's build, not a second path filter. buildfiles()
// includes the BUILD and Starlark definitions of the closure. The root module definition and
// lock define its external repositories and are not edges of deps().
func bazelInputFiles(bazel, root string, labels []string) ([]string, error) {
	closure := "deps(set(" + strings.Join(labels, " ") + "))"
	expr := `kind("source file", ` + closure + ") union buildfiles(" + closure + ") union //:MODULE.bazel union //:MODULE.bazel.lock"
	cmd := exec.Command(bazel, "query", "--output=label", "--order_output=no", expr)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s query %s: %v: %s", bazel, expr, err, lastLines(stderr.String(), 5))
	}
	var files []string
	for _, label := range strings.Fields(string(raw)) {
		label = strings.TrimPrefix(strings.TrimPrefix(label, "@@//"), "@//")
		// Canonical main-repository labels start @@// or @//, ordinary ones //.
		if !strings.HasPrefix(label, "//") {
			if strings.HasPrefix(label, "@") {
				continue
			}
			label = "//" + label
		}
		pkg, name, ok := strings.Cut(label[2:], ":")
		if !ok || name == "" {
			return nil, fmt.Errorf("Bazel input query returned invalid file label %q", label)
		}
		file := name
		if pkg != "" {
			file = pkg + "/" + name
		}
		files = append(files, file)
	}
	slices.Sort(files)
	return slices.Compact(files), nil
}

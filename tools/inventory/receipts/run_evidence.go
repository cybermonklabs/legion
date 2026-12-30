package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

type runEvidence struct {
	StdoutSHA256 string           `json:"stdout_sha256"`
	Revision     string           `json:"revision"`
	Tree         string           `json:"tree"`
	Toolchain    string           `json:"toolchain"`
	RunnerRecord string           `json:"runner_record"`
	Args         []string         `json:"args"`
	GoFlags      *string          `json:"go_flags"`
	Exit         *int             `json:"exit"`
	Selection    []selectedGoTest `json:"selected_tests"`
}

type selectedGoTest struct {
	Package string `json:"package"`
	Test    string `json:"test"`
}

type recordedRun struct {
	selected map[testID]bool
	exit     int
}

func readRunEvidence(path, revision, tree string, toolchains []string) (map[string]recordedRun, error) {
	if path == "" {
		return nil, nil
	}
	rows, err := readRows(path)
	if err != nil {
		return nil, err
	}
	runs := make(map[string]recordedRun)
	for index, raw := range rows {
		if _, err := readObject(raw); err != nil {
			return nil, fmt.Errorf("%s: current run row %d: %w", path, index+1, err)
		}
		var evidence runEvidence
		if err := json.Unmarshal(raw, &evidence); err != nil {
			return nil, fmt.Errorf("%s: current run row %d: %w", path, index+1, err)
		}
		digest, err := hex.DecodeString(evidence.StdoutSHA256)
		if err != nil || len(digest) != sha256.Size || evidence.StdoutSHA256 != hex.EncodeToString(digest) {
			return nil, fmt.Errorf("%s: current run row %d requires an exact stdout SHA-256", path, index+1)
		}
		if _, duplicate := runs[evidence.StdoutSHA256]; duplicate {
			return nil, fmt.Errorf("%s: current run row %d repeats the stdout SHA-256", path, index+1)
		}
		runs[evidence.StdoutSHA256] = recordedRun{}
		if evidence.Revision != revision || evidence.Tree != tree || !slices.Contains(toolchains, evidence.Toolchain) ||
			strings.TrimSpace(evidence.RunnerRecord) == "" || evidence.GoFlags == nil || *evidence.GoFlags != "" ||
			evidence.Exit == nil || (*evidence.Exit != 0 && *evidence.Exit != 1) || !isUncachedGoTest(evidence.Args) {
			continue
		}
		selected := make(map[testID]bool)
		for _, test := range evidence.Selection {
			id := testID{test.Package, test.Test}
			if !validName(id.pkg) || !validName(id.name) || selected[id] {
				return nil, fmt.Errorf("%s: current run row %d has an invalid or repeated selected test", path, index+1)
			}
			selected[id] = true
		}
		runs[evidence.StdoutSHA256] = recordedRun{selected: selected, exit: *evidence.Exit}
	}
	return runs, nil
}

func isUncachedGoTest(args []string) bool {
	if len(args) < 2 || filepath.Base(args[0]) != "go" || args[1] != "test" {
		return false
	}
	var jsonOutput, count string
	packages := false
	for i := 2; i < len(args); i++ {
		flag, value, assigned := strings.Cut(args[i], "=")
		if !strings.HasPrefix(flag, "-") {
			packages = true
			continue
		}
		if packages {
			return false
		}
		name := strings.TrimPrefix(strings.TrimPrefix(flag, "-"), "-")
		switch name {
		case "", "args":
			return false
		case "json":
			if !assigned {
				value = "true"
			}
			jsonOutput = value
		case "count", "test.count", "run", "skip", "p", "parallel", "tags", "timeout", "coverpkg", "vet", "mod":
			if !assigned {
				i++
				if i == len(args) {
					return false
				}
				value = args[i]
			}
			if name == "count" || name == "test.count" {
				count = value
			}
		case "cover", "race", "trimpath", "v", "short", "failfast":
			// Boolean flags can stand alone.
		default:
			return false
		}
	}
	return packages && jsonOutput == "true" && count == "1"
}

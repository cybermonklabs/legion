package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const schema = 1
const owner = "lint-inputs schema 1\n"

type comparison struct {
	Kind   string  `json:"kind"`
	Commit *string `json:"commit"`
}

func compared(commit string) comparison {
	if commit == "" {
		return comparison{Kind: "none"}
	}
	return comparison{Kind: "commit", Commit: &commit}
}

func (c comparison) valid() bool {
	return c.Kind == "none" && c.Commit == nil || c.Kind == "commit" && c.Commit != nil && objectID(*c.Commit)
}

func objectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	return strings.IndexFunc(value, func(c rune) bool { return !strings.ContainsRune("0123456789abcdef", c) }) < 0
}

func (c *comparison) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if len(fields) != 2 || fields["kind"] == nil || fields["commit"] == nil {
		return fmt.Errorf("comparison requires explicit kind and commit")
	}
	type plain comparison
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*c = comparison(decoded)
	if !c.valid() {
		return fmt.Errorf("invalid comparison kind or commit")
	}
	return nil
}

type inputFile struct {
	Path     string   `json:"path"`
	Purposes []string `json:"purposes"`
}

type manifest struct {
	Schema int         `json:"schema"`
	Files  []inputFile `json:"files"`
}

type entry struct {
	Path        string  `json:"path"`
	Mode        string  `json:"mode"`
	Blob        string  `json:"blob"`
	File        string  `json:"file"`
	ContentFile string  `json:"content_file,omitempty"`
	Link        *string `json:"symlink,omitempty"`
	LinkChain   []entry `json:"symlink_chain,omitempty"`
}

type censusInput struct {
	Schema         int        `json:"schema"`
	Comparison     comparison `json:"comparison"`
	Paths          string     `json:"paths"`
	Attrs          string     `json:"attrs"`
	Nested         string     `json:"nested"`
	Attributes     string     `json:"gitattributes"`
	BaseAttributes string     `json:"base_gitattributes"`
	BaseRef        string     `json:"base_ref"`
	ClassTable     *string    `json:"class_table,omitempty"`
	Identities     []entry    `json:"identities"`
}

type shellInput struct {
	Schema         int                          `json:"schema"`
	Head           string                       `json:"head"`
	Comparison     comparison                   `json:"comparison"`
	Event          string                       `json:"event"`
	Scope          string                       `json:"scope"`
	Membership     []string                     `json:"membership"`
	Selected       []entry                      `json:"selected"`
	SweepReason    []string                     `json:"sweep_reason"`
	BaseAttributes map[string]string            `json:"base_attributes"`
	PinRecords     map[string]map[string]string `json:"pin_records"`
	BasePinRecords map[string]map[string]string `json:"base_pin_records"`
	Definitions    []entry                      `json:"definitions"`
}

type boundaryInput struct {
	Schema         int        `json:"schema"`
	Comparison     comparison `json:"comparison"`
	Event          string     `json:"event"`
	Mode           string     `json:"mode"`
	Head           string     `json:"head"`
	Parent         *string    `json:"parent"`
	ChangedOutputs []string   `json:"changed_outputs"`
	AddedManifests []string   `json:"added_manifests"`
	RegistryTest   bool       `json:"registry_test"`
	HelperSHA256   string     `json:"helper_sha256"`
	ParentFacts    []entry    `json:"parent_facts"`
}

func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, append(data, '\n'), 0644)
}

func writeFile(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return os.WriteFile(path, data, mode)
}

func readJSON(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func relative(path string) bool {
	return path != "" && !strings.ContainsRune(path, 0) && !strings.Contains(path, "\\") && !filepath.IsAbs(path) && filepath.ToSlash(filepath.Clean(path)) == path && path != ".." && !strings.HasPrefix(path, "../")
}

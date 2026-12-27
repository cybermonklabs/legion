package storesites

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// IndexVersion identifies the derived semantic index format.
const IndexVersion = "storesites-semantic-v6"

// Selection is the production build selection whose untagged sources are judged.
type Selection struct {
	GOOS      string `json:"goos"`
	GOARCH    string `json:"goarch"`
	GoVersion string `json:"go_version"`
	CGO       bool   `json:"cgo"`
}

// AuditSelection returns the pure, untagged build selection used by the audit.
func AuditSelection() Selection {
	return Selection{GOOS: runtime.GOOS, GOARCH: runtime.GOARCH, GoVersion: runtime.Version()}
}

// Input binds one module-relative source or allocation input to its bytes.
type Input struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// IndexedSite binds one correlated native alternative to its original occurrence's register keys.
type IndexedSite struct {
	Package     string    `json:"package"`
	Function    string    `json:"function"`
	Call        string    `json:"call"`
	Origin      Origin    `json:"origin"`
	Keys        []SiteKey `json:"keys"`
	Verbs       []Verb    `json:"verbs"`
	Role        Role      `json:"role,omitempty"`
	NativeAPI   string    `json:"native_api,omitempty"`
	NativeCalls []string  `json:"native_calls,omitempty"`
}

// Index is a derived output of the exact-source typed storesites analysis.
type Index struct {
	Version   string           `json:"version"`
	Selection Selection        `json:"selection"`
	Register  string           `json:"register"`
	Inputs    []Input          `json:"inputs"`
	Packages  []string         `json:"packages"`
	Sites     []IndexedSite    `json:"sites"`
	Workspace []Input          `json:"workspace"`
	Entries   []HelperEntry    `json:"entries"`
	Roots     []RootDescriptor `json:"roots"`
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func registerDigest(list List) (string, error) {
	data, err := json.Marshal(list)
	return digest(data), err
}

// Bind records exact source and allocator inputs, including each package's Go-file inventory.
func (index *Index) Bind(root string, list List, paths []string) error {
	var err error
	index.Register, err = registerDigest(list)
	if err != nil {
		return err
	}
	paths = slices.Clone(paths)
	slices.Sort(paths)
	index.Inputs = nil
	for _, path := range slices.Compact(paths) {
		if !filepath.IsLocal(filepath.FromSlash(path)) {
			return fmt.Errorf("semantic index input is not module-relative: %s", path)
		}
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
		if err != nil {
			return fmt.Errorf("semantic index input %s: %w", path, err)
		}
		index.Inputs = append(index.Inputs, Input{Path: path, SHA256: digest(data)})
	}
	return nil
}

// BindWorkspace records the workspace's module-selection inputs beside the module index.
func (index *Index) BindWorkspace(root string, paths []string) error {
	for _, path := range paths {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
		if err != nil {
			return fmt.Errorf("semantic index workspace input %s: %w", path, err)
		}
		index.Workspace = append(index.Workspace, Input{Path: path, SHA256: digest(data)})
	}
	return nil
}

// Verify refuses a different build, register, source, or source-file inventory.
func (index *Index) Verify(root string, list List, selection Selection) error {
	if index.Version != IndexVersion {
		return fmt.Errorf("semantic index version %q, need %q", index.Version, IndexVersion)
	}
	if index.Selection != selection {
		return fmt.Errorf("semantic index build selection %+v differs from %+v", index.Selection, selection)
	}
	registered, err := registerDigest(list)
	if err != nil {
		return err
	}
	if index.Register != registered {
		return fmt.Errorf("semantic index register differs; regenerate the index")
	}
	if len(index.Inputs) == 0 {
		return fmt.Errorf("semantic index has no source inputs")
	}
	named := make(map[string]bool, len(index.Inputs))
	dirs := map[string]bool{}
	for _, input := range index.Inputs {
		if !filepath.IsLocal(filepath.FromSlash(input.Path)) || named[input.Path] {
			return fmt.Errorf("semantic index invalid input %q", input.Path)
		}
		named[input.Path] = true
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(input.Path)))
		if err != nil {
			return fmt.Errorf("semantic index input %s: %w", input.Path, err)
		}
		if digest(data) != input.SHA256 {
			return fmt.Errorf("semantic index input %s changed; regenerate the index", input.Path)
		}
		if strings.HasSuffix(input.Path, ".go") {
			dirs[filepath.Dir(input.Path)] = true
		}
	}
	for _, input := range index.Workspace {
		if !filepath.IsLocal(filepath.FromSlash(input.Path)) {
			return fmt.Errorf("semantic index invalid workspace input %q", input.Path)
		}
		data, err := os.ReadFile(filepath.Join(root, "..", "..", filepath.FromSlash(input.Path)))
		if err != nil {
			return fmt.Errorf("semantic index workspace input %s: %w", input.Path, err)
		}
		if digest(data) != input.SHA256 {
			return fmt.Errorf("semantic index workspace input %s changed; regenerate the index", input.Path)
		}
	}
	for dir := range dirs {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			return fmt.Errorf("semantic index source directory %s: %w", dir, err)
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				continue
			}
			path := filepath.ToSlash(filepath.Join(dir, name))
			if !named[path] {
				return fmt.Errorf("semantic index has no input for added source %s; regenerate the index", path)
			}
		}
	}
	return nil
}

// WriteIndex writes a complete derived artifact without replacing an existing output.
func WriteIndex(path string, index *Index) error {
	data, err := json.MarshalIndent(index, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o444)
	if err != nil {
		return fmt.Errorf("semantic index output %s: %w", path, err)
	}
	_, written := file.Write(append(data, '\n'))
	closed := file.Close()
	if written != nil {
		return written
	}
	return closed
}

// ReadIndex loads and verifies an explicit semantic index input.
func ReadIndex(path, root string, list List, selection Selection) (*Index, error) {
	if path == "" {
		return nil, fmt.Errorf("semantic index is required: run the Bazel store audit target with its declared semantic_index prerequisite")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("semantic index %s: %w", path, err)
	}
	var index Index
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&index); err != nil {
		return nil, fmt.Errorf("semantic index %s: %w", path, err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("semantic index %s has trailing data", path)
	}
	if err := index.Verify(root, list, selection); err != nil {
		return nil, err
	}
	return &index, nil
}

package sqllint

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"gopkg.in/yaml.v3"
)

// base is what the change base holds: its lists, each table's owner and the git blob id of each
// source file.
type base struct {
	lists
	owners map[string]string
	blobs  map[string]string
}

// readBase reads the state files of the change_base repositories (bazel/change_base.bzl) of the
// tables and of the sources. It returns no base where the run has none, or where the base holds no
// list, since the head's list is then the start.
func readBase(tablesState, sourcesState string, required bool) (*base, error) {
	state, err := readState(tablesState)
	if err != nil {
		return nil, err
	}
	switch state {
	case "none":
		return nil, nil
	case "unset":
		if required {
			return nil, errors.New("no change base: LEGION_BASE_SHA is unset in Bazel's environment, and LEGION_BASE_REQUIRED=1 requires one: bazel/change_base.bzl says how to stage it")
		}
		return nil, nil
	case "base":
	default:
		return nil, fmt.Errorf("%s holds %q, not base, none or unset", tablesState, state)
	}
	files := baseFiles{os.DirFS(filepath.Join(filepath.Dir(tablesState), "files"))}
	read := &base{owners: map[string]string{}, blobs: map[string]string{}}
	read.lists, err = readLists(files)
	if errors.Is(err, fs.ErrNotExist) && read.rules == nil {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the base's lists: %w", err)
	}
	records, err := fs.Glob(files, path.Join(tables.PackageDir, "records", "*.yaml"))
	if err != nil {
		return nil, err
	}
	for _, name := range records {
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, err
		}
		var record struct {
			Owner string `yaml:"owner"`
		}
		if err := yaml.Unmarshal(data, &record); err != nil {
			return nil, fmt.Errorf("the base's %s: %w", name, err)
		}
		read.owners[strings.TrimSuffix(path.Base(name), ".yaml")] = record.Owner
	}
	state, err = readState(sourcesState)
	if err != nil {
		return nil, err
	}
	if state != "base" {
		return nil, fmt.Errorf("%s holds %q beside a base of the tables", sourcesState, state)
	}
	blobs, err := os.ReadFile(filepath.Join(filepath.Dir(sourcesState), "blobs"))
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(blobs)) {
		id, name, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		if !ok {
			return nil, fmt.Errorf("the base's blob list has the line %q, not <id> and <path>", line)
		}
		read.blobs[name] = id
	}
	if len(read.blobs) == 0 {
		return nil, errors.New("the base's blob list is empty")
	}
	return read, nil
}

func readState(file string) (string, error) {
	text, err := os.ReadFile(file)
	return strings.TrimSpace(string(text)), err
}

// blobID is git's id of a file's bytes, in the hash that an id of length hex digits has.
func blobID(data []byte, length int) string {
	var sum hash.Hash = sha1.New()
	if length == hex.EncodedLen(sha256.Size) {
		sum = sha256.New()
	}
	fmt.Fprintf(sum, "blob %d\x00", len(data))
	sum.Write(data)
	return hex.EncodeToString(sum.Sum(nil))
}

// readNumbers reads the run's pull request numbers, one on each line.
func readNumbers(file string) ([]int, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var numbers []int
	for _, field := range strings.Fields(string(data)) {
		number, err := strconv.Atoi(field)
		if err != nil || number < 1 {
			return nil, fmt.Errorf("%s: %q is no pull request number", file, field)
		}
		numbers = append(numbers, number)
	}
	return numbers, nil
}

// Bazel runfiles are symlinks, while the lists reader checks for regular files.
type baseFiles struct{ fs.FS }

func (files baseFiles) ReadDir(dir string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(files.FS, dir)
	if err != nil {
		return nil, err
	}
	for i, entry := range entries {
		if entry.Type()&fs.ModeSymlink != 0 {
			info, err := fs.Stat(files.FS, path.Join(dir, entry.Name()))
			if err != nil {
				return nil, err
			}
			entries[i] = fs.FileInfoToDirEntry(info)
		}
	}
	return entries, nil
}

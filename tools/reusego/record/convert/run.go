package convert

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// The names under the directory reuse of a recorded test's undeclared outputs. The runner of a
// Go test, bazel/go/wrapper.sh, writes the run file, and the test binary the raw files.
const (
	runName = "run.json"
	rawName = "raw"
)

// RunFile is what only the run of a test knows of itself.
type RunFile struct {
	// Target is the Bazel label of the test target. A target with shards has one label here,
	// whichever shard ran.
	Target string `json:"target"`
	// Shard is the shard that ran, counted from 1, and 0 where the target has none.
	Shard int `json:"shard"`
	// Exit is the exit status of the test binary.
	Exit int `json:"exit"`
}

// ReadRun reads the run file of a recorded test's directory. It refuses a file that lacks a field:
// a run whose exit status is lost would otherwise read as one that ended cleanly. A refusal quotes no
// text the file holds, because it goes to the log of a public run.
func ReadRun(dir string) (RunFile, error) {
	path := filepath.Join(dir, runName)
	data, err := os.ReadFile(path)
	if err != nil {
		return RunFile{}, err
	}
	var held struct {
		Target *string `json:"target"`
		Shard  *int    `json:"shard"`
		Exit   *int    `json:"exit"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&held); err != nil {
		return RunFile{}, fmt.Errorf("%s does not parse as a run file", path)
	}
	switch {
	case held.Target == nil || *held.Target == "":
		err = errors.New("names no target")
	case held.Shard == nil:
		err = errors.New("names no shard")
	case *held.Shard < 0:
		err = fmt.Errorf("names the shard %d, and shards count from 1", *held.Shard)
	case held.Exit == nil:
		err = errors.New("names no exit status")
	}
	if err != nil {
		return RunFile{}, fmt.Errorf("%s %w", path, err)
	}
	return RunFile{Target: *held.Target, Shard: *held.Shard, Exit: *held.Exit}, nil
}

// RawDir is the directory of the raw files of a recorded test's directory.
func RawDir(dir string) string {
	return filepath.Join(dir, rawName)
}

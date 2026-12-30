// Package answers is the file that answers the questions a recorded Go test run asks, one per
// commit and test binary.
//
// A record names what its test used and the answer it got for each. A mark the running binary
// writes names a declaration, and the binary can hash only that declaration's own syntax, which
// stays as it is when a constant, a type or a struct field the declaration refers to moves. An
// answer of this file closes over those references: it is the content key testkeys gives a
// declaration, the hash of its syntax with the keys of every declaration it mentions, so it moves
// whenever anything the declaration's code can see moves. Only an answer that closes over its
// references lets a record of it be complete, which is what the core needs to reuse one.
//
// The file also answers two questions that every test of a binary asks and no mark names: how the
// binary was built, and what ran before the test. Go runs every package's initialization before
// any test, in an order that the packages of the binary and which of them have initialization
// work decide, so a changed initializer or a changed order changes what every test ran before its
// first line. The build answer holds the toolchain, build flags, platform, module versions and the
// files of the build system that decide how every test binary is made.
//
// The producer is testkeys' answers command, which has the analysis that resolves references. The
// reader is the recorder's converter, which turns a run's raw marks into records. Both name the
// file by Format, so a file an older producer wrote is never read as a current one.
package answers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// Format names what a file holds and how its answers are made. A change to either bumps it.
const Format = "go-answers/v1"

// DeclKind is the kind of a question that names one Go declaration, by the identity the recorder
// marks it under: <import path>.<name>, <import path>.(<type>).<name> for a method, and
// <import path>.init#<file>#<n> for an init function.
const DeclKind = "go-decl-closure"

// StartupKind is the kind of the question every test of a binary asks about what ran before it:
// the order in which the binary's packages initialize and the content key of each declaration an
// initialization sets or runs. Its name is the Bazel label of the test target, since one binary
// has one start-up and two binaries that link other packages have their own.
const StartupKind = "go-startup"

// BuildKind is the kind of the question every test of a binary asks about how it was built: its
// toolchain, build flags, platform, module versions and the files of the build system that shape
// every target. Its name is the Bazel label of the test target.
const BuildKind = "go-build"

// File is the answers for one test binary at one commit.
//
// Decls answers a declaration question by the identity of its declaration. A declaration whose
// content key the producer could not make has no entry, so a record that names it cannot be
// complete: a missing answer refuses reuse, and a wrong one would allow it.
//
// Binary is testkeys' name for the binary these answers were made for: its settings with the
// inputs of all its packages. Two files with one Binary were made from one tree and one build.
//
// Unknown, when set, says why the producer could see no closure at all, such as a //go:linkname
// that joins declarations in a way the analysis does not follow. A file with it answers nothing.
type File struct {
	Format  string            `json:"format"`
	Commit  string            `json:"commit"`
	Target  string            `json:"target"`
	Binary  string            `json:"binary"`
	Unknown string            `json:"unknown,omitempty"`
	Build   string            `json:"build,omitempty"`
	Startup string            `json:"startup,omitempty"`
	Decls   map[string]string `json:"decls,omitempty"`
}

// Why says why a file answers nothing, and is empty where it answers. A reader that holds no file
// at all gets the reason for that, so that one branch covers both.
func (f *File) Why() string {
	switch {
	case f == nil:
		return "the run was given no answers file"
	case f.Unknown != "":
		return f.Unknown
	case f.Build == "" || f.Startup == "":
		return "the answers file holds no build or start-up answer"
	}
	return ""
}

// Decl returns the answer to the declaration question of an identity, and whether the file has
// one.
func (f *File) Decl(id string) (string, bool) {
	if f.Why() != "" {
		return "", false
	}
	answer, held := f.Decls[id]
	return answer, held && answer != ""
}

// Write encodes the file.
func (f *File) Write(w io.Writer) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(f)
}

// Read decodes the answers of a path. It refuses a file of another format, one that names no
// commit, target or binary, and one that neither answers anything nor says why, so that a file
// which lost its answers is never read as a binary that used none. A refusal quotes nothing the
// file holds, because it goes to the log of a public run.
func Read(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var file File
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("%s does not parse as a file of answers", path)
	}
	if file.Format != Format {
		return nil, fmt.Errorf("%s is not of the format %q, which this reader reads", path, Format)
	}
	for _, needed := range [][2]string{{"commit", file.Commit}, {"target", file.Target}, {"binary", file.Binary}} {
		if needed[1] == "" {
			return nil, fmt.Errorf("%s names no %s", path, needed[0])
		}
	}
	if file.Unknown == "" && file.Build == "" && file.Startup == "" && len(file.Decls) == 0 {
		return nil, fmt.Errorf("%s answers nothing and says no reason, so nothing can tell it from a file whose answers were lost", path)
	}
	return &file, nil
}

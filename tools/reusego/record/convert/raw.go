package convert

import (
	"bufio"
	"cmp"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/reuse"
	"github.com/sjawhar/legion/tools/reusego/answers"
)

type rawLine struct {
	Kind    string   `json:"kind"`
	Base    uint64   `json:"base"`
	Path    string   `json:"path"`
	Skipped int      `json:"skipped"`
	Decls   []string `json:"decls"`
	Hashes  []string `json:"hashes"`
	Parts   []string `json:"parts"`
	Package string   `json:"package"`
	Result  string   `json:"result"`
	IDs     string   `json:"ids"`
}

// testName is what tells one test of a run from another: the package it belongs to and its name
// parts joined by a byte no part holds, so that a subtest whose own name has a slash is not the
// test a nesting of that name would be.
type testName struct{ pkg, key string }

// results are the results of the words a test line ends with. The core has no kind for a test that
// skipped itself, which is no pass, because its body did not run to its end, and no failure.
var results = map[string]reuse.Result{
	"pass": {Kind: reuse.ResultPass},
	"fail": {Kind: reuse.ResultFailure},
	"skip": skipped,
}

var skipped = reuse.Result{Kind: reuse.ResultValue, Hash: "skip"}

type testLine struct {
	test   testName
	parts  []string
	result reuse.Result
	ids    []uint64
	fault  string
}

// name is the test's name as a run prints it, for a note a person reads.
func (l testLine) name() string { return strings.Join(l.parts, "/") }

type rawFile struct {
	path     string
	packages []rawLine
	tests    []testLine
	shared   []uint64
	lost     []string
	faults   []string
}

func (f *rawFile) whole() bool { return len(f.lost) == 0 && len(f.faults) == 0 }

func (f *rawFile) lose(format string, args ...any) {
	f.lost = append(f.lost, fmt.Sprintf(format, args...)+", so a line has no record and no record of the file is complete")
}

func (f *rawFile) fault(format string, args ...any) {
	f.faults = append(f.faults, fmt.Sprintf(format, args...)+", so no record of the file is complete")
}

func readFile(path string) (*rawFile, error) {
	handle, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = handle.Close() }()
	file := &rawFile{path: path}
	reader := bufio.NewReader(handle)
	for number := 1; ; number++ {
		line, err := reader.ReadBytes('\n')
		if err == nil {
			file.take(line, number)
			continue
		}
		if !errors.Is(err, io.EOF) {
			return nil, err
		}
		if len(line) > 0 {
			file.lose("ends mid-line, at line %d", number)
		}
		file.settle()
		return file, nil
	}
}

func (f *rawFile) take(line []byte, number int) {
	var raw rawLine
	if err := json.Unmarshal(line, &raw); err != nil {
		f.lose("line %d does not parse", number)
		return
	}
	ids, err := decodeIDs(raw.IDs)
	switch raw.Kind {
	case "pkg":
		if len(raw.Decls) != len(raw.Hashes) {
			f.fault("line %d gives a package %d declarations and %d hashes", number, len(raw.Decls), len(raw.Hashes))
			return
		}
		if raw.Skipped > 0 {
			f.fault("runs %d declarations of %s that carry no mark", raw.Skipped, raw.Path)
		}
		if len(raw.Decls) > 0 {
			f.packages = append(f.packages, raw)
		}
	case "test":
		result, known := results[raw.Result]
		switch {
		case len(raw.Parts) == 0:
			f.lose("line %d gives a test no name", number)
			return
		case slices.Contains(raw.Parts, ""):
			f.lose("line %d gives a test a name with an empty part", number)
			return
		case !known:
			f.lose("line %d gives a test an unknown result", number)
			return
		}
		test := testLine{test: testName{pkg: raw.Package, key: strings.Join(raw.Parts, "\x00")}, parts: raw.Parts, result: result, ids: ids}
		if err != nil {
			test.fault = fmt.Sprintf("holds marks that do not decode (%v)", err)
		}
		f.tests = append(f.tests, test)
	case "unattributed":
		if err != nil {
			f.fault("line %d holds marks that do not decode (%v)", number, err)
		}
		f.shared = append(f.shared, ids...)
	default:
		f.lose("line %d is of an unknown kind", number)
	}
}

func (f *rawFile) settle() {
	slices.SortFunc(f.packages, func(a, b rawLine) int { return cmp.Compare(a.Base, b.Base) })
	for i := 1; i < len(f.packages); i++ {
		before, after := f.packages[i-1], f.packages[i]
		if after.Base-before.Base < uint64(len(before.Decls)) {
			f.fault("gives declaration %d to both %s and %s", after.Base, before.Path, after.Path)
		}
	}
	slices.Sort(f.shared)
	f.shared = slices.DeleteFunc(slices.Compact(f.shared), func(id uint64) bool {
		_, _, known := f.declaration(id)
		if !known {
			f.fault("marks declaration %d outside every test, and no package line names it", id)
		}
		return !known
	})
}

// reads are the questions one test line asks and the answers it gets, and the causes that leave
// its record incomplete. Where the answers of the commit are there, each mark is answered by the
// content key of its declaration, which closes over what the declaration refers to, and the line
// also asks how the binary was built and what ran before any test. Where they are not, a mark is
// answered by the hash of the declaration's own syntax, which closes over nothing; the caller
// names that as the one cause every record of the run shares.
func (f *rawFile) reads(line testLine, ans *answers.File) ([]reuse.Read, []string) {
	ids := slices.Concat(line.ids, f.shared)
	slices.Sort(ids)
	ids = slices.Compact(ids)
	closed := ans.Why() == ""
	reads := make([]reuse.Read, 0, len(ids)+2)
	var missing []uint64
	var unanswered []string
	for _, id := range ids {
		name, syntax, known := f.declaration(id)
		switch {
		case !known:
			missing = append(missing, id)
		case !closed:
			reads = append(reads, reuse.Read{Question: reuse.Question{Kind: SyntaxKind, Name: name}, Answer: reuse.Answer{Hash: syntax}})
		default:
			answer, held := ans.Decl(name)
			if !held {
				unanswered = append(unanswered, name)
				continue
			}
			reads = append(reads, reuse.Read{Question: reuse.Question{Kind: answers.DeclKind, Name: name}, Answer: reuse.Answer{Hash: answer}})
		}
	}
	if closed {
		reads = append(reads,
			reuse.Read{Question: reuse.Question{Kind: answers.BuildKind, Name: ans.Target}, Answer: reuse.Answer{Hash: ans.Build}},
			reuse.Read{Question: reuse.Question{Kind: answers.StartupKind, Name: ans.Target}, Answer: reuse.Answer{Hash: ans.Startup}})
	}
	var causes []string
	if line.fault != "" {
		causes = append(causes, line.fault)
	}
	if line.result == skipped {
		causes = append(causes, "skipped itself")
	}
	if line.test.pkg == "" {
		causes = append(causes, "names no package")
	}
	if len(missing) > 0 {
		causes = append(causes, fmt.Sprintf("marks %d declarations that no package line of the file names, the first %d", len(missing), missing[0]))
	}
	if len(unanswered) > 0 {
		causes = append(causes, fmt.Sprintf("marks %d declarations the answers of the commit do not answer, the first %s", len(unanswered), unanswered[0]))
	}
	// The test's own marks, not those of the file's unattributed lines, which every record of the
	// file holds alike: a test that marked none of its own ran nothing this recorder can see, and
	// a record of it would name reads the test never made.
	if len(line.ids) == 0 {
		causes = append(causes, "marks no declaration")
	}
	return reads, causes
}

// declaration gives the identity and the syntax hash a package line of this file holds for a
// mark, and whether one names it.
func (f *rawFile) declaration(id uint64) (name, syntax string, known bool) {
	at, found := slices.BinarySearchFunc(f.packages, id, func(p rawLine, id uint64) int { return cmp.Compare(p.Base, id) })
	if !found {
		at--
	}
	if at < 0 || id-f.packages[at].Base >= uint64(len(f.packages[at].Decls)) {
		return "", "", false
	}
	held := f.packages[at]
	return held.Decls[id-held.Base], held.Hashes[id-held.Base], true
}

func decodeIDs(encoded string) ([]uint64, error) {
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	ids := make([]uint64, 0, len(raw))
	var last uint64
	for len(raw) > 0 {
		delta, size := binary.Uvarint(raw)
		if size <= 0 {
			return ids, fmt.Errorf("mark %d is no whole number", len(ids)+1)
		}
		if next := last + delta; len(ids) > 0 && next <= last {
			return ids, fmt.Errorf("mark %d does not rise from %d", len(ids)+1, last)
		}
		last += delta
		ids = append(ids, last)
		raw = raw[size:]
	}
	return ids, nil
}

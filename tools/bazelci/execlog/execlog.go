// Package execlog reads Bazel 8.9.0's compact execution log (--execution_log_compact_file) and
// computes the input key of a spawn.
//
// # The log
//
// The log is a zstd stream of ExecLogEntry messages, each preceded by its length as a varint.
// The reader decodes each message with google.golang.org/protobuf/encoding/protowire against the
// field numbers of Bazel 8.9.0's src/main/protobuf/spawn.proto
// (https://github.com/bazelbuild/bazel/blob/8.9.0/src/main/protobuf/spawn.proto), with no
// generated code. It expands each spawn's input set as Bazel 8.9.0's own
// src/main/java/com/google/devtools/build/lib/exec/SpawnLogReconstructor.java does for the
// inputs of the expanded log's SpawnExec: nested input sets are walked in postorder, directories
// become their files, runfiles trees become their files at their runfiles paths, and the inputs
// are kept once per path (the last entry for a path wins) and sorted by path.
//
// A log cut short, by a runner that stopped or a write that never finished, is read up to its
// last whole entry, and Log.Cut says where it ends and why: the zstd stream ended inside a frame,
// or the last entry is not whole. A log whose whole entries do not parse is an error.
//
// # The input key
//
// InputKey is the key of dispatch://INFRA-7799/spec ("The input key"), encoded as
// legion-input-key/v1. It is the lower-case hex SHA-256 of these bytes, where "a length" is an
// unsigned 64-bit big-endian integer:
//
//  1. the length of the UTF-8 tag "legion-input-key/v1", then the tag;
//  2. four sections, in this order: arguments, environment variables, platform properties,
//     expanded inputs; each section starts with its item count as a length, the count of an
//     empty section (zero) included;
//  3. each argument, in the spawn's order, as its byte length then its bytes;
//  4. each environment variable, as the length of its name, its name, the length of the
//     lower-case hex SHA-256 of its value's bytes, and that hex digest, sorted by name and then by
//     that digest: the environment's values enter the key as their SHA-256, so the key's form needs
//     no raw value;
//  5. each platform property, sorted by name and then by value, as the length of its name, its
//     name, the length of its value, and its value (no "=" joins a name and a value);
//  6. each expanded input, sorted by path (and by digest for an equal path, which a spawn never
//     has), as the length of its UTF-8 path, its path, the length of its digest, and its digest:
//     the lower-case hex SHA-256 of its content, or the SHA-256 of the empty file where the log
//     omits the digest (Bazel omits it for an empty file; an unresolved symlink has none either).
//
// No NUL or other separator is written: the lengths and counts are the only boundaries, so no
// item can move between sections or fields without changing the bytes. TestInputKeyGolden holds
// the encoding to the keys of real logs and to five controls of its boundaries.
package execlog

import (
	"bufio"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/encoding/protowire"
)

// KeyTag is the tag the input key's encoding starts with.
const KeyTag = "legion-input-key/v1"

// EmptySHA256 is the SHA-256 of the empty file, the digest of an input the log gives none.
const EmptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// TestRunnerMnemonic is the mnemonic of a test's own spawn.
const TestRunnerMnemonic = "TestRunner"

// Digest is the digest of a file or of an action-cache entry.
type Digest struct {
	Hash      string
	SizeBytes int64
}

// Invocation is the log's first entry: the invocation's settings and its ID, which equals the
// build-event stream's BuildStarted.uuid.
type Invocation struct {
	HashFunctionName           string
	WorkspaceRunfilesDirectory string
	SiblingRepositoryLayout    bool
	ID                         string
}

// Property is a name and a value: an environment variable or a platform property.
type Property struct {
	Name  string
	Value string
}

// Input is one file of a spawn's expanded inputs.
type Input struct {
	Path string
	// Digest is nil where the log omits it: an empty file, or an unresolved symlink.
	Digest *Digest
	// SymlinkTarget is an unresolved symlink's target.
	SymlinkTarget string
	// IsTool says the input is also in the spawn's tool set.
	IsTool bool
}

// Spawn is one executed spawn of the log.
type Spawn struct {
	// Entry is the spawn's ordinal among the log's entries, from 0.
	Entry int
	Args  []string
	Env   []Property
	// Platform is the execution platform's properties, in the log's order.
	Platform []Property
	// Inputs are the expanded inputs, one per path, sorted by path.
	Inputs []Input
	// Outputs are the paths of the listed outputs, sorted.
	Outputs         []string
	TargetLabel     string
	Mnemonic        string
	ExitCode        int32
	Status          string
	Runner          string
	CacheHit        bool
	Remotable       bool
	Cacheable       bool
	RemoteCacheable bool
	// Digest is the action-cache digest, nil where the log has none: Bazel writes it only where a
	// remote or disk cache was on for the spawn.
	Digest        *Digest
	TimeoutMillis int64
}

// Cut says where a log cut short ends.
type Cut struct {
	// Offset is the byte offset, in the decompressed stream, of the end of the last whole entry.
	Offset int64
	// Err is why the next entry could not be read whole.
	Err error
}

func (c *Cut) Error() string {
	return fmt.Sprintf("the log is cut after %d decompressed bytes: %v", c.Offset, c.Err)
}

func (c *Cut) Unwrap() error { return c.Err }

// Log is what a compact execution log holds.
type Log struct {
	// Invocation is the log's first entry, nil where the log has none.
	Invocation *Invocation
	Spawns     []Spawn
	// Entries is the count of whole entries read.
	Entries int
	// Cut is nil for a whole log.
	Cut *Cut
}

// ReadFile reads the log at path.
func ReadFile(path string) (*Log, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	log, err := Read(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return log, nil
}

// Read reads a log from r. A log cut short is no error: it returns the whole entries and Cut.
func Read(r io.Reader) (*Log, error) {
	dec, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	defer dec.Close()
	in := &countingReader{r: bufio.NewReader(dec)}
	rd := &reader{entries: map[uint32]any{}}
	log := &Log{}
	for {
		start := in.n
		size, err := readVarint(in)
		if errors.Is(err, io.EOF) && in.n == start {
			return log, nil
		}
		if err != nil {
			log.Cut = &Cut{Offset: start, Err: cutReason(err, "the length of the next entry")}
			if !isCut(err) {
				return nil, err
			}
			return log, nil
		}
		if size > 1<<30 {
			return nil, fmt.Errorf("entry %d at %d: a length of %d bytes", log.Entries, start, size)
		}
		msg := make([]byte, size)
		if _, err := io.ReadFull(in, msg); err != nil {
			if !isCut(err) {
				return nil, err
			}
			log.Cut = &Cut{Offset: start, Err: cutReason(err, fmt.Sprintf("an entry of %d bytes", size))}
			return log, nil
		}
		if err := rd.entry(log, msg); err != nil {
			return nil, fmt.Errorf("entry %d at %d: %w", log.Entries, start, err)
		}
		log.Entries++
	}
}

func isCut(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

func cutReason(err error, what string) error {
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return fmt.Errorf("%s ends early: %w", what, err)
}

type countingReader struct {
	r *bufio.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func (c *countingReader) ReadByte() (byte, error) {
	b, err := c.r.ReadByte()
	if err == nil {
		c.n++
	}
	return b, err
}

// readVarint reads a varint; io.EOF before its first byte, io.ErrUnexpectedEOF inside it.
func readVarint(r io.ByteReader) (uint64, error) {
	var v uint64
	for i := 0; i < binary.MaxVarintLen64; i++ {
		b, err := r.ReadByte()
		if err != nil {
			if i > 0 && errors.Is(err, io.EOF) {
				return 0, io.ErrUnexpectedEOF
			}
			return 0, err
		}
		v |= uint64(b&0x7f) << (7 * i)
		if b < 0x80 {
			return v, nil
		}
	}
	return 0, errors.New("a varint longer than 10 bytes")
}

// The entries a spawn refers to by ID, as SpawnLogReconstructor keeps them.
type (
	// fileInput is a file or an unresolved symlink.
	fileInput Input
	// dirInput is a directory, or a runfiles tree reconstructed as one: its files' paths are whole.
	dirInput struct {
		path  string
		files []Input
	}
	inputSet struct {
		inputs     []uint32
		transitive []uint32
	}
	symlinkEntry struct {
		path string
		id   uint32
	}
	symlinkEntrySet struct {
		direct     []symlinkEntry
		transitive []uint32
	}
)

type reader struct {
	inv     Invocation
	entries map[uint32]any
}

// The field numbers of Bazel 8.9.0's spawn.proto.
const (
	entryID               = 1
	entryInvocation       = 2
	entryFile             = 3
	entryDirectory        = 4
	entryUnresolvedSymlnk = 5
	entryInputSet         = 6
	entrySpawn            = 7
	entrySymlinkAction    = 8
	entrySymlinkEntrySet  = 9
	entryRunfilesTree     = 10
)

func (rd *reader) entry(log *Log, msg []byte) error {
	var id uint32
	var kind protowire.Number
	var payload []byte
	err := fields(msg, func(num protowire.Number, f field) error {
		switch num {
		case entryID:
			id = uint32(f.v)
		case entryInvocation, entryFile, entryDirectory, entryUnresolvedSymlnk, entryInputSet,
			entrySpawn, entrySymlinkAction, entrySymlinkEntrySet, entryRunfilesTree:
			kind, payload = num, f.b
		}
		return nil
	})
	if err != nil {
		return err
	}
	var value any
	switch kind {
	case entryInvocation:
		if log.Invocation != nil {
			return errors.New("a second Invocation entry")
		}
		inv, err := parseInvocation(payload)
		if err != nil {
			return err
		}
		rd.inv = inv
		log.Invocation = &inv
		return nil
	case entryFile:
		f, err := parseFile(payload)
		if err != nil {
			return err
		}
		value = fileInput(f)
	case entryDirectory:
		d, err := parseDirectory(payload)
		if err != nil {
			return err
		}
		value = d
	case entryUnresolvedSymlnk:
		s, err := parseSymlink(payload)
		if err != nil {
			return err
		}
		value = fileInput(s)
	case entryInputSet:
		s, err := parseInputSet(payload)
		if err != nil {
			return err
		}
		value = s
	case entrySymlinkEntrySet:
		s, err := parseSymlinkEntrySet(payload)
		if err != nil {
			return err
		}
		value = s
	case entryRunfilesTree:
		d, err := rd.runfilesTree(payload)
		if err != nil {
			return err
		}
		value = d
	case entrySpawn:
		s, err := rd.spawn(payload)
		if err != nil {
			return err
		}
		s.Entry = log.Entries
		log.Spawns = append(log.Spawns, s)
		return nil
	case entrySymlinkAction:
		// A symlink action is no spawn, and the expanded log leaves it out too.
		return nil
	default:
		return errors.New("an entry of no type that Bazel 8.9.0's spawn.proto names")
	}
	if id == 0 {
		return nil
	}
	if _, ok := rd.entries[id]; ok {
		return fmt.Errorf("a second entry with ID %d", id)
	}
	rd.entries[id] = value
	return nil
}

// field is one field's value: v for a varint, b for a length-delimited field.
type field struct {
	typ protowire.Type
	v   uint64
	b   []byte
}

// fields calls fn for each field of msg, in order.
func fields(msg []byte, fn func(protowire.Number, field) error) error {
	for len(msg) > 0 {
		num, typ, n := protowire.ConsumeTag(msg)
		if n < 0 {
			return protowire.ParseError(n)
		}
		msg = msg[n:]
		var f field
		f.typ = typ
		switch typ {
		case protowire.VarintType:
			f.v, n = protowire.ConsumeVarint(msg)
		case protowire.BytesType:
			f.b, n = protowire.ConsumeBytes(msg)
		default:
			n = protowire.ConsumeFieldValue(num, typ, msg)
		}
		if n < 0 {
			return fmt.Errorf("field %d: %w", num, protowire.ParseError(n))
		}
		msg = msg[n:]
		if err := fn(num, f); err != nil {
			return err
		}
	}
	return nil
}

// uint32s reads a repeated uint32 field, packed or not.
func uint32s(dst []uint32, f field) ([]uint32, error) {
	if f.typ == protowire.VarintType {
		return append(dst, uint32(f.v)), nil
	}
	b := f.b
	for len(b) > 0 {
		v, n := protowire.ConsumeVarint(b)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		dst = append(dst, uint32(v))
		b = b[n:]
	}
	return dst, nil
}

func parseInvocation(b []byte) (Invocation, error) {
	var inv Invocation
	err := fields(b, func(num protowire.Number, f field) error {
		switch num {
		case 1:
			inv.HashFunctionName = string(f.b)
		case 2:
			inv.WorkspaceRunfilesDirectory = string(f.b)
		case 3:
			inv.SiblingRepositoryLayout = f.v != 0
		case 4:
			inv.ID = string(f.b)
		}
		return nil
	})
	return inv, err
}

func parseDigest(b []byte) (*Digest, error) {
	d := &Digest{}
	err := fields(b, func(num protowire.Number, f field) error {
		switch num {
		case 1:
			d.Hash = string(f.b)
		case 2:
			d.SizeBytes = int64(f.v)
		}
		return nil
	})
	return d, err
}

func parseFile(b []byte) (Input, error) {
	var in Input
	err := fields(b, func(num protowire.Number, f field) error {
		switch num {
		case 1:
			in.Path = string(f.b)
		case 2:
			d, err := parseDigest(f.b)
			if err != nil {
				return err
			}
			in.Digest = d
		}
		return nil
	})
	return in, err
}

func parseDirectory(b []byte) (dirInput, error) {
	var d dirInput
	var files [][]byte
	err := fields(b, func(num protowire.Number, f field) error {
		switch num {
		case 1:
			d.path = string(f.b)
		case 2:
			files = append(files, f.b)
		}
		return nil
	})
	if err != nil {
		return d, err
	}
	for _, fb := range files {
		in, err := parseFile(fb)
		if err != nil {
			return d, err
		}
		in.Path = d.path + "/" + in.Path
		d.files = append(d.files, in)
	}
	return d, nil
}

func parseSymlink(b []byte) (Input, error) {
	var in Input
	err := fields(b, func(num protowire.Number, f field) error {
		switch num {
		case 1:
			in.Path = string(f.b)
		case 2:
			in.SymlinkTarget = string(f.b)
		}
		return nil
	})
	return in, err
}

func parseInputSet(b []byte) (inputSet, error) {
	var s inputSet
	err := fields(b, func(num protowire.Number, f field) error {
		var err error
		switch num {
		case 5:
			s.inputs, err = uint32s(s.inputs, f)
		case 4:
			s.transitive, err = uint32s(s.transitive, f)
		}
		return err
	})
	return s, err
}

func parseSymlinkEntrySet(b []byte) (symlinkEntrySet, error) {
	var s symlinkEntrySet
	err := fields(b, func(num protowire.Number, f field) error {
		switch num {
		case 1:
			var e symlinkEntry
			err := fields(f.b, func(num protowire.Number, f field) error {
				switch num {
				case 1:
					e.path = string(f.b)
				case 2:
					e.id = uint32(f.v)
				}
				return nil
			})
			if err != nil {
				return err
			}
			// A map entry whose key came before keeps its place and takes the new value, as the
			// parsed map of protobuf-java does.
			if i := slices.IndexFunc(s.direct, func(d symlinkEntry) bool { return d.path == e.path }); i >= 0 {
				s.direct[i].id = e.id
			} else {
				s.direct = append(s.direct, e)
			}
		case 2:
			var err error
			s.transitive, err = uint32s(s.transitive, f)
			return err
		}
		return nil
	})
	return s, err
}

// The fields of a Spawn entry.
const (
	spawnArgs            = 1
	spawnEnvVars         = 2
	spawnPlatform        = 3
	spawnInputSetID      = 4
	spawnToolSetID       = 5
	spawnOutputs         = 6
	spawnTargetLabel     = 7
	spawnMnemonic        = 8
	spawnExitCode        = 9
	spawnStatus          = 10
	spawnRunner          = 11
	spawnCacheHit        = 12
	spawnRemotable       = 13
	spawnCacheable       = 14
	spawnRemoteCacheable = 15
	spawnDigest          = 16
	spawnTimeoutMillis   = 17
)

func parseProperty(b []byte) (Property, error) {
	var p Property
	err := fields(b, func(num protowire.Number, f field) error {
		switch num {
		case 1:
			p.Name = string(f.b)
		case 2:
			p.Value = string(f.b)
		}
		return nil
	})
	return p, err
}

func (rd *reader) spawn(b []byte) (Spawn, error) {
	var s Spawn
	var inputSetID, toolSetID uint32
	var outputs []string
	err := fields(b, func(num protowire.Number, f field) error {
		switch num {
		case spawnArgs:
			s.Args = append(s.Args, string(f.b))
		case spawnEnvVars:
			p, err := parseProperty(f.b)
			if err != nil {
				return err
			}
			s.Env = append(s.Env, p)
		case spawnPlatform:
			return fields(f.b, func(num protowire.Number, f field) error {
				if num != 1 {
					return nil
				}
				p, err := parseProperty(f.b)
				if err != nil {
					return err
				}
				s.Platform = append(s.Platform, p)
				return nil
			})
		case spawnInputSetID:
			inputSetID = uint32(f.v)
		case spawnToolSetID:
			toolSetID = uint32(f.v)
		case spawnOutputs:
			return fields(f.b, func(num protowire.Number, f field) error {
				switch num {
				case 5:
					in, err := rd.input(uint32(f.v))
					if err != nil {
						return err
					}
					outputs = append(outputs, inputPath(in))
				case 4:
					outputs = append(outputs, string(f.b))
				}
				return nil
			})
		case spawnTargetLabel:
			s.TargetLabel = string(f.b)
		case spawnMnemonic:
			s.Mnemonic = string(f.b)
		case spawnExitCode:
			s.ExitCode = int32(f.v)
		case spawnStatus:
			s.Status = string(f.b)
		case spawnRunner:
			s.Runner = string(f.b)
		case spawnCacheHit:
			s.CacheHit = f.v != 0
		case spawnRemotable:
			s.Remotable = f.v != 0
		case spawnCacheable:
			s.Cacheable = f.v != 0
		case spawnRemoteCacheable:
			s.RemoteCacheable = f.v != 0
		case spawnDigest:
			d, err := parseDigest(f.b)
			if err != nil {
				return err
			}
			s.Digest = d
		case spawnTimeoutMillis:
			s.TimeoutMillis = int64(f.v)
		}
		return nil
	})
	if err != nil {
		return s, err
	}
	inputs := map[string]Input{}
	if err := rd.visitInputSet(inputSetID, func(in Input) { inputs[in.Path] = in }, nil); err != nil {
		return s, err
	}
	tools := map[string]bool{}
	if err := rd.visitInputSet(toolSetID, func(in Input) { tools[in.Path] = true }, nil); err != nil {
		return s, err
	}
	s.Inputs = make([]Input, 0, len(inputs))
	for path, in := range inputs {
		in.IsTool = tools[path]
		s.Inputs = append(s.Inputs, in)
	}
	slices.SortFunc(s.Inputs, func(a, b Input) int { return cmp.Compare(a.Path, b.Path) })
	slices.Sort(outputs)
	s.Outputs = slices.Compact(outputs)
	return s, nil
}

func inputPath(in any) string {
	switch v := in.(type) {
	case fileInput:
		return v.Path
	case dirInput:
		return v.path
	}
	return ""
}

func (rd *reader) input(id uint32) (any, error) {
	switch v := rd.entries[id].(type) {
	case fileInput, dirInput:
		return v, nil
	case nil:
		return nil, fmt.Errorf("the input %d it refers to is missing", id)
	default:
		return nil, fmt.Errorf("entry %d, which it refers to as an input, is a %T", id, v)
	}
}

func (rd *reader) inputSet(id uint32) (inputSet, error) {
	switch v := rd.entries[id].(type) {
	case inputSet:
		return v, nil
	case nil:
		return inputSet{}, fmt.Errorf("the input set %d it refers to is missing", id)
	default:
		return inputSet{}, fmt.Errorf("entry %d, which it refers to as an input set, is a %T", id, v)
	}
}

func (rd *reader) symlinkEntrySet(id uint32) (symlinkEntrySet, error) {
	switch v := rd.entries[id].(type) {
	case symlinkEntrySet:
		return v, nil
	case nil:
		return symlinkEntrySet{}, fmt.Errorf("the symlink entry set %d it refers to is missing", id)
	default:
		return symlinkEntrySet{}, fmt.Errorf("entry %d, which it refers to as a symlink entry set, is a %T", id, v)
	}
}

// visitInputSet calls visitFile for each file of the set and visitInput (when not nil) for each
// input entry, in SpawnLogReconstructor's postorder: transitive sets before direct entries, each
// left to right, each set and each input once.
func (rd *reader) visitInputSet(id uint32, visitFile func(Input), visitInput func(any)) error {
	if id == 0 {
		return nil
	}
	stack := []uint32{id}
	visits := map[uint32]int{}
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		count, seen := visits[current]
		if seen {
			count = 1
		}
		visits[current] = count
		set, err := rd.inputSet(current)
		if err != nil {
			return err
		}
		if count == 0 {
			stack = append(stack, current)
			for i := len(set.transitive) - 1; i >= 0; i-- {
				if _, ok := visits[set.transitive[i]]; !ok {
					stack = append(stack, set.transitive[i])
				}
			}
			continue
		}
		for _, inputID := range set.inputs {
			if _, ok := visits[inputID]; ok {
				visits[inputID] = 1
				continue
			}
			visits[inputID] = 1
			in, err := rd.input(inputID)
			if err != nil {
				return err
			}
			if visitInput != nil {
				visitInput(in)
			}
			switch v := in.(type) {
			case fileInput:
				visitFile(Input(v))
			case dirInput:
				for _, f := range v.files {
					visitFile(f)
				}
			}
		}
	}
	return nil
}

// The fields of a RunfilesTree entry.
const (
	runfilesPath                = 1
	runfilesInputSetID          = 2
	runfilesSymlinksID          = 3
	runfilesRootSymlinksID      = 4
	runfilesEmptyFiles          = 5
	runfilesRepoMappingManifest = 6
	runfilesLegacyExternal      = 7
)

// orderedFiles is a map from key to file that keeps its first insertion order, as a Java
// LinkedHashMap does.
type orderedFiles struct {
	index map[string]int
	files []Input
}

func (o *orderedFiles) put(key string, f Input) {
	if o.index == nil {
		o.index = map[string]int{}
	}
	if i, ok := o.index[key]; ok {
		o.files[i] = f
		return
	}
	o.index[key] = len(o.files)
	o.files = append(o.files, f)
}

// runfilesTree reconstructs a runfiles tree as a directory of its files at their runfiles paths,
// as SpawnLogReconstructor.reconstructRunfilesDir does, later sources overriding earlier ones:
// symlinks, artifacts at their canonical locations, empty files, root symlinks, the repo mapping
// manifest, and <workspace>/.runfile where the tree would have no workspace directory otherwise.
func (rd *reader) runfilesTree(b []byte) (dirInput, error) {
	var tree struct {
		path                       string
		inputSetID                 uint32
		symlinksID, rootSymlinksID uint32
		emptyFiles                 []string
		repoMapping                *Input
		legacyExternal             bool
	}
	err := fields(b, func(num protowire.Number, f field) error {
		switch num {
		case runfilesPath:
			tree.path = string(f.b)
		case runfilesInputSetID:
			tree.inputSetID = uint32(f.v)
		case runfilesSymlinksID:
			tree.symlinksID = uint32(f.v)
		case runfilesRootSymlinksID:
			tree.rootSymlinksID = uint32(f.v)
		case runfilesEmptyFiles:
			tree.emptyFiles = append(tree.emptyFiles, string(f.b))
		case runfilesRepoMappingManifest:
			in, err := parseFile(f.b)
			if err != nil {
				return err
			}
			tree.repoMapping = &in
		case runfilesLegacyExternal:
			tree.legacyExternal = f.v != 0
		}
		return nil
	})
	if err != nil {
		return dirInput{}, err
	}
	if rd.inv.SiblingRepositoryLayout {
		return dirInput{}, errors.New("a runfiles tree of a log with --experimental_sibling_repository_layout, which this reader does not expand")
	}
	ws := rd.inv.WorkspaceRunfilesDirectory
	var runfiles orderedFiles
	hasWorkspaceDir := tree.legacyExternal
	addSymlinks := func(root bool) error {
		return rd.visitSymlinkEntries(tree.path, ws, tree.legacyExternal, root, tree.symlinksID, tree.rootSymlinksID, func(rel string, files []Input) {
			if strings.HasPrefix(rel, ws+"/") {
				hasWorkspaceDir = true
			}
			for _, f := range files {
				runfiles.put(f.Path, f)
			}
		})
	}
	if err := addSymlinks(false); err != nil {
		return dirInput{}, err
	}
	var artifacts []Input
	var pathErr error
	err = rd.visitInputSet(tree.inputSetID, func(f Input) { artifacts = append(artifacts, f) }, func(in any) {
		repo, _, ok := runfilesPathOf(inputPath(in))
		if !ok {
			pathErr = fmt.Errorf("the runfiles input %q has no runfiles path", inputPath(in))
		}
		if repo == "" {
			hasWorkspaceDir = true
		}
	})
	if err != nil {
		return dirInput{}, err
	}
	if pathErr != nil {
		return dirInput{}, pathErr
	}
	for _, f := range artifacts {
		repo, path, ok := runfilesPathOf(f.Path)
		if !ok {
			return dirInput{}, fmt.Errorf("the runfiles input %q has no runfiles path", f.Path)
		}
		var rels []string
		if repo == "" {
			rels = []string{ws + "/" + path}
		} else {
			rels = []string{repo + "/" + path}
			if tree.legacyExternal {
				rels = append(rels, ws+"/external/"+repo+"/"+path)
			}
		}
		for _, rel := range rels {
			g := f
			g.Path = tree.path + "/" + rel
			runfiles.put(g.Path, g)
		}
	}
	for _, empty := range tree.emptyFiles {
		var p string
		if rest, ok := strings.CutPrefix(empty, "../"); ok {
			p = tree.path + "/" + rest
		} else {
			p = tree.path + "/" + ws + "/" + empty
		}
		runfiles.put(p, Input{Path: p})
	}
	if err := addSymlinks(true); err != nil {
		return dirInput{}, err
	}
	if tree.repoMapping != nil {
		// SpawnLogReconstructor keys this one by the bare name "_repo_mapping", not by its path.
		runfiles.put("_repo_mapping", Input{Path: tree.path + "/_repo_mapping", Digest: tree.repoMapping.Digest})
	}
	if !tree.legacyExternal && !hasWorkspaceDir {
		p := tree.path + "/" + ws + "/.runfile"
		runfiles.put(p, Input{Path: p})
	}
	return dirInput{path: tree.path, files: runfiles.files}, nil
}

// The runfiles path of an exec path, SpawnLogReconstructor's patterns for the default layout.
var (
	generatedRunfilesPath = regexp.MustCompile(`^(?:bazel|blaze)-out/[^/]+/[^/]+/(?:external/([^/]+)/)?(.+)$`)
	sourceRunfilesPath    = regexp.MustCompile(`^(?:external/([^/]+)/)?(.+)$`)
)

// runfilesPathOf returns the repository ("" for the main one) and the repository-relative path
// of an exec path.
func runfilesPathOf(execPath string) (repo, path string, ok bool) {
	m := generatedRunfilesPath.FindStringSubmatch(execPath)
	if m == nil {
		m = sourceRunfilesPath.FindStringSubmatch(execPath)
	}
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// visitSymlinkEntries calls fn with the tree-relative path and the files of each entry of the
// tree's symlinks (or root symlinks), in postorder, as SpawnLogReconstructor does.
func (rd *reader) visitSymlinkEntries(treePath, ws string, legacyExternal, root bool, symlinksID, rootSymlinksID uint32, fn func(rel string, files []Input)) error {
	id := symlinksID
	if root {
		id = rootSymlinksID
	}
	if id == 0 {
		return nil
	}
	stack := []uint32{id}
	visits := map[uint32]int{}
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		count, seen := visits[current]
		if seen {
			count = 1
		}
		visits[current] = count
		set, err := rd.symlinkEntrySet(current)
		if err != nil {
			return err
		}
		if count == 0 {
			stack = append(stack, current)
			for i := len(set.transitive) - 1; i >= 0; i-- {
				if _, ok := visits[set.transitive[i]]; !ok {
					stack = append(stack, set.transitive[i])
				}
			}
			continue
		}
		for _, e := range set.direct {
			var rel string
			switch rest, ok := strings.CutPrefix(e.path, "../"); {
			case root:
				rel = e.path
			case ok:
				rel = rest
			default:
				rel = ws + "/" + e.path
			}
			files, err := rd.symlinkTarget(treePath+"/"+rel, e.id)
			if err != nil {
				return err
			}
			fn(rel, files)
			if legacyExternal && !root && !strings.HasPrefix(rel, ws+"/") {
				legacy := ws + "/external/" + rel
				files, err := rd.symlinkTarget(treePath+"/"+legacy, e.id)
				if err != nil {
					return err
				}
				fn(legacy, files)
			}
		}
	}
	return nil
}

// symlinkTarget is a runfiles symlink's files at its path: an empty file for no target, the
// target file, or each file of the target directory under the symlink's path.
func (rd *reader) symlinkTarget(path string, id uint32) ([]Input, error) {
	if id == 0 {
		return []Input{{Path: path}}, nil
	}
	in, err := rd.input(id)
	if err != nil {
		return nil, err
	}
	switch v := in.(type) {
	case fileInput:
		f := Input(v)
		f.Path = path
		return []Input{f}, nil
	case dirInput:
		files := make([]Input, 0, len(v.files))
		for _, f := range v.files {
			f.Path = path + f.Path[len(v.path):]
			files = append(files, f)
		}
		return files, nil
	}
	return nil, fmt.Errorf("symlink target %d is no input", id)
}

// TestSpawns returns the target's own test spawns, in log order: its TestRunner spawns that do not
// generate test.xml (IsTestXMLGeneration).
func (l *Log) TestSpawns(label string) []*Spawn {
	var spawns []*Spawn
	for i := range l.Spawns {
		if s := &l.Spawns[i]; s.Mnemonic == TestRunnerMnemonic && s.TargetLabel == label && !s.IsTestXMLGeneration() {
			spawns = append(spawns, s)
		}
	}
	return spawns
}

// IsTestXMLGeneration says the spawn is the second TestRunner spawn Bazel 8.9.0 runs for a test
// that wrote no test.xml of its own (EXPERIMENTAL_SPLIT_XML_GENERATION): it runs
// @bazel_tools//tools/test:generate-xml.sh on the test's test.log, and test.xml is its one output.
func (s *Spawn) IsTestXMLGeneration() bool {
	return s.Mnemonic == TestRunnerMnemonic && len(s.Args) > 0 && strings.HasSuffix(s.Args[0], "/tools/test/generate-xml.sh") &&
		len(s.Outputs) == 1 && strings.HasSuffix(s.Outputs[0], "/test.xml")
}

// KeyParts are the four sections the input key encodes.
type KeyParts struct {
	Args     []string
	Env      []Property
	Platform []Property
	// Inputs are read for their Path and Digest; a nil Digest is the empty file's.
	Inputs []Input
}

// KeyParts returns the spawn's arguments, environment, platform and expanded inputs.
func (s *Spawn) KeyParts() KeyParts {
	return KeyParts{Args: s.Args, Env: s.Env, Platform: s.Platform, Inputs: s.Inputs}
}

// InputKey is the spawn's input key. The log's digests must be SHA-256.
func (l *Log) InputKey(s *Spawn) (string, error) {
	if l.Invocation == nil {
		return "", errors.New("the log has no Invocation entry, so its digest function is unknown")
	}
	if l.Invocation.HashFunctionName != "SHA-256" {
		return "", fmt.Errorf("the log's digests are %s, and the input key takes SHA-256", l.Invocation.HashFunctionName)
	}
	return InputKey(s.KeyParts())
}

// InputKeyBytes returns the bytes the input key hashes (legion-input-key/v1, in the package
// documentation). A digest that is not lower-case hex SHA-256 is an error.
func InputKeyBytes(p KeyParts) ([]byte, error) {
	var b []byte
	putString := func(s string) {
		b = binary.BigEndian.AppendUint64(b, uint64(len(s)))
		b = append(b, s...)
	}
	putCount := func(n int) { b = binary.BigEndian.AppendUint64(b, uint64(n)) }
	putString(KeyTag)
	putCount(len(p.Args))
	for _, a := range p.Args {
		putString(a)
	}
	// The environment's values enter the key as the hex SHA-256 of their bytes.
	env := make([]Property, 0, len(p.Env))
	for _, e := range p.Env {
		sum := sha256.Sum256([]byte(e.Value))
		env = append(env, Property{Name: e.Name, Value: hex.EncodeToString(sum[:])})
	}
	for _, section := range [][]Property{env, slices.Clone(p.Platform)} {
		slices.SortFunc(section, func(a, b Property) int {
			return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Value, b.Value))
		})
		putCount(len(section))
		for _, prop := range section {
			putString(prop.Name)
			putString(prop.Value)
		}
	}
	type record struct{ path, digest string }
	records := make([]record, 0, len(p.Inputs))
	for _, in := range p.Inputs {
		digest := EmptySHA256
		if in.Digest != nil {
			digest = in.Digest.Hash
		}
		if !isSHA256Hex(digest) {
			return nil, fmt.Errorf("input %q: digest %q is not lower-case hex SHA-256", in.Path, digest)
		}
		records = append(records, record{in.Path, digest})
	}
	slices.SortFunc(records, func(a, b record) int {
		return cmp.Or(cmp.Compare(a.path, b.path), cmp.Compare(a.digest, b.digest))
	})
	putCount(len(records))
	for _, r := range records {
		putString(r.path)
		putString(r.digest)
	}
	return b, nil
}

// InputKey is the lower-case hex SHA-256 of InputKeyBytes.
func InputKey(p KeyParts) (string, error) {
	b, err := InputKeyBytes(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func isSHA256Hex(s string) bool {
	if len(s) != 2*sha256.Size {
		return false
	}
	for _, c := range []byte(s) {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

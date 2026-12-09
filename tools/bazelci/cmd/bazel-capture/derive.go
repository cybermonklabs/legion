package main

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/sjawhar/legion/tools/bazelci/bep"
)

// A raw repair-one capture names the machine that made it: its scratch, output and tool paths,
// its repository checkout, its host name and its PATH, HOME and TMPDIR. This repository is
// public, so the fixtures under testdata/bazel/repair-one are a derivation of the raw capture,
// which stays outside the repository: each such string is replaced by a neutral one, and
// derivation.txt records the raw and derived SHA-256 of every file and each member left out.
//
// The derivation rewrites strings and nothing else. Build events are rewritten value by value
// (a File's base64 contents decoded first); a compact log's spawn arguments and environment
// values are rewritten field by field, every other field kept byte for byte and the log
// compressed again; a manifest's directory sources and references are rewritten, and its
// directories' test.cache_status members, Bazel's binary records of absolute paths that no
// reader reads, are left out with their files. A report copy (testlogs/) must hold no such
// string, since the manifest records its digest; the cache payloads (bazel-new/), which hold the
// same strings inside digest-named action records, and the driver's kept copies of the native
// files (kept/), which its results hold too, are left out. Every invocation still reads through
// bep.ReadArtifact or bep.ReadInvocation with its original UUID, and no replaced string is left
// in any file, a compressed log or base64 contents included.

// replacement is one capture-machine string and the neutral string a public fixture holds instead.
type replacement struct {
	private, public string
}

func newDeriveRepairOne(o *options, stderr io.Writer) *cobra.Command {
	var raw, rawSHA string
	var pairs []string
	cmd := &cobra.Command{
		Use:   "derive-repair-one",
		Short: "Write the public repair-one fixtures from a raw repair-one capture, each capture-machine string replaced",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if raw == "" {
				return usageError{errors.New("--raw is required")}
			}
			var reps []replacement
			for _, pair := range pairs {
				i := strings.LastIndex(pair, "=")
				if i < 0 {
					return usageError{fmt.Errorf("--replace %q is no PRIVATE=PUBLIC", pair)}
				}
				reps = append(reps, replacement{pair[:i], pair[i+1:]})
			}
			if err := o.resolve(); err != nil {
				return err
			}
			return derivePublic(raw, filepath.Join(o.testdata, "bazel", "repair-one"), reps, rawSHA, stderr)
		},
	}
	f := cmd.Flags()
	f.StringVar(&raw, "raw", "", "the raw tree repair-one captured")
	f.StringVar(&rawSHA, "raw-sha256", "", "the SHA-256 of the retained archive of the raw tree, recorded in derivation.txt")
	f.StringArrayVar(&pairs, "replace", nil, "PRIVATE=PUBLIC: a capture-machine string and its neutral replacement (repeat)")
	return cmd
}

// captureReplacements are the strings of the capture's own machine that a raw capture holds.
func (o *options) captureReplacements(driver string) ([]replacement, error) {
	host, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	executables := [2]string{o.bazel, driver}
	for i := range executables {
		resolved, err := exec.LookPath(executables[i])
		if err != nil {
			return nil, err
		}
		executables[i], err = filepath.Abs(resolved)
		if err != nil {
			return nil, err
		}
	}
	// testdata is <repository>/tools/bazelci/testdata.
	repository := filepath.Dir(filepath.Dir(filepath.Dir(o.testdata)))
	return []replacement{
		{os.Getenv("PATH"), "/capture/path"},
		{o.scratch, "/capture/scratch"},
		{o.outputUserRoot, "/capture/output-user-root"},
		{o.bazeliskHome, "/capture/bazelisk"},
		{executables[0], "/capture/bin/bazel"},
		{executables[1], "/capture/driver/bazel-shards"},
		{repository, "/capture/repository"},
		{os.Getenv("TMPDIR"), "/capture/tmp"},
		{os.Getenv("HOME"), "/capture/home"},
		{host, "capture-host"},
	}, nil
}

// derivePublic writes the public derivation of the raw capture tree raw into out, which must not
// exist.
func derivePublic(raw, out string, reps []replacement, rawSHA string, stderr io.Writer) error {
	if _, err := os.Stat(out); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s must not exist: a derivation never replaces earlier fixtures", out)
	}
	var kept []replacement
	for _, r := range reps {
		switch {
		case r.private == "" || slices.ContainsFunc(kept, func(k replacement) bool { return k.private == r.private }):
			// An empty value names nothing, and the first public value of a repeated one wins.
			continue
		case r.private == "/" || r.public == "" || strings.Contains(r.public, r.private):
			return fmt.Errorf("the replacement %q of a private string is not neutral", r.public)
		}
		kept = append(kept, r)
	}
	// At one position the longest private string wins: a path is replaced whole before any
	// shorter path that is its prefix.
	slices.SortStableFunc(kept, func(a, b replacement) int { return cmp.Compare(len(b.private), len(a.private)) })
	var args []string
	for _, r := range kept {
		args = append(args, r.private, r.public)
	}
	d := &derivation{replacer: strings.NewReplacer(args...), reps: kept}
	err := filepath.WalkDir(raw, func(p string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(raw, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%s is no regular file", rel)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if omitted(rel) {
			d.record = append(d.record, fmt.Sprintf("omitted %s raw %s", rel, sha256Hex(data)))
			return nil
		}
		derived, err := d.file(rel, data)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		if err := d.check(rel, derived); err != nil {
			return err
		}
		target := filepath.Join(out, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, derived, 0o644); err != nil {
			return err
		}
		verb := "kept"
		if !bytes.Equal(data, derived) {
			verb = "rewritten"
		}
		d.record = append(d.record, fmt.Sprintf("%s %s raw %s derived %s", verb, rel, sha256Hex(data), sha256Hex(derived)))
		return nil
	})
	if err != nil {
		return err
	}
	if err := verifyInvocations(raw, out); err != nil {
		return err
	}
	slices.Sort(d.record)
	var b strings.Builder
	b.WriteString("# A derivation of a raw repair-one capture of bazel-capture, not Bazel's own bytes: each path,\n")
	b.WriteString("# host name and environment value of the capture machine is replaced by one of the neutral\n")
	b.WriteString("# values below (bazel-capture's derive.go says what is rewritten and what is left out).\n")
	if rawSHA != "" {
		fmt.Fprintf(&b, "# The retained archive of the raw tree has SHA-256 %s.\n", rawSHA)
	}
	for _, r := range kept {
		fmt.Fprintf(&b, "# neutral value %s\n", r.public)
	}
	b.WriteString(strings.Join(d.record, "\n") + "\n")
	fmt.Fprintf(stderr, "# derived %d records from %s into %s\n", len(d.record), raw, out)
	return os.WriteFile(filepath.Join(out, "derivation.txt"), []byte(b.String()), 0o644)
}

// omitted says the derivation leaves a raw member out (derivePublic's doc says why).
func omitted(rel string) bool {
	parts := strings.Split(rel, "/")
	return slices.Contains(parts, "kept") || slices.Contains(parts, "bazel-new") || path.Base(rel) == "test.cache_status"
}

type derivation struct {
	replacer *strings.Replacer
	reps     []replacement
	record   []string
}

func (d *derivation) file(rel string, data []byte) ([]byte, error) {
	switch base := path.Base(rel); {
	case base == "bep.json":
		return d.events(data)
	case base == "execution-log.binpb.zst":
		return d.compactLog(data)
	case base == "manifest.json":
		return d.manifest(data)
	case strings.Contains("/"+rel, "/testlogs/"):
		if d.replacer.Replace(string(data)) != string(data) {
			return nil, errors.New("a report copy holds a capture-machine string, and the manifest records its digest")
		}
		return data, nil
	}
	return []byte(d.replacer.Replace(string(data))), nil
}

// events rewrites every string value of each build event, decoding a File's base64 contents.
func (d *derivation) events(data []byte) ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.UseNumber()
		var event any
		if err := dec.Decode(&event); err != nil {
			return nil, err
		}
		event, err := d.value(event, "")
		if err != nil {
			return nil, err
		}
		if err := enc.Encode(event); err != nil {
			return nil, err
		}
	}
	return out.Bytes(), nil
}

func (d *derivation) value(v any, key string) (any, error) {
	switch x := v.(type) {
	case string:
		if key != "contents" {
			return d.replacer.Replace(x), nil
		}
		raw, err := base64.StdEncoding.DecodeString(x)
		if err != nil {
			return nil, fmt.Errorf("a File's contents are no base64: %w", err)
		}
		return base64.StdEncoding.EncodeToString([]byte(d.replacer.Replace(string(raw)))), nil
	case []any:
		for i := range x {
			var err error
			if x[i], err = d.value(x[i], ""); err != nil {
				return nil, err
			}
		}
	case map[string]any:
		for k, item := range x {
			var err error
			if x[k], err = d.value(item, k); err != nil {
				return nil, err
			}
		}
	}
	return v, nil
}

// compactLog rewrites each spawn's arguments (Spawn field 1) and environment values
// (EnvironmentVariable field 2 of Spawn field 2); a private string in any other field fails.
func (d *derivation) compactLog(data []byte) ([]byte, error) {
	dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	defer dec.Close()
	entries, err := dec.DecodeAll(data, nil)
	if err != nil {
		return nil, err
	}
	replace := func(b []byte) []byte { return []byte(d.replacer.Replace(string(b))) }
	var out []byte
	for len(entries) > 0 {
		entry, n := protowire.ConsumeBytes(entries)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		entries = entries[n:]
		rewritten, err := rewriteMessage(entry, func(num protowire.Number, spawn []byte) ([]byte, error) {
			if num != 7 {
				return nil, nil
			}
			return rewriteMessage(spawn, func(num protowire.Number, field []byte) ([]byte, error) {
				switch num {
				case 1:
					return replace(field), nil
				case 2:
					return rewriteMessage(field, func(num protowire.Number, value []byte) ([]byte, error) {
						if num == 2 {
							return replace(value), nil
						}
						return nil, nil
					})
				}
				return nil, nil
			})
		})
		if err != nil {
			return nil, err
		}
		out = protowire.AppendBytes(out, rewritten)
	}
	if err := d.check("the decompressed compact log", out); err != nil {
		return nil, err
	}
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	defer enc.Close()
	return enc.EncodeAll(out, nil), nil
}

// rewriteMessage rewrites each length-delimited field that edit answers bytes for, and keeps
// every other field byte for byte.
func rewriteMessage(msg []byte, edit func(protowire.Number, []byte) ([]byte, error)) ([]byte, error) {
	var out []byte
	for len(msg) > 0 {
		num, typ, n := protowire.ConsumeTag(msg)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		m := protowire.ConsumeFieldValue(num, typ, msg[n:])
		if m < 0 {
			return nil, protowire.ParseError(m)
		}
		field := msg[:n+m]
		msg = msg[n+m:]
		if typ == protowire.BytesType {
			payload, _ := protowire.ConsumeBytes(field[n:])
			rewritten, err := edit(num, payload)
			if err != nil {
				return nil, err
			}
			if rewritten != nil {
				out = protowire.AppendTag(out, num, protowire.BytesType)
				out = protowire.AppendBytes(out, rewritten)
				continue
			}
		}
		out = append(out, field...)
	}
	return out, nil
}

// manifest rewrites the directory sources and references, and leaves out each directory's
// test.cache_status member.
func (d *derivation) manifest(data []byte) ([]byte, error) {
	var m bep.Manifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	cacheStatus := func(mem bep.Member) bool { return path.Base(mem.Path) == "test.cache_status" }
	for i := range m.Directories {
		dir := &m.Directories[i]
		dir.Source = d.replacer.Replace(dir.Source)
		dir.Members = slices.DeleteFunc(dir.Members, cacheStatus)
	}
	for i := range m.Results {
		for j := range m.Results[i].Reports {
			rep := &m.Results[i].Reports[j]
			if path.Base(rep.Path) == "test.cache_status" || slices.ContainsFunc(rep.Members, cacheStatus) {
				return nil, errors.New("a report is a test.cache_status that the derivation leaves out")
			}
			ref := &rep.Reference
			ref.Name, ref.URI, ref.SymlinkTargetPath = d.replacer.Replace(ref.Name), d.replacer.Replace(ref.URI), d.replacer.Replace(ref.SymlinkTargetPath)
			for k := range ref.PathPrefix {
				ref.PathPrefix[k] = d.replacer.Replace(ref.PathPrefix[k])
			}
			if ref.Contents != nil {
				ref.Contents = []byte(d.replacer.Replace(string(ref.Contents)))
			}
		}
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// check fails where data holds a private string; a compressed log is checked decompressed, and
// build events with their base64 contents decoded.
func (d *derivation) check(rel string, data []byte) error {
	texts := [][]byte{data}
	switch path.Base(rel) {
	case "execution-log.binpb.zst":
		dec, err := zstd.NewReader(nil, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return err
		}
		plain, err := dec.DecodeAll(data, nil)
		dec.Close()
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		texts = append(texts, plain)
	case "bep.json":
		for _, line := range bytes.Split(data, []byte{'\n'}) {
			var event any
			if json.Unmarshal(line, &event) == nil {
				texts = append(texts, decodedContents(event, "")...)
			}
		}
	}
	for _, text := range texts {
		for _, r := range d.reps {
			if bytes.Contains(text, []byte(r.private)) {
				return fmt.Errorf("%s still holds the capture-machine string replaced by %s", rel, r.public)
			}
		}
	}
	return nil
}

func decodedContents(v any, key string) [][]byte {
	var out [][]byte
	switch x := v.(type) {
	case string:
		if raw, err := base64.StdEncoding.DecodeString(x); key == "contents" && err == nil {
			out = append(out, raw)
		}
	case []any:
		for _, item := range x {
			out = append(out, decodedContents(item, "")...)
		}
	case map[string]any:
		for k, item := range x {
			out = append(out, decodedContents(item, k)...)
		}
	}
	return out
}

// verifyInvocations reads every derived invocation through the readers its tests use and holds
// it to the raw one's UUID, build events and spawns.
func verifyInvocations(raw, out string) error {
	return filepath.WalkDir(out, func(p string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || entry.Name() != "bep.json" {
			return err
		}
		dir := filepath.Dir(p)
		rel, err := filepath.Rel(out, dir)
		if err != nil {
			return err
		}
		derived, err := bep.ReadInvocation(dir)
		if err != nil {
			return fmt.Errorf("the derived invocation %s: %w", rel, err)
		}
		original, err := bep.ReadInvocation(filepath.Join(raw, rel))
		if err != nil {
			return fmt.Errorf("the raw invocation %s: %w", rel, err)
		}
		if (derived.Manifest == nil) != (original.Manifest == nil) || derived.Stream.Started.UUID != original.Stream.Started.UUID ||
			derived.Stream.Events != original.Stream.Events || len(derived.Stream.TestResults) != len(original.Stream.TestResults) ||
			len(derived.Log.Spawns) != len(original.Log.Spawns) {
			return fmt.Errorf("the derived invocation %s is not the raw one's invocation, events and spawns", rel)
		}
		for i := range derived.Log.Spawns {
			a, b := derived.Log.Spawns[i], original.Log.Spawns[i]
			if a.TargetLabel != b.TargetLabel || a.Mnemonic != b.Mnemonic || a.CacheHit != b.CacheHit || a.ExitCode != b.ExitCode ||
				!slices.Equal(a.Outputs, b.Outputs) || (a.Digest == nil) != (b.Digest == nil) {
				return fmt.Errorf("the derived invocation %s changes spawn %d", rel, i)
			}
		}
		for i := range derived.Stream.TestResults {
			a, b := derived.Stream.TestResults[i], original.Stream.TestResults[i]
			if a.ID != b.ID || a.Status != b.Status || a.CachedLocally != b.CachedLocally || a.ExecutionInfo.Strategy != b.ExecutionInfo.Strategy {
				return fmt.Errorf("the derived invocation %s changes TestResult %+v", rel, b.ID)
			}
		}
		return nil
	})
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

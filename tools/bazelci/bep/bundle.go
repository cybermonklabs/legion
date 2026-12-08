package bep

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/bucket"
	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

// BundleInput is what Bundle reads and where it writes, after one invocation.
type BundleInput struct {
	// BEP and ExecLog are the invocation's --build_event_json_file and
	// --execution_log_compact_file. The build events' references must be file:// URIs
	// (--nobuild_event_json_file_path_conversion), so each names a file on the runner.
	BEP     string
	ExecLog string
	// DiskCache is the job's --disk_cache directory. Full-scope collections share the record
	// at <DiskCache>.collected.json, beside the cache and outside both artifact roots.
	// Empty means no disk cache: the cache artifact holds invocation-id.txt alone.
	DiskCache string
	// Scope is what the cache directory takes of the disk cache: every entry, the zero value, or
	// the entries of the test actions the invocation executed. CacheScopeOf gives a CI job's.
	Scope CacheScope
	// Origin is the run's; Bundle sets its BazelUUID from the build events.
	Origin Origin
	// Results and Cache are the two directories Bundle writes; each must be missing or empty.
	Results string
	Cache   string
}

// CacheScope is what a cache directory takes of the job's disk cache.
type CacheScope int

const (
	// CacheEverything retains every ac/ and cas/ file across the job's collections.
	// Each payload takes new or changed files and its executed spawns' available closure.
	CacheEverything CacheScope = iota
	// CacheTestEntries takes the entries of the test actions the invocation executed and the
	// blobs they name alone (copyTestEntries).
	CacheTestEntries
)

// String names the scope, as a log line says what a cache directory took.
func (s CacheScope) String() string {
	if s == CacheTestEntries {
		return "the entries of the test actions it executed"
	}
	return "every entry"
}

// CacheScopeOf is the cache scope of a CI job's invocation in a run of the event on the full ref,
// the job's GITHUB_EVENT_NAME and GITHUB_REF: every entry for a merge group's run, a push,
// scheduled or dispatched run of refs/heads/main and a dispatched run of a refs/heads/scratch/
// branch, whose upload takes every entry, and the test entries alone for every other run, a pull
// request's run, the merge bot's staging run of an automation/merge-bot/* branch and any other run
// of a branch's own code, whose upload takes those alone. A run of a tag named main
// (refs/tags/main) or of a branch scratch-x is no such run. The scope sizes the cache artifact and
// grants nothing: the upload reads each run's scope from GitHub's record of it and applies it to
// whatever the artifact holds.
func CacheScopeOf(event, ref string) CacheScope {
	switch {
	case event == "merge_group",
		ref == "refs/heads/main" && (event == "push" || event == "schedule" || event == "workflow_dispatch"),
		event == "workflow_dispatch" && strings.HasPrefix(ref, "refs/heads/scratch/"):
		return CacheEverything
	}
	return CacheTestEntries
}

// reference is one testActionOutput reference that Bundle copies.
type reference struct {
	result *TestResult
	output int
	file   File
	// source is a file:// reference's local path.
	source string
	// dir is the index of its directory in the plan, and rel its path within it.
	dir int
	rel string
}

// plannedDir is one testlogs/dNNNNNN directory before it is copied.
type plannedDir struct {
	source string
	// whole says the source directory is copied whole (a testlogs directory a test.log names);
	// otherwise only the references in it are copied.
	whole   bool
	origins []OutputRef
	members []Member
}

// Bundle collects one invocation into in.Results and in.Cache (the layout of artifact.go): it
// copies the two native files unchanged, copies each report a TestResult references and each
// testlogs directory that holds a test.log it references (each source once, a symlink kept as a
// symlink and not followed, inline contents written as a file), writes manifest.json, and
// writes invocation-id.txt and the disk cache's ac/ and cas/, as much of them as in.Scope takes.
// Its results do not depend on the scope. It reads no action digest for the results, so a
// result whose spawn has none (the uncached audit) is collected like any other. A compact log cut
// short, and a reference whose file is unavailable, are errors, after which no manifest.json is
// written. Results complete before cache collection starts; a cache collection error leaves
// their validated metadata and reports independently readable.
func Bundle(in BundleInput) (*Manifest, error) {
	stream, err := ReadFile(in.BEP)
	if err != nil {
		return nil, err
	}
	log, err := readWholeLog(in.ExecLog)
	if err != nil {
		return nil, err
	}
	if err := sameInvocation(stream, log, ""); err != nil {
		return nil, err
	}
	if err := emptyDir(in.Results); err != nil {
		return nil, err
	}
	origin := in.Origin
	origin.BazelUUID = stream.Started.UUID
	if err := origin.validate(); err != nil {
		return nil, err
	}
	for _, f := range [][2]string{{in.BEP, "bep.json"}, {in.ExecLog, "execution-log.binpb.zst"}} {
		if _, err := copyFile(f[0], filepath.Join(in.Results, f[1]), nil); err != nil {
			return nil, err
		}
	}
	m := &Manifest{SchemaVersion: SchemaVersion, Origin: origin, Directories: []Directory{}, Results: []ResultReports{}}
	refs, dirs, err := plan(stream)
	if err != nil {
		return nil, err
	}
	var unavailable []error
	for i := range dirs {
		d := &dirs[i]
		dst := filepath.Join(in.Results, filepath.FromSlash(directoryPath(i+1)))
		if err := os.MkdirAll(dst, 0o755); err != nil {
			return nil, err
		}
		if d.whole {
			if err := d.copyWhole(dst, directoryPath(i+1)); err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					return nil, err
				}
				unavailable = append(unavailable, fmt.Errorf("the testlogs directory %s: %w", d.source, err))
			}
		}
	}
	reports := map[*TestResult][]Report{}
	for _, r := range refs {
		rep, err := r.collect(in.Results, dirs)
		if errors.Is(err, fs.ErrNotExist) {
			unavailable = append(unavailable, fmt.Errorf("the report %s of %s (%s) is unavailable: %w", r.file.Name, describe(*r.result), referenceText(r.file), err))
			continue
		}
		if err != nil {
			return nil, err
		}
		reports[r.result] = append(reports[r.result], rep)
	}
	if len(unavailable) > 0 {
		return nil, errors.Join(unavailable...)
	}
	for i, d := range dirs {
		slices.SortFunc(d.members, func(a, b Member) int { return strings.Compare(a.Path, b.Path) })
		m.Directories = append(m.Directories, Directory{Path: directoryPath(i + 1), Source: d.source, Origins: d.origins, Members: d.members})
	}
	for i := range stream.TestResults {
		r := &stream.TestResults[i]
		list := reports[r]
		if list == nil {
			list = []Report{}
		}
		m.Results = append(m.Results, ResultReports{Result: r.ID, Event: r.Event, Reports: list})
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(in.Results, "manifest.json"), append(data, '\n'), 0o644); err != nil {
		return nil, err
	}
	if err := collectCache(in, log, origin.BazelUUID); err != nil {
		return m, fmt.Errorf("cache collection into %s failed (results complete in %s): %w", in.Cache, in.Results, err)
	}
	return m, nil
}

func collectCache(in BundleInput, log *execlog.Log, uuid string) error {
	if err := emptyDir(in.Cache); err != nil {
		return err
	}
	var previous *collectedCache
	record := filepath.Clean(in.DiskCache) + ".collected.json"
	if in.DiskCache != "" && in.Scope != CacheTestEntries {
		var err error
		previous, err = readCollectedCache(record)
		if err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(in.Cache, "invocation-id.txt"), []byte(uuid+"\n"), 0o644); err != nil {
		return err
	}
	dst := filepath.Join(in.Cache, "bazel-new")
	switch {
	case in.DiskCache == "":
		return nil
	case in.Scope == CacheTestEntries:
		return copyTestEntries(log, in.DiskCache, dst)
	default:
		current, err := copyFullCache(log, in.DiskCache, dst, previous)
		if err != nil {
			return err
		}
		return current.write(record)
	}
}

// collectedCache describes the last completed collection of this job's disk cache.
// AC names identify actions, not their mutable result bytes; CAS names are content hashes.
type collectedCache struct {
	AC  map[string]string `json:"ac"`
	CAS map[string]int64  `json:"cas"`
}

func readCollectedCache(record string) (*collectedCache, error) {
	f, err := os.Open(record)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read collection record %s: %w", record, err)
	}
	defer f.Close()
	var previous collectedCache
	decoder := json.NewDecoder(f)
	decoder.DisallowUnknownFields()
	err = decoder.Decode(&previous)
	if err == nil {
		var extra any
		if end := decoder.Decode(&extra); end != io.EOF {
			err = fmt.Errorf("expected the end of the record, got %v", end)
		}
	}
	if err == nil && (previous.AC == nil || previous.CAS == nil) {
		err = errors.New("the record must hold ac and cas maps")
	}
	if err != nil {
		return nil, fmt.Errorf("read collection record %s: %w", record, err)
	}
	return &previous, nil
}

// write replaces the record only after all payload files have completed.
// A failed write leaves the previous record intact, so a later collection takes files again.
func (c *collectedCache) write(record string) error {
	f, err := os.CreateTemp(filepath.Dir(record), ".collected-*")
	if err != nil {
		return fmt.Errorf("write collection record %s: %w", record, err)
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(c)
	err = errors.Join(err, f.Close())
	if err == nil {
		err = os.Rename(f.Name(), record)
	}
	if err != nil {
		return fmt.Errorf("write collection record %s: %w", record, err)
	}
	return nil
}

// copyFullCache takes three sets: new/hash-changed AC, new/size-changed CAS, and every
// executed spawn's own entry and available blob closure, even where collected earlier.
// The first collection takes both trees whole. Missing closure blobs and malformed entries
// cause no new collection error: the unchanged uploader checks the payload and bucket.
func copyFullCache(log *execlog.Log, disk, dst string, previous *collectedCache) (*collectedCache, error) {
	var own map[string]bool
	if previous != nil {
		own = map[string]bool{}
		for i := range log.Spawns {
			s := &log.Spawns[i]
			if s.CacheHit || s.Digest == nil {
				continue
			}
			entry := cachePath("ac", s.Digest.Hash)
			if own[entry] {
				continue
			}
			own[entry] = true
			data, err := os.ReadFile(filepath.Join(disk, entry))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			a, err := bucket.ParseActionResult(data)
			if err != nil {
				continue
			}
			digests := a.Blobs()
			for _, dir := range a.Directories {
				tree, err := os.ReadFile(filepath.Join(disk, cachePath("cas", dir.TreeDigest.Hash)))
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err != nil {
					return nil, err
				}
				files, err := bucket.TreeFiles(tree)
				if err == nil {
					digests = append(digests, files...)
				}
			}
			for _, d := range digests {
				if !bucket.IsEmptyBlob(d) {
					own[cachePath("cas", d.Hash)] = true
				}
			}
		}
	}
	current := previous
	if current == nil {
		current = &collectedCache{AC: map[string]string{}, CAS: map[string]int64{}}
	}
	for _, kind := range []string{"ac", "cas"} {
		root := filepath.Join(disk, kind)
		if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(disk, p)
			if err != nil {
				return err
			}
			target := filepath.Join(dst, rel)
			switch {
			case e.IsDir():
				if previous == nil {
					return os.MkdirAll(target, 0o755)
				}
				return nil
			case e.Type()&fs.ModeSymlink != 0:
				_, err := copyTree(p, target, "", false)
				return err
			case e.Type().IsRegular():
				take := previous == nil || own[rel]
				if kind == "ac" {
					old := current.AC[rel]
					if take || old == "" {
						h := sha256.New()
						if _, err := copyFile(p, target, h); err != nil {
							return err
						}
						current.AC[rel] = hex.EncodeToString(h.Sum(nil))
						return nil
					}
					hash, _, err := FileDigest(p)
					if err != nil {
						return err
					}
					current.AC[rel] = hash
					take = old != hash
				} else {
					info, err := e.Info()
					if err != nil {
						return err
					}
					size, ok := current.CAS[rel]
					take = take || !ok || size != info.Size()
					current.CAS[rel] = info.Size()
				}
				if take {
					_, err := copyFile(p, target, nil)
					return err
				}
				return nil
			default:
				return fmt.Errorf("%s is neither a file, a directory nor a symlink", p)
			}
		})
		if err != nil {
			return nil, err
		}
	}
	return current, nil
}

// copyTestEntries copies from the disk cache disk into dst, in the disk cache's layout, the entry of
// each test spawn the log records as executed with an action digest, a test's own and its test.xml
// generation's, and each blob the entry names: each output file's not held inline, its standard
// output's and error's, and each output directory's Tree, root Directory and every file of the Tree,
// but the empty blob. It copies an entry only where the disk cache holds it and every blob it names
// and where it is a test action's entry of its spawn (bucket.NotTestEntry): a spawn with no entry,
// as a failure has, and an entry that does not parse or is not whole give no payload, as a job with
// no disk cache gives none. A cached spawn's entry, and any entry no executed spawn of the log
// names, an earlier invocation's of the job among them, are not copied. Each file is copied once.
func copyTestEntries(log *execlog.Log, disk, dst string) error {
	done := map[string]bool{}
	for i := range log.Spawns {
		s := &log.Spawns[i]
		if s.CacheHit || s.Mnemonic != execlog.TestRunnerMnemonic || s.Digest == nil {
			continue
		}
		entry := cachePath("ac", s.Digest.Hash)
		if done[entry] {
			continue
		}
		done[entry] = true
		blobs, whole, err := entryBlobs(s, disk, entry)
		if err != nil {
			return err
		}
		if !whole {
			continue
		}
		for _, blob := range blobs {
			if done[blob] {
				continue
			}
			done[blob] = true
			if _, err := copyFile(filepath.Join(disk, blob), filepath.Join(dst, blob), nil); err != nil {
				return err
			}
		}
		// The entry last, after every blob it names.
		if _, err := copyFile(filepath.Join(disk, entry), filepath.Join(dst, entry), nil); err != nil {
			return err
		}
	}
	return nil
}

// entryBlobs reads the entry of the test spawn s at the disk cache's path entry, and answers the
// paths of the blobs it names, less the empty blob, and whether it is whole: a test action's entry
// of s that the disk cache holds with each blob it names. It answers an error only where the disk
// failed.
func entryBlobs(s *execlog.Spawn, disk, entry string) ([]string, bool, error) {
	data, err := os.ReadFile(filepath.Join(disk, entry))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	a, err := bucket.ParseActionResult(data)
	if err != nil || bucket.NotTestEntry(s, a) != "" {
		return nil, false, nil
	}
	digests := a.Blobs()
	for _, dir := range a.Directories {
		tree, err := os.ReadFile(filepath.Join(disk, cachePath("cas", dir.TreeDigest.Hash)))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		files, err := bucket.TreeFiles(tree)
		if err != nil {
			return nil, false, nil
		}
		digests = append(digests, files...)
	}
	blobs := make([]string, 0, len(digests))
	for _, d := range digests {
		if bucket.IsEmptyBlob(d) {
			continue
		}
		blob := cachePath("cas", d.Hash)
		switch _, err := os.Stat(filepath.Join(disk, blob)); {
		case errors.Is(err, fs.ErrNotExist):
			return nil, false, nil
		case err != nil:
			return nil, false, err
		}
		blobs = append(blobs, blob)
	}
	return blobs, true, nil
}

// cachePath is the path of an entry (kind ac) or a blob (kind cas) in a disk cache, relative to
// its root: <kind>/<the hash's first two digits>/<hash>. Each hash it is given is a lower-case
// hex SHA-256, as readWholeLog and bucket.ParseActionResult check, so the path stays inside.
func cachePath(kind, hash string) string {
	return filepath.Join(kind, hash[:2], hash)
}

func referenceText(f File) string {
	switch f.Kind {
	case FileURI:
		return f.URI
	case FileContents:
		return "inline contents"
	case FileSymlink:
		return "a symlink to " + f.SymlinkTargetPath
	}
	return "no content"
}

// emptyDir makes dir, or checks that it is empty.
func emptyDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return os.MkdirAll(dir, 0o755)
	}
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s is not empty: Bundle writes one invocation into a directory of its own", dir)
	}
	return nil
}

// plan assigns each reference a directory: the outermost testlogs directory that a referenced
// test.log names and that holds it, else the directory of the references in its own parent, and
// a directory of its own for inline contents and a symlink reference. Directories are numbered in
// the order of the first reference that needs each.
func plan(stream *Stream) ([]*reference, []plannedDir, error) {
	var refs []*reference
	var containing []string
	for i := range stream.TestResults {
		r := &stream.TestResults[i]
		for j, f := range r.Outputs {
			ref := &reference{result: r, output: j, file: f, dir: -1}
			switch f.Kind {
			case FileURI:
				source, err := sourcePath(f.URI)
				if err != nil {
					return nil, nil, fmt.Errorf("%s %s: %w", describe(*r), f.Name, err)
				}
				ref.source = source
				if f.Name == "test.log" {
					containing = append(containing, filepath.Dir(source))
				}
			case FileContents, FileSymlink:
			default:
				return nil, nil, fmt.Errorf("%s %s: the reference names no URI, contents or symlink", describe(*r), f.Name)
			}
			refs = append(refs, ref)
		}
	}
	// The outermost of nested containing directories: a retry's test_attempts/ lies inside the
	// test's own testlogs directory.
	inside := func(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator)) }
	roots := slices.DeleteFunc(slices.Clone(containing), func(d string) bool {
		return slices.ContainsFunc(containing, func(o string) bool { return o != d && inside(d, o) })
	})
	slices.Sort(roots)
	roots = slices.Compact(roots)
	var dirs []plannedDir
	bySource := map[string]int{}
	for _, ref := range refs {
		origin := OutputRef{Event: ref.result.Event, Output: ref.output}
		switch ref.file.Kind {
		case FileURI:
			key, whole, rel := filepath.Dir(ref.source), false, filepath.Base(ref.source)
			for _, root := range roots {
				if inside(ref.source, root) {
					key, whole = root, true
					rel, _ = filepath.Rel(root, ref.source)
					break
				}
			}
			n, ok := bySource[key]
			if !ok {
				n = len(dirs)
				bySource[key] = n
				dirs = append(dirs, plannedDir{source: key, whole: whole})
			}
			ref.dir, ref.rel = n, filepath.ToSlash(rel)
			if !whole || ref.file.Name == "test.log" {
				dirs[n].origins = append(dirs[n].origins, origin)
			}
		default:
			name := path.Base(ref.file.Name)
			if name == "." || name == "/" || name == ".." || name == "" {
				name = "contents"
			}
			ref.dir, ref.rel = len(dirs), name
			dirs = append(dirs, plannedDir{origins: []OutputRef{origin}})
		}
	}
	return refs, dirs, nil
}

// copyWhole copies the directory's source tree into dst and records its members.
func (d *plannedDir) copyWhole(dst, rel string) error {
	members, err := copyTree(d.source, dst, rel, true)
	d.members = append(d.members, members...)
	return err
}

// collect copies a reference that is not in a whole directory, and returns its association.
func (r *reference) collect(results string, dirs []plannedDir) (Report, error) {
	d := &dirs[r.dir]
	dirPath := directoryPath(r.dir + 1)
	rel := dirPath + "/" + r.rel
	dst := filepath.Join(results, filepath.FromSlash(rel))
	rep := Report{Output: r.output, Reference: r.file, Path: rel, Directory: dirPath}
	switch r.file.Kind {
	case FileContents:
		if err := os.WriteFile(dst, r.file.Contents, 0o644); err != nil {
			return rep, err
		}
		d.members = append(d.members, Member{Path: rel, SHA256: sha256Hex(r.file.Contents), Bytes: int64(len(r.file.Contents))})
	case FileSymlink:
		if err := os.Symlink(r.file.SymlinkTargetPath, dst); err != nil {
			return rep, err
		}
		d.members = append(d.members, Member{Path: rel, SymlinkTarget: r.file.SymlinkTargetPath})
	case FileURI:
		if !d.whole && !slices.ContainsFunc(d.members, func(m Member) bool { return m.Path == rel }) {
			members, err := copyTree(r.source, dst, rel, true)
			if err != nil {
				return rep, err
			}
			d.members = append(d.members, members...)
		}
		if _, err := os.Lstat(dst); err != nil {
			return rep, err
		}
	}
	var under []Member
	for _, m := range d.members {
		switch {
		case m.Path == rel:
			rep.SHA256, rep.Bytes, rep.SymlinkTarget = m.SHA256, m.Bytes, m.SymlinkTarget
			return rep, nil
		case strings.HasPrefix(m.Path, rel+"/"):
			under = append(under, m)
		}
	}
	if len(under) == 0 {
		return rep, fmt.Errorf("%s: %w", rel, fs.ErrNotExist)
	}
	slices.SortFunc(under, func(a, b Member) int { return strings.Compare(a.Path, b.Path) })
	rep.Members = under
	return rep, nil
}

// copyTree copies the file, symlink or directory tree at src to dst, a symlink as a symlink. With
// record, it returns a member for each file and symlink, its path rel joined with the path within
// src, and each file's SHA-256 taken from the bytes as they are copied; without, it returns none.
func copyTree(src, dst, rel string, record bool) ([]Member, error) {
	var members []Member
	err := filepath.WalkDir(src, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		within, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, within)
		memberPath := path.Join(rel, filepath.ToSlash(within))
		switch {
		case e.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if record {
				members = append(members, Member{Path: memberPath, SymlinkTarget: link})
			}
			return os.Symlink(link, target)
		case e.IsDir():
			return os.MkdirAll(target, 0o755)
		case e.Type().IsRegular():
			if !record {
				_, err := copyFile(p, target, nil)
				return err
			}
			h := sha256.New()
			size, err := copyFile(p, target, h)
			if err != nil {
				return err
			}
			members = append(members, Member{Path: memberPath, SHA256: hex.EncodeToString(h.Sum(nil)), Bytes: size})
			return nil
		default:
			return fmt.Errorf("%s is neither a file, a directory nor a symlink", p)
		}
	})
	return members, err
}

// copyFile copies the file src to dst, a file it creates, and answers the bytes it copied; where
// sum is not nil, every byte copied is written to it too.
func copyFile(src, dst string, sum io.Writer) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return 0, err
	}
	var w io.Writer = out
	if sum != nil {
		w = io.MultiWriter(out, sum)
	}
	n, err := io.Copy(w, in)
	if err != nil {
		out.Close()
		return 0, err
	}
	return n, out.Close()
}

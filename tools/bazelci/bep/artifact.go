package bep

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/bazelci/execlog"
)

const SchemaVersion = 1

type Manifest struct {
	SchemaVersion int             `json:"schema_version"`
	Origin        Origin          `json:"origin"`
	Directories   []Directory     `json:"directories"`
	Results       []ResultReports `json:"results"`
}

type Origin struct {
	Repository   string `json:"repository"`
	HeadSHA      string `json:"head_sha"`
	Event        string `json:"event"`
	RunID        int64  `json:"run_id"`
	Attempt      int    `json:"attempt"`
	Job          string `json:"job"`
	Invocation   string `json:"invocation"`
	Architecture string `json:"architecture"`
	Command      string `json:"command"`
	BazelUUID    string `json:"bazel_uuid"`
}

type OutputRef struct {
	Event  int `json:"bep_event"`
	Output int `json:"output"`
}

type Member struct {
	Path          string `json:"path"`
	SHA256        string `json:"sha256,omitempty"`
	Bytes         int64  `json:"bytes"`
	SymlinkTarget string `json:"symlink_target,omitempty"`
}

type Directory struct {
	Path    string      `json:"path"`
	Source  string      `json:"source"`
	Origins []OutputRef `json:"origins"`
	Members []Member    `json:"members"`
}

type ResultReports struct {
	Result  ResultID `json:"result"`
	Event   int      `json:"bep_event"`
	Reports []Report `json:"reports"`
}

type Report struct {
	Output        int      `json:"output"`
	Reference     File     `json:"reference"`
	Path          string   `json:"path"`
	Directory     string   `json:"directory"`
	SHA256        string   `json:"sha256,omitempty"`
	Bytes         int64    `json:"bytes"`
	SymlinkTarget string   `json:"symlink_target,omitempty"`
	Members       []Member `json:"members,omitempty"`
}

type Artifact struct {
	Dir      string
	Manifest *Manifest
	Stream   *Stream
	Log      *execlog.Log
}

func ReadNative(events, compact io.Reader) (*Stream, *execlog.Log, error) {
	stream, err := Read(events)
	if err != nil {
		return nil, nil, err
	}
	log, err := execlog.Read(compact)
	if err != nil {
		return nil, nil, err
	}
	if err := validateWholeLog(log); err != nil {
		return nil, nil, err
	}
	if err := sameInvocation(stream, log, ""); err != nil {
		return nil, nil, err
	}
	return stream, log, nil
}

func ReadArtifact(dir string) (*Artifact, error) {
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(root, "manifest.json"))
	if err != nil {
		return nil, err
	}
	m := &Manifest{}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(m); err != nil {
		return nil, fmt.Errorf("manifest.json: %w", err)
	}
	a := &Artifact{Dir: root, Manifest: m}
	if m.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("manifest.json: schema version %d, and this reader reads %d", m.SchemaVersion, SchemaVersion)
	}
	if err := m.Origin.validate(); err != nil {
		return nil, fmt.Errorf("manifest.json: %w", err)
	}
	if a.Stream, a.Log, err = readPair(root, m.Origin.BazelUUID); err != nil {
		return nil, err
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	v := &validator{root: root, realRoot: realRoot, hashIsSHA256: a.Log.Invocation.HashFunctionName == "SHA-256", dirs: map[string]*Directory{}, inDir: map[string]string{}}
	for i := range m.Directories {
		if err := v.directory(i, &m.Directories[i]); err != nil {
			return nil, err
		}
	}
	if err := v.results(m, a.Stream); err != nil {
		return nil, err
	}
	return a, nil
}

func ReadInvocation(dir string) (*Artifact, error) {
	if _, err := os.Lstat(filepath.Join(dir, "manifest.json")); err == nil {
		return ReadArtifact(dir)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	a := &Artifact{Dir: root}
	if a.Stream, a.Log, err = readPair(root, ""); err != nil {
		return nil, err
	}
	return a, nil
}

func readPair(root, manifestUUID string) (*Stream, *execlog.Log, error) {
	stream, err := ReadFile(filepath.Join(root, "bep.json"))
	if err != nil {
		return nil, nil, err
	}
	log, err := readWholeLog(filepath.Join(root, "execution-log.binpb.zst"))
	if err != nil {
		return nil, nil, err
	}
	if err := sameInvocation(stream, log, manifestUUID); err != nil {
		return nil, nil, err
	}
	return stream, log, nil
}

func (a *Artifact) ReadReport(r TestResult, output int) ([]byte, error) {
	if output < 0 || output >= len(r.Outputs) {
		return nil, fmt.Errorf("%s has no reference %d", describe(r), output)
	}
	ref := r.Outputs[output]
	if a.Manifest != nil {
		for _, rr := range a.Manifest.Results {
			if rr.Event != r.Event {
				continue
			}
			rep := rr.Reports[output]
			if rep.SymlinkTarget != "" || len(rep.Members) > 0 {
				return nil, fmt.Errorf("%s: the copy of %s is no file", describe(r), ref.Name)
			}
			return os.ReadFile(filepath.Join(a.Dir, filepath.FromSlash(rep.Path)))
		}
		return nil, fmt.Errorf("%s: the manifest associates no report with it", describe(r))
	}
	switch ref.Kind {
	case FileContents:
		return ref.Contents, nil
	case FileURI:
		source, err := sourcePath(ref.URI)
		if err != nil {
			return nil, err
		}
		return os.ReadFile(source)
	}
	return nil, fmt.Errorf("%s: the reference %s names no file", describe(r), ref.Name)
}

func readWholeLog(path string) (*execlog.Log, error) {
	log, err := execlog.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := validateWholeLog(log); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return log, nil
}

func validateWholeLog(log *execlog.Log) error {
	if log.Cut != nil {
		return fmt.Errorf("%w, so the pair misses each spawn after it", log.Cut)
	}
	for i := range log.Spawns {
		if d := log.Spawns[i].Digest; d != nil && !execlog.IsSHA256Hex(d.Hash) {
			return fmt.Errorf("the spawn of %q names the action digest %q, which is no lower-case hex SHA-256", log.Spawns[i].TargetLabel, d.Hash)
		}
	}
	return nil
}

func (o Origin) validate() error {
	missing := []string{}
	for name, value := range map[string]string{
		"repository": o.Repository, "event": o.Event, "job": o.Job, "invocation": o.Invocation,
		"architecture": o.Architecture, "command": o.Command, "bazel_uuid": o.BazelUUID,
	} {
		if value == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return fmt.Errorf("the origin has no %s", strings.Join(missing, ", "))
	}
	if len(o.HeadSHA) != 40 || strings.Trim(o.HeadSHA, "0123456789abcdef") != "" {
		return fmt.Errorf("the origin's head_sha %q is no 40-digit lower-case hex commit", o.HeadSHA)
	}
	if o.RunID <= 0 || o.Attempt < 1 {
		return fmt.Errorf("the origin's run_id %d and attempt %d, and both start at 1", o.RunID, o.Attempt)
	}
	return nil
}

func sameInvocation(s *Stream, log *execlog.Log, manifestUUID string) error {
	if s.Started == nil || s.Started.UUID == "" {
		return errors.New("bep.json has no BuildStarted.uuid, so the pair is incomplete")
	}
	if log.Invocation == nil || log.Invocation.ID == "" {
		return errors.New("the compact execution log has no Invocation.id, so the pair is incomplete")
	}
	if s.Started.UUID != log.Invocation.ID {
		return fmt.Errorf("bep.json's BuildStarted.uuid %s and the compact log's Invocation.id %s differ: they are two invocations", s.Started.UUID, log.Invocation.ID)
	}
	if manifestUUID != "" && manifestUUID != s.Started.UUID {
		return fmt.Errorf("manifest.json's bazel_uuid %s is not the invocation's %s", manifestUUID, s.Started.UUID)
	}
	return nil
}

type validator struct {
	root         string
	realRoot     string
	hashIsSHA256 bool
	dirs         map[string]*Directory
	inDir        map[string]string
	members      map[string]Member
}

func directoryPath(n int) string { return fmt.Sprintf("testlogs/d%06d", n) }

func (v *validator) directory(i int, d *Directory) error {
	if want := directoryPath(i + 1); d.Path != want {
		return fmt.Errorf("directory %d is %q, want %q", i, d.Path, want)
	}
	if d.Source != "" && !filepath.IsAbs(d.Source) {
		return fmt.Errorf("%s: source %q is not absolute", d.Path, d.Source)
	}
	if len(d.Origins) == 0 {
		return fmt.Errorf("%s: no reference it was copied for", d.Path)
	}
	v.dirs[d.Path] = d
	if v.members == nil {
		v.members = map[string]Member{}
	}
	listed := map[string]bool{}
	for _, mem := range d.Members {
		if !within(mem.Path, d.Path) {
			return fmt.Errorf("%s: member %q is outside it", d.Path, mem.Path)
		}
		if listed[mem.Path] {
			return fmt.Errorf("%s: member %q is listed twice", d.Path, mem.Path)
		}
		listed[mem.Path] = true
		if err := v.check(mem.Path, mem.SHA256, mem.Bytes, mem.SymlinkTarget); err != nil {
			return err
		}
		v.inDir[mem.Path] = d.Path
		v.members[mem.Path] = mem
	}
	full, err := v.resolve(d.Path)
	if err != nil {
		return err
	}
	return filepath.WalkDir(full, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, err := filepath.Rel(v.root, p)
		if err != nil {
			return err
		}
		if !listed[filepath.ToSlash(rel)] {
			return fmt.Errorf("%s holds %s, which its members do not list", d.Path, filepath.ToSlash(rel))
		}
		return nil
	})
}

func within(rel, dir string) bool {
	return rel == path.Clean(rel) && !path.IsAbs(rel) && strings.HasPrefix(rel, dir+"/")
}

func (v *validator) resolve(rel string) (string, error) {
	if rel == "" || rel != path.Clean(rel) || path.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") || !strings.HasPrefix(rel, "testlogs/") {
		return "", fmt.Errorf("the path %q is not a clean path inside the artifact's testlogs/", rel)
	}
	full := filepath.Join(v.root, filepath.FromSlash(rel))
	parent, err := filepath.EvalSymlinks(filepath.Dir(full))
	if err != nil {
		return "", err
	}
	if parent != v.realRoot && !strings.HasPrefix(parent, v.realRoot+string(filepath.Separator)) {
		return "", fmt.Errorf("the path %q leaves the artifact through a symlink", rel)
	}
	return full, nil
}

func (v *validator) check(rel, sha string, size int64, symlink string) error {
	full, err := v.resolve(rel)
	if err != nil {
		return err
	}
	info, err := os.Lstat(full)
	if err != nil {
		return err
	}
	if symlink != "" {
		if info.Mode()&fs.ModeSymlink == 0 {
			return fmt.Errorf("%s is no symlink", rel)
		}
		target, err := os.Readlink(full)
		if err != nil {
			return err
		}
		if target != symlink {
			return fmt.Errorf("%s points at %q, and the manifest says %q", rel, target, symlink)
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", rel)
	}
	gotSHA, gotSize, err := FileDigest(full)
	if err != nil {
		return err
	}
	if gotSHA != sha || gotSize != size {
		return fmt.Errorf("%s has SHA-256 %s and %d bytes, and the manifest says %s and %d", rel, gotSHA, gotSize, sha, size)
	}
	return nil
}

func FileDigest(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func (v *validator) results(m *Manifest, s *Stream) error {
	if len(m.Results) != len(s.TestResults) {
		return fmt.Errorf("manifest.json has %d results, and bep.json %d TestResult events", len(m.Results), len(s.TestResults))
	}
	origins := map[OutputRef]string{}
	for _, d := range m.Directories {
		for _, o := range d.Origins {
			origins[o] = d.Path
		}
	}
	for i, r := range m.Results {
		tr := s.TestResults[i]
		if r.Event != tr.Event {
			return fmt.Errorf("result %d names event %d, and bep.json's TestResult %d is event %d", i, r.Event, i, tr.Event)
		}
		if r.Result != tr.ID {
			return fmt.Errorf("result %d is %+v, and event %d reports %+v", i, r.Result, tr.Event, tr.ID)
		}
		if r.Reports == nil {
			return fmt.Errorf("%s: no report list (a result with no report has an empty one)", describe(tr))
		}
		if len(r.Reports) != len(tr.Outputs) {
			return fmt.Errorf("%s: %d reports for its %d references", describe(tr), len(r.Reports), len(tr.Outputs))
		}
		for j, rep := range r.Reports {
			if rep.Output != j {
				return fmt.Errorf("%s: report %d names reference %d", describe(tr), j, rep.Output)
			}
			if !rep.Reference.Equal(tr.Outputs[j]) {
				return fmt.Errorf("%s: report %d is for %+v, and the event's reference %d is %+v", describe(tr), j, rep.Reference, j, tr.Outputs[j])
			}
			if err := v.report(tr, rep); err != nil {
				return fmt.Errorf("%s %s: %w", describe(tr), rep.Reference.Name, err)
			}
			if d, ok := origins[OutputRef{tr.Event, j}]; ok && d != rep.Directory {
				return fmt.Errorf("%s %s: copied for %s but associated with %s", describe(tr), rep.Reference.Name, d, rep.Directory)
			}
			delete(origins, OutputRef{tr.Event, j})
		}
	}
	if len(origins) > 0 {
		o := slices.MinFunc(slices.Collect(maps.Keys(origins)), func(a, b OutputRef) int {
			return cmp.Or(cmp.Compare(a.Event, b.Event), cmp.Compare(a.Output, b.Output))
		})
		return fmt.Errorf("%s names the origin %+v, which is no reference's", origins[o], o)
	}
	return nil
}

func describe(r TestResult) string {
	return fmt.Sprintf("%s (run %d, shard %d, attempt %d)", r.ID.Label, r.ID.Run, r.ID.Shard, r.ID.Attempt)
}

func (v *validator) report(tr TestResult, rep Report) error {
	d, ok := v.dirs[rep.Directory]
	if !ok {
		return fmt.Errorf("the directory %q is not in the manifest", rep.Directory)
	}
	if !within(rep.Path, d.Path) {
		return fmt.Errorf("the path %q is not inside %s", rep.Path, d.Path)
	}
	ref := rep.Reference
	switch ref.Kind {
	case FileURI:
		source, err := sourcePath(ref.URI)
		if err != nil {
			return err
		}
		rel, ok := strings.CutPrefix(source, d.Source+"/")
		if d.Source == "" || !ok || rep.Path != d.Path+"/"+filepath.ToSlash(rel) {
			return fmt.Errorf("%s is no copy of %s: %s copies %q", rep.Path, ref.URI, d.Path, d.Source)
		}
	case FileContents:
		full, err := v.resolve(rep.Path)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return err
		}
		if !bytes.Equal(data, ref.Contents) {
			return fmt.Errorf("%s does not hold the reference's inline contents", rep.Path)
		}
	case FileSymlink:
		if rep.SymlinkTarget != ref.SymlinkTargetPath {
			return fmt.Errorf("the symlink target %q is not the reference's %q", rep.SymlinkTarget, ref.SymlinkTargetPath)
		}
	default:
		return errors.New("the reference names no URI, contents or symlink")
	}
	if len(rep.Members) > 0 {
		for _, mem := range rep.Members {
			if !strings.HasPrefix(mem.Path, rep.Path+"/") || v.members[mem.Path] != mem || v.inDir[mem.Path] != d.Path {
				return fmt.Errorf("the member %q of %s is not that directory's member as its directory lists it", mem.Path, rep.Path)
			}
		}
		return nil
	}
	if mem, ok := v.members[rep.Path]; !ok || v.inDir[rep.Path] != d.Path || mem.SHA256 != rep.SHA256 || mem.Bytes != rep.Bytes || mem.SymlinkTarget != rep.SymlinkTarget {
		return fmt.Errorf("%s is not listed in %s as the report says", rep.Path, d.Path)
	}
	if rep.SymlinkTarget == "" && v.hashIsSHA256 {
		if ref.Digest != "" && ref.Digest != rep.SHA256 {
			return fmt.Errorf("the copy's SHA-256 %s is not the reference's digest %s", rep.SHA256, ref.Digest)
		}
		if ref.Length != 0 && ref.Length != rep.Bytes {
			return fmt.Errorf("the copy's %d bytes are not the reference's length %d", rep.Bytes, ref.Length)
		}
	}
	return nil
}

func sourcePath(uri string) (string, error) {
	u, err := url.Parse(uri)
	if err != nil {
		return "", err
	}
	if u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") || !path.IsAbs(u.Path) {
		return "", fmt.Errorf("the reference %s is no file:// URI of a local path: run Bazel with --nobuild_event_json_file_path_conversion", uri)
	}
	return filepath.FromSlash(path.Clean(u.Path)), nil
}

func (f File) LocalPath() (string, error) {
	if f.Kind != FileURI {
		return "", fmt.Errorf("the reference %q holds no URI", f.Name)
	}
	return sourcePath(f.URI)
}

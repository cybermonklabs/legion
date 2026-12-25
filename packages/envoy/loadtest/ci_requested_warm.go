package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	crWarmDir     = "warm"
	crWarmArchive = "warm-census.tar"
	crWarmDigest  = "warm-census.sha256"
)

type crRetainRecord struct {
	Command string    `json:"command"`
	Name    string    `json:"name"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended"`
	Exit    int       `json:"exit"`
	Output  []string  `json:"output"`
	Error   string    `json:"error,omitempty"`
}

type crWarmCensus struct {
	Dir     string         `json:"dir"`
	Archive string         `json:"archive"`
	SHA256  string         `json:"sha256"`
	Retain  crRetainRecord `json:"retain"`
}

type crManifestFile struct {
	File           string          `json:"file"`
	Cutoff         time.Time       `json:"cutoff"`
	ObserverTarget uint64          `json:"observer_target_seq,omitempty"`
	Lines          int             `json:"lines"`
	Size           int64           `json:"size"`
	SHA256         string          `json:"sha256"`
	Sealed         *crSealedSource `json:"sealed,omitempty"`
}

type crCensusFile struct {
	Phase   string             `json:"phase"`
	End     time.Time          `json:"end"`
	Entries []crCensusEntry    `json:"entries"`
	Verify  []*crVerifyEpisode `json:"verify"`
	Read    []*crReadEvidence  `json:"read"`
	GiveUps []crLogLine        `json:"give_ups"`
}

func crWarmView(run crRunRecord, w time.Time) crRunRecord {
	run.View, run.WarmEnd, run.ObservationEnd, run.Ended = crWarmDir, w, w, w
	run.Completed = !run.T0.IsZero() && !w.Before(run.MeasuredEnd.Add(run.Timing.Drain))
	return run
}

type crCut struct {
	At        time.Time
	KV, Notes uint64
}

func crCutOf(at time.Time, observers []crBoundaryObserver) crCut {
	c := crCut{At: at}
	for _, o := range observers {
		if o.Stream == crKVStream {
			c.KV = o.cut()
		} else {
			c.Notes = o.cut()
		}
	}
	return c
}

func (c crCut) by(t time.Time) bool          { return !t.IsZero() && !t.After(c.At) }
func (c crCut) kv(e crKVEntry) bool          { return e.Rev <= c.KV && c.by(e.T) }
func (c crCut) note(n crNotification) bool   { return n.Seq <= c.Notes && c.by(n.T) }
func (c crCut) call(r crGitHubRequest) bool  { return c.by(r.Done) }
func (c crCut) head(h crHeadEvent) bool      { return c.by(h.T) }
func (c crCut) arrival(a crArrival) bool     { return c.by(a.Finished) }
func (c crCut) webhook(d crWebhookLine) bool { return c.by(d.Done) }
func (c crCut) lease(l crLeaseSample) bool   { return c.by(l.T) }
func (c crCut) record(r crRecordRow) bool {
	if r.Gap != nil {
		return r.Gap.After.IsZero() || c.by(r.Gap.After)
	}
	return c.by(r.T)
}

type crKeepLine func(line []byte) (bool, error)

func crKeepInto[T any](rows *[]T, keep func(T) bool) crKeepLine {
	return func(line []byte) (bool, error) {
		var row T
		if err := json.Unmarshal(line, &row); err != nil {
			return false, err
		}
		if !keep(row) {
			return false, nil
		}
		*rows = append(*rows, row)
		return true, nil
	}
}

func crReadLine(r *bufio.Reader) ([]byte, error) {
	line, err := r.ReadSlice('\n')
	if !errors.Is(err, bufio.ErrBufferFull) {
		return line, err
	}
	long := slices.Clone(line)
	for errors.Is(err, bufio.ErrBufferFull) {
		line, err = r.ReadSlice('\n')
		long = append(long, line...)
	}
	return long, err
}

func crWriteManifested(dir, name string, w time.Time, v any, indent bool) (crManifestFile, error) {
	var raw []byte
	var err error
	if indent {
		raw, err = json.MarshalIndent(v, "", "  ")
	} else {
		raw, err = json.Marshal(v)
	}
	if err != nil {
		return crManifestFile{}, err
	}
	raw = append(raw, '\n')
	m := crManifestFile{File: name, Cutoff: w, Lines: bytes.Count(raw, []byte("\n")), Size: int64(len(raw)), SHA256: sha256Hex(raw)}
	return m, writeFileAtomic(filepath.Join(dir, name), raw, 0o600)
}

func (c crCut) logLines(file, process string, into *[]crLogLine) crKeepLine {
	var at time.Time
	return func(line []byte) (bool, error) {
		raw := strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r")
		l, timed, relevant, err := crLogLineOf(file, process, raw)
		if err != nil {
			return false, err
		}
		if timed {
			at = l.T
		}
		if !c.by(at) {
			return false, nil
		}
		if relevant {
			*into = append(*into, l)
		}
		return true, nil
	}
}

type crCutCopy struct {
	f     *os.File
	w     *bufio.Writer
	sha   hash.Hash
	lines int
	size  int64
	err   error
}

func (c *crCutCopy) add(line []byte) {
	c.sha.Write(line)
	c.lines++
	c.size += int64(len(line))
	if c.err == nil {
		_, c.err = c.w.Write(line)
	}
}

func (c *crCutCopy) close() error {
	err := c.err
	if err == nil {
		err = c.w.Flush()
	}
	if closeErr := c.f.Close(); err == nil {
		err = closeErr
	}
	return err
}

func crSealWarm(out string, s crSeal) (crWarmCensus, error) {
	census := crWarmCensus{Dir: crWarmDir, Archive: crWarmArchive}
	dir := filepath.Join(out, crWarmDir)
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o700); err != nil {
		return census, err
	}
	copies := map[string]*crCutCopy{}
	closeCopies := func() error {
		var err error
		for _, c := range copies {
			if closeErr := c.close(); err == nil {
				err = closeErr
			}
		}
		return err
	}
	for _, src := range crSources {
		if src.cold {
			continue
		}
		f, err := os.OpenFile(filepath.Join(dir, src.file), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			_ = closeCopies()
			return census, err
		}
		copies[src.file] = &crCutCopy{f: f, w: bufio.NewWriterSize(f, 64<<10), sha: sha256.New()}
	}
	seals, _ := crReadSeals(out)
	seals = crSealsAt(append(slices.DeleteFunc(seals, func(x crSeal) bool { return x.Number >= s.Number }), s), s.At)
	ev := crReadSealed(out, &seals[len(seals)-1], seals, func(src crSource) func(line []byte) {
		if c := copies[src.file]; c != nil {
			return c.add
		}
		return nil
	})
	if err := closeCopies(); err != nil {
		return census, err
	}
	c := crCutOf(s.At, ev.observers)
	var manifest []crManifestFile
	for _, src := range crSources {
		cut := copies[src.file]
		if cut == nil {
			continue
		}
		sealed := s.source(src.file)
		m := crManifestFile{File: src.file, Cutoff: s.At, Lines: cut.lines, Size: cut.size, SHA256: hex.EncodeToString(cut.sha.Sum(nil)), Sealed: &sealed}
		switch src.file {
		case crFileKV:
			m.ObserverTarget = c.KV
		case crFileNotifications:
			m.ObserverTarget = c.Notes
		}
		manifest = append(manifest, m)
	}
	r := newCrSealReader(dir, seals).phase(s.At)
	r.read[crKeyOf(&r.seals[len(r.seals)-1])] = ev
	j, invalid, held := crJudgePhase(r, r.seals, s.At, &s, crJudgeWarmSeal)
	selected, _ := r.run(held)
	j.Invalid = crSettle(j, invalid)
	crDecide(j, selected.Mode, len(j.Invalid) == 0)
	run, err := crWriteManifested(dir, "run.json", s.At, crWarmView(ev.run, s.At), true)
	if err != nil {
		return census, err
	}
	phase, err := crSavePhase(dir, j, s.At)
	if err != nil {
		return census, err
	}
	manifest = append(append(manifest, run), phase...)
	if err := crWriteJSON(filepath.Join(dir, "manifest.json"), manifest); err != nil {
		return census, err
	}
	archive, err := crPackWarm(dir, s.At)
	if err != nil {
		return census, err
	}
	if err := writeFileAtomic(filepath.Join(out, crWarmArchive), archive, 0o600); err != nil {
		return census, err
	}
	census.SHA256 = sha256Hex(archive)
	return census, writeFileAtomic(filepath.Join(out, crWarmDigest), []byte(census.SHA256+"  "+crWarmArchive+"\n"), 0o600)
}

func crSavePhase(dir string, j *crJudgment, w time.Time) ([]crManifestFile, error) {
	summary, err := crWriteManifested(dir, "summary.json", w, j, true)
	if err != nil {
		return nil, err
	}
	census, err := crWriteManifested(dir, "census.json", w, crCensusOf(j), false)
	if err != nil {
		return nil, err
	}
	manifest := []crManifestFile{summary, census}
	if j.Reproduction != nil {
		reproduction, err := crWriteManifested(dir, "reproduction.json", w, j.Reproduction, true)
		if err != nil {
			return nil, err
		}
		manifest = append(manifest, reproduction)
	}
	return manifest, nil
}

func crCensusOf(j *crJudgment) crCensusFile {
	return crCensusFile{Phase: j.Phase, End: j.End, Entries: j.Entries, Verify: j.Verify, Read: j.Reads, GiveUps: j.GiveUps}
}

func crPackWarm(dir string, w time.Time) ([]byte, error) {
	var names []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		names = append(names, filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			return nil, err
		}
		header := &tar.Header{Typeflag: tar.TypeReg, Name: crWarmDir + "/" + name, Mode: 0o600, Size: int64(len(raw)), ModTime: w.Truncate(time.Second), Format: tar.FormatUSTAR}
		if err := tw.WriteHeader(header); err != nil {
			return nil, err
		}
		if _, err := tw.Write(raw); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type crArchiveMember struct {
	size   int64
	sha256 string
}

func crUnpackWarm(archive []byte, names ...string) (map[string][]byte, map[string]crArchiveMember, error) {
	files, members := map[string][]byte{}, map[string]crArchiveMember{}
	tr := tar.NewReader(bytes.NewReader(archive))
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files, members, nil
		}
		if err != nil {
			return nil, nil, err
		}
		raw := make([]byte, header.Size)
		if _, err := io.ReadFull(tr, raw); err != nil {
			return nil, nil, err
		}
		members[header.Name] = crArchiveMember{size: header.Size, sha256: sha256Hex(raw)}
		if slices.Contains(names, header.Name) {
			files[header.Name] = raw
		}
	}
}

func crRetainedName(sha256 string) string { return "warm-census-" + sha256 + ".tar" }

func crRetain(ctx context.Context, command, archive, name string, bound time.Duration) crRetainRecord {
	r := crRetainRecord{Command: command, Name: name, Started: time.Now().UTC(), Exit: -1}
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command, "sh", archive, name)
	cmd.Dir = filepath.Dir(archive)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	output, err := cmd.CombinedOutput()
	r.Ended = time.Now().UTC()
	if cmd.ProcessState != nil {
		r.Exit = cmd.ProcessState.ExitCode()
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		r.Error = fmt.Sprintf("did not return within %s: %v", bound, err)
	case err != nil:
		r.Error = err.Error()
	}
	if text := strings.TrimRight(string(output), "\n"); text != "" {
		r.Output = strings.Split(text, "\n")
	}
	return r
}

func (r crRetainRecord) retained() bool { return r.Exit == 0 && r.Error == "" && !r.Ended.IsZero() }

func crAfterRetention(ctx context.Context, record *crRunRecord, retain func(context.Context) crRetainRecord, appended func(from time.Time) error) error {
	r := retain(ctx)
	record.WarmCensus.Retain = r
	for _, line := range r.Output {
		fmt.Fprintln(os.Stderr, "ci-requested: retain: "+line)
	}
	if !r.retained() {
		return fmt.Errorf("the warm census was not retained outside the pod (exit %d %s): the run stops before the appended preparation and the cold signal, and the warm verdict stands", r.Exit, r.Error)
	}
	record.Retained = r.Ended
	return appended(r.Ended)
}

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
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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
	File           string    `json:"file"`
	Source         string    `json:"source,omitempty"`
	Cutoff         time.Time `json:"cutoff"`
	ObserverTarget uint64    `json:"observer_target_seq,omitempty"`
	Lines          int       `json:"lines"`
	SourceLines    int       `json:"source_lines,omitempty"`
	Size           int64     `json:"size"`
	SHA256         string    `json:"sha256"`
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
	v := run
	v.View, v.WarmEnd, v.ObservationEnd, v.Ended, v.Errors = crWarmDir, w, w, w, nil
	v.Completed = !run.T0.IsZero() && !w.Before(run.MeasuredEnd.Add(run.Timing.Drain))
	v.Processes = nil
	for _, p := range run.Processes {
		if p.Started.After(w) {
			continue
		}
		if p.Exited.After(w) {
			p.Exited, p.Exit, p.Unexpected = time.Time{}, "", false
		}
		v.Processes = append(v.Processes, p)
	}
	if v.Kill.Takeover.T.After(w) {
		v.Kill.Takeover = crLeaseSample{}
	}
	v.WarmCensus, v.Retained, v.ColdPreparationStart = crWarmCensus{}, time.Time{}, time.Time{}
	v.Cold, v.Replacement, v.NoDispatch, v.ColdTrafficEnd = crColdRecord{}, crReplacementRecord{}, crInterval{}, time.Time{}
	v.Identities.ColdPreparation, v.Identities.Cold = [2]int{}, [2]int{}
	v.WarmObservers, v.ColdObservers = slices.Clone(run.WarmObservers), nil
	for _, s := range crObserversAt(&run, w, run.WarmObservers) {
		o := &v.NotificationObserver
		if s.Stream == crKVStream {
			o = &v.KVObserver
		}
		o.EndSeq, o.LastSeq, o.CaughtUp = s.cut(), min(o.LastSeq, s.cut()), s.CaughtUp
		o.Gaps, o.Errors = s.Gaps, s.Errors
	}
	return v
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
func (c crCut) log(l crLogLine) bool         { return c.by(l.T) }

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

func crCompleteLines(path string, each func(line []byte) error) (int, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	n := 0
	for {
		line, err := crReadLine(r)
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		n++
		if err := each(line); err != nil {
			return n, err
		}
	}
}

func crCutFile(src, dst string, keep crKeepLine) (crManifestFile, error) {
	var m crManifestFile
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return m, err
	}
	h := sha256.New()
	w := bufio.NewWriterSize(io.MultiWriter(out, h), 64<<10)
	m.SourceLines, err = crCompleteLines(src, func(line []byte) error {
		ok, err := keep(line)
		if err != nil {
			return fmt.Errorf("%s: %w", src, err)
		}
		if ok {
			m.Lines++
			m.Size += int64(len(line))
			_, err = w.Write(line)
		}
		return err
	})
	if err == nil {
		err = w.Flush()
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	m.SHA256 = hex.EncodeToString(h.Sum(nil))
	return m, err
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
	return m, crWriteAtomic(filepath.Join(dir, name), raw)
}

func (c crCut) logLines(path, process string, into *[]crLogLine) crKeepLine {
	var at time.Time
	return func(line []byte) (bool, error) {
		raw := strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r")
		l, timed, relevant, err := crLogLineOf(path, process, raw)
		if timed {
			at = l.T
		}
		if !c.by(at) {
			return false, nil
		}
		if relevant && err == nil {
			*into = append(*into, l)
		}
		return true, err
	}
}

func crSealWarm(out string, view crRunRecord) (crWarmCensus, error) {
	census := crWarmCensus{Dir: crWarmDir, Archive: crWarmArchive}
	dir := filepath.Join(out, crWarmDir)
	if err := os.MkdirAll(filepath.Join(dir, "logs"), 0o700); err != nil {
		return census, err
	}
	w := view.WarmEnd
	c := crCutOf(w, crObserversAt(&view, w, view.WarmObservers))
	ev := &crEvidenceSet{run: view}
	type cut struct {
		name string
		keep crKeepLine
	}
	cuts := []cut{
		{"arrivals.jsonl", crKeepInto(&ev.arrivals, c.arrival)},
		{"github-heads.jsonl", crKeepInto(&ev.history, c.head)},
		{"github-requests.jsonl", crKeepInto(&ev.calls, c.call)},
		{"kv.jsonl", crKeepInto(&ev.kv, c.kv)},
		{"lease.jsonl", crKeepInto(&ev.leases, c.lease)},
		{"notifications.jsonl", crKeepInto(&ev.notes, c.note)},
		{"preparation.jsonl", crKeepInto(&ev.prepared, c.arrival)},
		{"webhooks.jsonl", crKeepInto(&ev.deliveries, c.webhook)},
	}
	logs := make([][]crLogLine, 3)
	for i, process := range []string{"listener", crDispatchA, crDispatchB} {
		name := filepath.Join("logs", process+".log")
		cuts = append(cuts, cut{name, c.logLines(filepath.Join(dir, name), process, &logs[i])})
	}
	manifest := make([]crManifestFile, len(cuts))
	errs := make([]error, len(cuts))
	var wg sync.WaitGroup
	for i, cut := range cuts {
		wg.Go(func() {
			manifest[i], errs[i] = crCutFile(filepath.Join(out, cut.name), filepath.Join(dir, cut.name), cut.keep)
		})
	}
	wg.Wait()
	for i, cut := range cuts {
		if errs[i] != nil {
			return census, errs[i]
		}
		manifest[i].File, manifest[i].Source, manifest[i].Cutoff = cut.name, cut.name, w
		switch cut.name {
		case "kv.jsonl":
			manifest[i].ObserverTarget = c.KV
		case "notifications.jsonl":
			manifest[i].ObserverTarget = c.Notes
		}
	}
	ev.listener, ev.dispatch = logs[0], append(logs[1], logs[2]...)
	slices.SortStableFunc(ev.dispatch, func(a, b crLogLine) int { return a.T.Compare(b.T) })
	run, err := crWriteManifested(dir, "run.json", w, view, true)
	if err != nil {
		return census, err
	}
	phase, err := crSavePhase(dir, crJudgeWarm(ev), w)
	if err != nil {
		return census, err
	}
	manifest = append(append(manifest, run), phase...)
	if err := crWriteJSON(filepath.Join(dir, "manifest.json"), manifest); err != nil {
		return census, err
	}
	archive, err := crPackWarm(dir, w)
	if err != nil {
		return census, err
	}
	if err := crWriteAtomic(filepath.Join(out, crWarmArchive), archive); err != nil {
		return census, err
	}
	census.SHA256 = sha256Hex(archive)
	return census, crWriteAtomic(filepath.Join(out, crWarmDigest), []byte(census.SHA256+"  "+crWarmArchive+"\n"))
}

func crFreezeWarm(out string, record *crRunRecord, view crRunRecord, save func() error) error {
	if err := save(); err != nil {
		return err
	}
	census, err := crSealWarm(out, view)
	if err != nil {
		return fmt.Errorf("seal the warm census: %w", err)
	}
	record.WarmCensus = census
	return save()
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

func crUnpackWarm(archive []byte, names ...string) (map[string][]byte, error) {
	files := map[string][]byte{}
	tr := tar.NewReader(bytes.NewReader(archive))
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files, nil
		}
		if err != nil {
			return nil, err
		}
		if !slices.Contains(names, header.Name) {
			continue
		}
		raw := make([]byte, header.Size)
		if _, err := io.ReadFull(tr, raw); err != nil {
			return nil, err
		}
		files[header.Name] = raw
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

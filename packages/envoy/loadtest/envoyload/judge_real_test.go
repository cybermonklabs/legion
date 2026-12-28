package envoyload

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

const (
	shortRunsDir     = "testdata/captured/short"
	shortRunArchive  = ".tar.gz"
	archivedJob      = "job.json"
	archivedAttempts = "attempts.json"
	longListOfAPhase = 8
)

type archivedParts map[string][]byte

func (p archivedParts) ReadObject(_ context.Context, object, _ string) ([]byte, error) {
	data, ok := p[object]
	if !ok {
		return nil, fmt.Errorf("%s: %w", object, fs.ErrNotExist)
	}
	return data, nil
}

func (p archivedParts) ListObjects(context.Context, string) ([]ObjectInfo, error) {
	return nil, errors.ErrUnsupported
}

type shortRun struct {
	file    string
	files   fs.FS
	checks  []string
	text    *jsonText
	whole   *EndRecord
	opts    JudgeOptions
	job     *jsonText
	parts   archivedParts
	schemas recordSchemas
}

func shortRunFiles(tb testing.TB) []string {
	tb.Helper()
	var files []string
	for _, pattern := range []string{"runs/*" + shortRunArchive, "runs/controls/*" + shortRunArchive} {
		found, err := fs.Glob(os.DirFS(shortRunsDir), pattern)
		if err != nil {
			tb.Fatal(err)
		}
		for _, file := range found {
			files = append(files, strings.TrimSuffix(file, shortRunArchive)+".yaml")
		}
	}
	return files
}

func readArchive(file string) (archivedParts, error) {
	packed, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer func() { _ = packed.Close() }()
	unzipped, err := gzip.NewReader(packed)
	if err != nil {
		return nil, err
	}
	parts := archivedParts{}
	for entries := tar.NewReader(unzipped); ; {
		entry, err := entries.Next()
		if errors.Is(err, io.EOF) {
			return parts, nil
		}
		if err != nil {
			return nil, err
		}
		if entry.Typeflag != tar.TypeReg {
			continue
		}
		data, err := io.ReadAll(entries)
		if err != nil {
			return nil, err
		}
		parts[path.Clean(entry.Name)] = data
	}
}

func readShortRun(tb testing.TB, file string) *shortRun {
	tb.Helper()
	must := func(err error) {
		tb.Helper()
		if err != nil {
			tb.Fatalf("%s: %v", file, err)
		}
	}
	parts, err := readArchive(filepath.Join(shortRunsDir, strings.TrimSuffix(file, ".yaml")+shortRunArchive))
	must(err)
	r := &shortRun{file: file, files: os.DirFS(shortRunsDir), parts: parts}
	end := parts["results.json"]
	if end == nil {
		end = parts["failed.json"]
	}
	r.whole, err = ReadEndRecord(end)
	must(err)
	r.text, err = parseJSONText(end)
	must(err)
	r.job, err = parseJSONText(parts[archivedJob])
	must(err)
	job, err := ParseManagerJobRecord(parts[archivedJob])
	must(err)
	r.schemas, err = committedRecordSchemas()
	must(err)
	r.checks = r.whole.Run.Checks
	var attempts []string
	must(json.Unmarshal(parts[archivedAttempts], &attempts))
	r.opts = JudgeOptions{RunFiles: r.files, JobRecord: &job, Attempt: parts, State: &RunState{Earlier: make([]AttemptState, max(len(attempts)-1, 0))}}
	return r
}

func (r *shortRun) judge(check string, rec *EndRecord, opts JudgeOptions) (JudgeReport, error) {
	return sideAJudges().judge(context.Background(), check, rec, opts)
}

func (r *shortRun) small(edits []jsonEdit) []byte {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, name := range r.text.root.keys {
		if i > 0 {
			out.WriteByte(',')
		}
		out.Write(encodedJSON(name))
		out.WriteByte(':')
		if member := r.text.root.kids[i]; name == "phases" {
			out.WriteString("[]")
		} else {
			out.Write(spliced(r.text.data, member.start, member.end, edits))
		}
	}
	out.WriteByte('}')
	return out.Bytes()
}

func touches(n *jsonNode, edits []jsonEdit) bool {
	return slices.ContainsFunc(edits, func(e jsonEdit) bool {
		return e.from < n.end && e.to > n.start || e.from == e.to && e.from > n.start && e.from < n.end
	})
}

func (r *shortRun) smallPhase(phase *jsonNode, edits []jsonEdit) []byte {
	var cuts []jsonEdit
	for _, list := range phase.kids {
		if list.kind != '[' || len(list.kids) <= longListOfAPhase {
			continue
		}
		for i, row := range list.kids {
			if i > 0 && !touches(row, edits) && !touches(list.kids[i-1], edits) {
				cuts = append(cuts, jsonEdit{from: list.kids[i-1].end, to: row.end})
			}
		}
	}
	all := slices.Concat(edits, cuts)
	slices.SortFunc(all, func(a, b jsonEdit) int { return a.from - b.from })
	return spliced(r.text.data, phase.start, phase.end, all)
}

func (r *shortRun) valid(edits []jsonEdit) error {
	reader := recordReader{lacks: map[string]map[string]bool{}}
	validate := func(schema *jsonschema.Schema, at string, data []byte) error {
		value, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("the change at %s makes no JSON: %w\n%s", at, err, clipMessage(data))
		}
		reader.validate(schema, at, value)
		return nil
	}
	phases := r.text.root.member("phases")
	if slices.ContainsFunc(r.text.root.kids, func(n *jsonNode) bool { return n != phases && touches(n, edits) }) {
		if err := validate(r.schemas.record, "", r.small(edits)); err != nil {
			return err
		}
	}
	if phases != nil {
		for _, phase := range phases.kids {
			if touches(phase, edits) {
				if err := validate(r.schemas.phase, "/phases/*", r.smallPhase(phase, edits)); err != nil {
					return err
				}
			}
		}
	}
	return reader.err()
}

var recordMembers = func() map[string][]int {
	members := map[string][]int{}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[EndRecord]()) {
		if name, _, _ := strings.Cut(field.Tag.Get("json"), ","); name != "" {
			members[name] = field.Index
		}
	}
	return members
}()

func (r *shortRun) changed(edits []jsonEdit) (*EndRecord, error) {
	rec := *r.whole
	if r.whole.LoadSections != nil {
		rec.LoadSections = new(*r.whole.LoadSections)
	}
	within := 0
	for i, member := range r.text.root.kids {
		if !touches(member, edits) {
			continue
		}
		for _, e := range edits {
			if e.from >= member.start && e.to <= member.end {
				within++
			}
		}
		name := r.text.root.keys[i]
		index, known := recordMembers[name]
		if !known {
			continue
		}
		fresh := EndRecord{LoadSections: &LoadSections{}}
		data := slices.Concat([]byte("{"), encodedJSON(name), []byte(":"), spliced(r.text.data, member.start, member.end, edits), []byte("}"))
		if err := json.Unmarshal(data, &fresh); err != nil {
			return nil, err
		}
		reflect.ValueOf(&rec).Elem().FieldByIndex(index).Set(reflect.ValueOf(&fresh).Elem().FieldByIndex(index))
	}
	if within == len(edits) {
		if err := r.valid(edits); err != nil {
			return nil, err
		}
		return &rec, nil
	}
	return ReadEndRecord(spliced(r.text.data, 0, len(r.text.data), edits))
}

func eachAtOnce[T any](work []T, do func(T)) {
	next := make(chan T)
	var group sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		group.Go(func() {
			for one := range next {
				do(one)
			}
		})
	}
	for _, one := range work {
		next <- one
	}
	close(next)
	group.Wait()
}

type changeCount struct{ refused, failed, passed int }

type changeTrial func(edits []jsonEdit) (*EndRecord, JudgeOptions, error)

type changedInput struct {
	name    string
	text    *jsonText
	changes []valueChange
	try     changeTrial
}

var errSameRun = errors.New("the change leaves the run as it is")

func (r *shortRun) recordInput() changedInput {
	return changedInput{text: r.text, changes: recordChanges(r.text), try: func(edits []jsonEdit) (*EndRecord, JudgeOptions, error) {
		rec, err := r.changed(edits)
		return rec, r.opts, err
	}}
}

func (r *shortRun) jobInput() changedInput {
	return changedInput{name: "job ", text: r.job, changes: recordChanges(r.job), try: func(edits []jsonEdit) (*EndRecord, JudgeOptions, error) {
		job, err := ParseManagerJobRecord(spliced(r.job.data, 0, len(r.job.data), edits))
		opts := r.opts
		opts.JobRecord = &job
		return r.whole, opts, err
	}}
}

func (r *shortRun) runFileInput() (changedInput, error) {
	files := fstest.MapFS{}
	for _, pattern := range []string{"runs/*.yaml", "runs/controls/*.yaml"} {
		names, err := fs.Glob(r.files, pattern)
		if err != nil {
			return changedInput{}, err
		}
		for _, name := range names {
			data, err := fs.ReadFile(r.files, name)
			if err != nil {
				return changedInput{}, err
			}
			files[name] = &fstest.MapFile{Data: data}
		}
	}
	var stated map[string]any
	if err := yaml.Unmarshal(files[r.file].Data, &stated); err != nil {
		return changedInput{}, err
	}
	text, err := parseJSONText(encodedJSON(stated))
	if err != nil {
		return changedInput{}, err
	}
	return changedInput{name: "run file ", text: text, changes: recordChanges(text), try: func(edits []jsonEdit) (*EndRecord, JudgeOptions, error) {
		changed := maps.Clone(files)
		changed[r.file] = &fstest.MapFile{Data: spliced(text.data, 0, len(text.data), edits)}
		run, err := statedRun(changed, r.whole.Run, r.whole.Harness.Commit)
		if err != nil {
			return nil, JudgeOptions{}, err
		}
		if differences, err := run.differences(r.whole.Run); err != nil || len(differences) == 0 {
			return nil, JudgeOptions{}, errors.Join(errSameRun, err)
		}
		rec, opts := *r.whole, r.opts
		rec.Run, opts.RunFiles = run.meta, changed
		return &rec, opts, nil
	}}, nil
}

func (r *shortRun) partInputs() []changedInput {
	var inputs []changedInput
	for _, name := range slices.Sorted(maps.Keys(r.parts)) {
		if slices.Contains([]string{"results.json", "failed.json", archivedJob, archivedAttempts}, name) {
			continue
		}
		data := r.parts[name]
		text := &jsonText{data: data}
		whole := jsonEdit{from: 0, to: len(data)}
		last := jsonEdit{from: len(data) - 1, to: len(data), with: []byte("#")}
		inputs = append(inputs, changedInput{name: "part " + partDigits.ReplaceAllString(name, "N"), text: text,
			changes: []valueChange{{how: howRemoved, every: true, tries: [][]jsonEdit{nil}}, {how: howEmptied, every: true, tries: [][]jsonEdit{{whole}}}, {how: howChanged, every: true, tries: [][]jsonEdit{{last}}}},
			try: func(edits []jsonEdit) (*EndRecord, JudgeOptions, error) {
				parts, opts := maps.Clone(r.parts), r.opts
				if edits == nil {
					delete(parts, name)
				} else {
					parts[name] = spliced(data, 0, len(data), edits)
				}
				opts.Attempt = parts
				return r.whole, opts, nil
			}})
	}
	return inputs
}

var partDigits = regexp.MustCompile(`[0-9]+`)

func (r *shortRun) survivors(check string, in changedInput) ([]valueChange, changeCount) {
	var mu sync.Mutex
	var passed []valueChange
	var count changeCount
	eachAtOnce(in.changes, func(c valueChange) {
		refused, survived := true, false
		for _, edits := range c.tries {
			rec, opts, err := in.try(edits)
			if err != nil {
				continue
			}
			refused = false
			report, err := r.judge(check, rec, opts)
			survived = survived || err == nil && report.Passed
			if !c.every {
				break
			}
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case refused:
			count.refused++
		case survived:
			count.passed++
			passed = append(passed, c)
		default:
			count.failed++
		}
	})
	return passed, count
}

func (r *shortRun) options(check string) JudgeOptions {
	opts := r.opts
	if m, ok := CheckClauseManifest(check); ok && m.MergeCommit {
		opts.MergeCommit = r.whole.Harness.Commit
	}
	return opts
}

func shortRunsOf(t *testing.T, check string) []*shortRun {
	t.Helper()
	var runs []*shortRun
	for _, file := range shortRunFiles(t) {
		data, err := os.ReadFile(filepath.Join(shortRunsDir, filepath.FromSlash(file)))
		if err != nil {
			t.Fatal(err)
		}
		run, err := ParseRunFile(data)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if slices.Contains(run.Checks, check) {
			r := readShortRun(t, file)
			r.opts = r.options(check)
			runs = append(runs, r)
		}
	}
	if len(runs) == 0 {
		t.Skipf("no short run of %s is committed", check)
	}
	return runs
}

func eachValueCounts(t *testing.T, check string) {
	excused := map[string]bool{}
	for _, r := range shortRunsOf(t, check) {
		t.Run(r.file, func(t *testing.T) {
			report, err := r.judge(check, r.whole, r.opts)
			if err != nil || !report.Passed {
				t.Fatalf("the unchanged record reads %s (%s, %v)\n%s", report.Status, report.Error, err, verdictText(report))
			}
			runFile, err := r.runFileInput()
			if err != nil {
				t.Fatal(err)
			}
			for _, in := range append([]changedInput{r.recordInput(), r.jobInput(), runFile}, r.partInputs()...) {
				passed, count := r.survivors(check, in)
				hows, said := map[string][]string{}, map[string]string{}
				for _, c := range passed {
					at := in.name + c.path
					if mayChange(check, at) {
						excused[at] = true
						continue
					}
					hows[at] = append(hows[at], c.how)
					said[at] = c.changedText(in.text)
				}
				for _, at := range slices.Sorted(maps.Keys(hows)) {
					slices.Sort(hows[at])
					t.Errorf("passes with %s %s: %s", at, strings.Join(slices.Compact(hows[at]), ", "), said[at])
				}
				t.Logf("%s of %s: %d changes make no record, %d fail and %d pass, %d of them unlisted", check, cmp.Or(in.name, "the record"), count.refused, count.failed, count.passed, len(hows))
			}
		})
	}
	for _, v := range valuesThatMayChange {
		if (v.check == check || v.check == everyCheck && check == "h-v-job") && !excused[v.path] {
			t.Errorf("no change of %s passes %s, so its line in valuesThatMayChange can go", v.path, check)
		}
	}
}

func TestEachValueOfAJobRunCounts(t *testing.T) { t.Parallel(); eachValueCounts(t, "h-v-job") }
func TestEachValueOfAProfilesRunCounts(t *testing.T) {
	t.Parallel()
	eachValueCounts(t, "h-v-profiles")
}
func TestEachValueOfAnEventFaultsRunCounts(t *testing.T) {
	t.Parallel()
	eachValueCounts(t, "h-v-event-faults")
}
func TestEachValueOfAMemoryRunCounts(t *testing.T) { t.Parallel(); eachValueCounts(t, "h-v-memory") }
func TestEachValueOfAnAuditRunCounts(t *testing.T) { t.Parallel(); eachValueCounts(t, "h-v-api-audit") }
func TestEachValueOfAReplayRunCounts(t *testing.T) { t.Parallel(); eachValueCounts(t, "h-v-replay") }
func TestEachValueOfADriveRunCounts(t *testing.T) {
	t.Parallel()
	eachValueCounts(t, "h-v-drive-events")
}
func TestEachValueOfAProductionRunCounts(t *testing.T) {
	t.Parallel()
	eachValueCounts(t, "h-v-production")
}

func TestAShortRunFailsTheCommittedRunFile(t *testing.T) {
	t.Parallel()
	files := shortRunFiles(t)
	if len(files) == 0 {
		t.Skip("no short run is committed")
	}
	for _, file := range files {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			short, err := os.ReadFile(filepath.Join(shortRunsDir, filepath.FromSlash(file)))
			if err != nil {
				t.Fatal(err)
			}
			committed, err := fs.ReadFile(committedRunFiles, file)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Equal(short, committed) {
				t.Fatal("the short run's file is the committed one, so it is no shorter run")
			}
			r := readShortRun(t, file)
			for _, check := range r.checks {
				opts := r.options(check)
				opts.RunFiles = nil
				if report, _ := r.judge(check, r.whole, opts); report.Passed {
					t.Errorf("%s passes the short run against the committed run file", check)
				}
			}
		})
	}
}

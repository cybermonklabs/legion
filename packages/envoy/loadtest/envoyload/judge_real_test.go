package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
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
	shortRunsDir     = "testdata/short"
	longListOfAPhase = 8
)

type storedParts struct {
	keptParts
	generations map[string]string
}

func (p storedParts) ReadObject(ctx context.Context, object, generation string) ([]byte, error) {
	if own := p.generations[object]; generation != "" && own != "" && generation != own {
		return nil, fmt.Errorf("%s has no generation %s: %w", object, generation, fs.ErrNotExist)
	}
	return p.keptParts.ReadObject(ctx, object, generation)
}

func (t *jsonText) generations(n *jsonNode, into map[string]string) {
	if object, generation := t.text(n.member("object")), t.text(n.member("object_generation")); object != "" && generation != "" {
		into[object] = generation
	}
	for _, kid := range n.kids {
		t.generations(kid, into)
	}
}

type shortRun struct {
	file    string
	files   fs.FS
	checks  []string
	text    *jsonText
	whole   *EndRecord
	opts    JudgeOptions
	job     *jsonText
	parts   storedParts
	schemas recordSchemas
	rows    []storedRow
	repeats []readRepeat
}

func shortRunFiles(tb testing.TB, extension string) []string {
	tb.Helper()
	var files []string
	for _, pattern := range []string{"runs/*" + extension, "runs/controls/*" + extension} {
		found, err := fs.Glob(os.DirFS(shortRunsDir), pattern)
		if err != nil {
			tb.Fatal(err)
		}
		for _, file := range found {
			files = append(files, strings.TrimSuffix(file, extension)+".yaml")
		}
	}
	return files
}

func readShortRun(tb testing.TB, file string) *shortRun {
	tb.Helper()
	parts, err := readKept(filepath.Join(shortRunsDir, strings.TrimSuffix(file, ".yaml")+keptArchive))
	if err != nil {
		tb.Fatal(err)
	}
	return shortRunOf(tb, file, os.DirFS(shortRunsDir), parts)
}

func shortRunOf(tb testing.TB, file string, files fs.FS, parts keptParts) *shortRun {
	tb.Helper()
	must := func(err error) {
		tb.Helper()
		if err != nil {
			tb.Fatalf("%s: %v", file, err)
		}
	}
	r := &shortRun{file: file, files: files, parts: storedParts{parts, map[string]string{}}}
	end := parts.end()
	var err error
	r.whole, err = ReadEndRecord(end)
	must(err)
	r.text, err = parseJSONText(end)
	must(err)
	r.text.generations(r.text.root, r.parts.generations)
	must(r.findRepeats())
	r.job, err = parseJSONText(parts[keptJob])
	must(err)
	job, err := ParseManagerJobRecord(parts[keptJob])
	must(err)
	r.schemas, err = committedRecordSchemas()
	must(err)
	r.checks = r.whole.Run.Checks
	var attempts []string
	must(json.Unmarshal(parts[keptAttempts], &attempts))
	r.opts = JudgeOptions{RunFiles: r.files, JobRecord: &job, Attempt: r.parts, cache: newJudgeCache(), State: &RunState{Earlier: make([]AttemptState, len(attempts)-1)}}
	r.opts.State.Newest.PodUID, _, _ = strings.Cut(attempts[len(attempts)-1], " ")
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
			return cmp.Or(checkJSON(at, data), err)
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
			whole := slices.ContainsFunc(edits, func(e jsonEdit) bool { return e.from <= phase.start && phase.end <= e.to })
			if touches(phase, edits) && !whole {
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
			return nil, cmp.Or(checkJSON(name, data), err)
		}
		reflect.ValueOf(&rec).Elem().FieldByIndex(index).Set(reflect.ValueOf(&fresh).Elem().FieldByIndex(index))
	}
	if within == len(edits) {
		if err := r.valid(edits); err != nil {
			return nil, err
		}
		return &rec, nil
	}
	data := spliced(r.text.data, 0, len(r.text.data), edits)
	whole, err := ReadEndRecord(data)
	if err != nil {
		return nil, cmp.Or(checkJSON("the record", data), err)
	}
	return whole, nil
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

var errNoJSON = errors.New("the change makes no JSON")

func checkJSON(at string, data []byte) error {
	if json.Valid(data) {
		return nil
	}
	return fmt.Errorf("%s: %w: %s", at, errNoJSON, clipMessage(data))
}

type changeCount struct {
	refused, failed, passed int
	same                    []string
}

type changeTrial func(edits []jsonEdit) (*EndRecord, JudgeOptions, error)

type changedInput struct {
	name    string
	text    *jsonText
	changes []valueChange
	try     changeTrial
}

var errSameRun = errors.New("the change leaves the run as it is")

func (r *shortRun) recordInput() changedInput {
	repeats := map[*jsonNode]bool{}
	for _, p := range r.repeats {
		repeats[p.field] = true
	}
	return changedInput{text: r.text, changes: recordChanges(r.text, repeats), try: func(edits []jsonEdit) (*EndRecord, JudgeOptions, error) {
		edits = r.repeated(edits)
		rec, err := r.changed(edits)
		if err != nil {
			return nil, r.opts, err
		}
		opts := r.opts
		restated, err := r.restated(rec, edits)
		if err != nil {
			return nil, r.opts, err
		}
		if restated != nil {
			opts.Attempt = storedParts{restated, r.parts.generations}
		}
		return rec, opts, nil
	}}
}

func (r *shortRun) jobInput() changedInput {
	return changedInput{name: "job ", text: r.job, changes: recordChanges(r.job, nil), try: func(edits []jsonEdit) (*EndRecord, JudgeOptions, error) {
		data, opts := spliced(r.job.data, 0, len(r.job.data), edits), r.opts
		if err := checkJSON("the Job", data); err != nil {
			return nil, opts, err
		}
		job, err := ParseManagerJobRecord(data)
		if err == nil && reflect.DeepEqual(job, *r.opts.JobRecord) {
			err = errSameRun
		}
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
	return changedInput{name: "run file ", text: text, changes: recordChanges(text, nil), try: func(edits []jsonEdit) (*EndRecord, JudgeOptions, error) {
		data := spliced(text.data, 0, len(text.data), edits)
		if err := checkJSON("the run file", data); err != nil {
			return nil, JudgeOptions{}, err
		}
		changed := maps.Clone(files)
		changed[r.file] = &fstest.MapFile{Data: data}
		run, err := statedRun(changed, r.whole.Run, r.whole.Harness.Commit)
		if err != nil {
			return nil, JudgeOptions{}, err
		}
		if differences, err := run.differences(r.whole.Run); err != nil || len(differences) == 0 {
			return nil, JudgeOptions{}, errors.Join(errSameRun, err)
		}
		rec, opts := *r.whole, r.opts
		rec.Run, opts.RunFiles = run.meta, changed
		job := *opts.JobRecord
		job.Env = maps.Clone(job.Env)
		job.Env["RUN_FILE_SHA256"] = rec.Run.FileSHA256
		opts.JobRecord = &job
		return &rec, opts, nil
	}}, nil
}

func (r *shortRun) partInputs() []changedInput {
	var inputs []changedInput
	kinds := map[string]bool{resultsObject: true, failedObject: true, keptJob: true, keptAttempts: true, keptSums: true}
	for _, name := range slices.Sorted(maps.Keys(r.parts.keptParts)) {
		kind := partDigits.ReplaceAllString(name, "N")
		var row struct {
			Kind string `json:"kind"`
		}
		if strings.HasSuffix(name, ".jsonl") && json.Unmarshal(partLines(r.parts.keptParts[name])[0], &row) == nil {
			kind += " of " + row.Kind
		}
		if kinds[kind] {
			continue
		}
		kinds[kind] = true
		data := r.parts.keptParts[name]
		text := &jsonText{data: data}
		whole := jsonEdit{from: 0, to: len(data)}
		last := jsonEdit{from: len(data) - 1, to: len(data), with: []byte("#")}
		inputs = append(inputs, changedInput{name: "part " + kind, text: text,
			changes: []valueChange{{how: howRemoved, every: true, tries: [][]jsonEdit{nil}}, {how: howEmptied, every: true, tries: [][]jsonEdit{{whole}}}, {how: howChanged, every: true, tries: [][]jsonEdit{{last}}}},
			try: func(edits []jsonEdit) (*EndRecord, JudgeOptions, error) {
				parts, opts := maps.Clone(r.parts.keptParts), r.opts
				if edits == nil {
					delete(parts, name)
				} else {
					parts[name] = spliced(data, 0, len(data), edits)
				}
				opts.Attempt, opts.cache = storedParts{parts, r.parts.generations}, r.opts.cache.withoutObject(name)
				return r.whole, opts, nil
			}})
	}
	return inputs
}

var partDigits = regexp.MustCompile(`[0-9]+`)

func (r *shortRun) survivors(check string, in changedInput) ([]valueChange, changeCount, error) {
	var mu sync.Mutex
	var passed []valueChange
	var count changeCount
	var broken []error
	eachAtOnce(in.changes, func(c valueChange) {
		refused, same, survived := true, false, false
		var noJSON error
		for _, edits := range c.tries {
			rec, opts, err := in.try(edits)
			if errors.Is(err, errNoJSON) {
				noJSON = fmt.Errorf("%s%s %s: %w", in.name, c.path, c.how, err)
			}
			if err != nil {
				same = same || errors.Is(err, errSameRun)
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
		if noJSON != nil {
			broken = append(broken, noJSON)
		}
		switch {
		case refused && same:
			count.same = append(count.same, c.String())
		case refused:
			count.refused++
		case survived:
			count.passed++
			passed = append(passed, c)
		default:
			count.failed++
		}
	})
	return passed, count, errors.Join(broken...)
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
	for _, file := range shortRunFiles(t, keptArchive) {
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
	excused, runs := map[mayChangeValue]bool{}, shortRunsOf(t, check)
	for _, r := range runs {
		t.Run(r.file, func(t *testing.T) { r.eachValueCounts(t, check, excused) })
	}
	for _, v := range valuesThatMayChange {
		judged := v.in == check || v.in == everyRun && check == "h-v-job" || slices.ContainsFunc(runs, func(r *shortRun) bool { return r.file == v.in })
		if judged && !excused[v] {
			t.Errorf("%s %s does not pass in %s, so its line in valuesThatMayChange can go", v.path, v.how, cmp.Or(v.in, check))
		}
	}
}

func (r *shortRun) eachValueCounts(t *testing.T, check string, excused map[mayChangeValue]bool) {
	t.Helper()
	report, err := r.judge(check, r.whole, r.opts)
	if err != nil || !report.Passed {
		t.Fatalf("the unchanged record reads %s (%s, %v)\n%s", report.Status, report.Error, err, verdictText(report))
	}
	r.opts.cache.full = true
	runFile, err := r.runFileInput()
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range append([]changedInput{r.recordInput(), r.jobInput(), runFile}, r.partInputs()...) {
		passed, count, err := r.survivors(check, in)
		if err != nil {
			t.Error(err)
		}
		hows, said := map[string][]string{}, map[string]string{}
		for _, c := range passed {
			at := in.name + c.path
			if r.mayChange(check, in.name, c, excused) {
				continue
			}
			hows[at] = append(hows[at], c.how)
			said[at] = c.changedText(in.text)
		}
		for _, at := range slices.Sorted(maps.Keys(hows)) {
			slices.Sort(hows[at])
			t.Errorf("passes with %s %s: %s", at, strings.Join(slices.Compact(hows[at]), ", "), said[at])
		}
		t.Logf("%s of %s: %d changes make no record, %d fail and %d pass, %d fields of them unlisted; %d leave the run as it is: %s", check, cmp.Or(in.name, "the record"), count.refused, count.failed, count.passed, len(hows), len(count.same), strings.Join(slices.Sorted(slices.Values(count.same)), ", "))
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
	files := shortRunFiles(t, keptArchive)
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

var runsWithNoRecord = []string{"runs/controls/audit-made-record.yaml", unknownEventControl}

func TestEachCommittedRunFileHasAShorterRun(t *testing.T) {
	t.Parallel()
	committed := slices.Concat(made(fs.Glob(committedRunFiles, "runs/*.yaml")), made(fs.Glob(committedRunFiles, "runs/controls/*.yaml")))
	files, records := shortRunFiles(t, ".yaml"), shortRunFiles(t, keptArchive)
	for _, file := range slices.Concat(files, records) {
		if !slices.Contains(committed, file) || slices.Contains(runsWithNoRecord, file) {
			t.Errorf("%s has a short run, and no Job runs a committed run file of that name", file)
		}
	}
	for _, file := range committed {
		if slices.Contains(runsWithNoRecord, file) {
			continue
		}
		if len(records) > 0 && !slices.Contains(records, file) {
			t.Errorf("%s has no short record", file)
		}
		if !slices.Contains(files, file) {
			t.Errorf("%s has no short run file", file)
			continue
		}
		sized := func(data []byte) *RunFile {
			run := made(ParseRunFile(data))
			run.Settle, run.NATS.StoreGiB, run.NATS.StoreBelowProduction = RunSettle{}, 0, false
			for i := range run.Phases {
				p := &run.Phases[i]
				p.Scale, p.Steps, p.StepDuration, p.Ramp, p.Duration, p.ReplayRatePerS, p.Axes = "", nil, "", "", "", nil, nil
				for j := range p.Events {
					p.Events[j].At, p.Events[j].Params = "", nil
				}
				if p.Fault != nil {
					p.Fault.Params = nil
				}
			}
			return run
		}
		short, long := sized(made(os.ReadFile(filepath.Join(shortRunsDir, filepath.FromSlash(file))))), sized(made(fs.ReadFile(committedRunFiles, file)))
		if !reflect.DeepEqual(short, long) {
			t.Errorf("the short %s differs from the committed file in more than its load:\n%s\n%s", file, encodedJSON(short), encodedJSON(long))
		}
	}
}

package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/keys"
	"github.com/sjawhar/legion/tools/testkeys/internal/record"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

const passFormat = 1

type passRecord struct {
	Format  int            `json:"format"`
	State   string         `json:"state"`
	Target  string         `json:"target"`
	Test    string         `json:"test"`
	Key     string         `json:"key"`
	Binary  string         `json:"binary"`
	Commit  string         `json:"commit"`
	Run     string         `json:"run"`
	Shard   int            `json:"shard"`
	Attempt int            `json:"attempt"`
	Inputs  *record.Inputs `json:"inputs"`
	At      time.Time      `json:"at"`
}

func passKey(target, test, key string) string {
	return store.Key("pass/v1", target, test, key)
}

func storedPass(ctx context.Context, st store.Store, target, test, key string) (*passRecord, error) {
	b, ok, err := st.Get(ctx, passKey(target, test, key))
	if err != nil || !ok {
		return nil, err
	}
	var prev passRecord
	if json.Unmarshal(b, &prev) != nil || prev.Format != passFormat || prev.Key != key || prev.Test != test || prev.Target != target {
		return nil, nil
	}
	return &prev, nil
}

func storedInputs(ctx context.Context, st store.Store, target, test, key string) (*record.Inputs, string) {
	prev, err := storedPass(ctx, st, target, test, key)
	switch {
	case err != nil:
		return nil, fmt.Sprintf("the store failed: %v", err)
	case prev == nil:
		return nil, "no pass is stored under its key"
	case prev.Inputs == nil:
		return nil, "its stored pass holds no record of what it used"
	}
	return prev.Inputs, ""
}

type attempt struct {
	name                            string
	run, shard, bazelShard, attempt int
	cached, passed                  bool
	records                         string
	zipped                          bool
}

type outcome struct {
	result  string
	fresh   bool
	whole   bool
	shard   int
	attempt int
	inputs  *record.Inputs
}

func ciCommand(ctx context.Context, root string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("ci", flag.ContinueOnError)
	var c common
	c.register(fs)
	target := fs.String("target", "", "the Bazel label of the Go test target, such as //packages/envoy/internal/cistore:cistore_test")
	bep := fs.String("bep", "", "the Build Event Protocol file (--build_event_json_file) of the job's bazel test")
	reports := fs.String("reports", "", "the directory that holds test-reports/ and failed-tests/, as CI's report step copies them")
	commit := fs.String("commit", "", "the commit the job tested")
	summaryPath := fs.String("summary", os.Getenv("GITHUB_STEP_SUMMARY"), "the file the report is appended to")
	bazelQuery := fs.String("bazel-query", "", "the output of bazel query --output=streamed_jsonproto over the target's dependencies")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pkg, err := labelPackage(*target)
	if err != nil || fs.NArg() != 0 || *bep == "" || *reports == "" || *bazelQuery == "" {
		return errors.New("usage: testkeys ci [flags] -target //<package>:<name> -bep <file> -reports <dir> -bazel-query <file> -commit <sha>")
	}
	st, err := store.Open(c.store)
	if err != nil {
		return err
	}
	rep := &report{target: *target, store: c.store}
	rep.err = rep.run(ctx, &c, st, root, pkg, *bazelQuery, *bep, *reports, *commit)
	text := rep.markdown()
	fmt.Fprint(stdout, text)
	if *summaryPath != "" {
		f, ferr := os.OpenFile(*summaryPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if ferr != nil {
			return errors.Join(rep.err, ferr)
		}
		_, werr := io.WriteString(f, text)
		return errors.Join(rep.err, werr, f.Close())
	}
	return rep.err
}

func (r *report) run(ctx context.Context, c *common, st store.Store, root, pkg, bazelQuery, bep, reports, commit string) error {
	view, err := readBazelQuery(bazelQuery, r.target)
	if err != nil {
		return err
	}
	bin, err := golist.Load(ctx, root, pkg, append(c.tagList(), view.tags...))
	if err != nil {
		return err
	}
	r.differ = view.mismatches(bin)
	view.mark(bin, r.differ)
	e, err := c.engine(st)
	if err != nil {
		return err
	}
	e.Settings = append(e.Settings, view.xdefs...)
	if r.keys, err = runIn(ctx, e, root, bin); err != nil {
		return err
	}
	remote, _ := st.(*store.Remote)
	if err := r.outcomes(ctx, bep, reports, r.target, remote); err != nil {
		return err
	}
	r.compare(ctx, st, root, r.target, commit)
	return nil
}

func (r *report) storeKind() string {
	if strings.HasPrefix(r.store, "http") {
		return "the job's bazel-remote cache, kept between jobs"
	}
	return "a directory that ends with the job"
}

func labelPackage(label string) (string, error) {
	rest, ok := strings.CutPrefix(label, "//")
	dir, name, found := strings.Cut(rest, ":")
	if !ok || !found || dir == "" || name == "" || strings.Contains(dir, "..") {
		return "", fmt.Errorf("label %q is not //<package>:<name>", label)
	}
	return "./" + dir, nil
}

type report struct {
	target   string
	store    string
	keys     *keys.Result
	differ   map[string]string
	outcome  map[string]outcome
	shards   int
	cached   int
	recorded int
	covered  []string
	wrong    []string
	refused  map[string][]string
	envLoss  map[string][]string
	written  int
	failures int
	err      error
}

func (r *report) outcomes(ctx context.Context, bepPath, reports, target string, remote *store.Remote) error {
	attempts, err := readBEP(bepPath, target)
	if err != nil {
		return err
	}
	r.outcome = map[string]outcome{}
	dir, _, _ := strings.Cut(strings.TrimPrefix(target, "//"), ":")
	for _, a := range attempts {
		r.shards++
		if a.cached {
			r.cached++
		}
		suffix := ""
		if a.run != 1 || a.bazelShard != 1 || a.attempt != 1 {
			suffix = fmt.Sprintf("run-%d-shard-%d-attempt-%d", a.run, a.bazelShard, a.attempt)
		}
		var cases map[string]string
		for _, top := range []string{"test-reports", "failed-tests"} {
			path := filepath.Join(reports, top, filepath.FromSlash(dir), a.name, suffix, "test.xml")
			if cases, err = readJUnit(path); err == nil {
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		var recs *record.Records
		if !a.cached && a.records != "" {
			if recs, err = readRecords(ctx, a.records, a.zipped, remote); err != nil {
				r.failures++
			} else if recs != nil {
				r.recorded++
			}
		}
		for test, result := range cases {
			o := outcome{result: result, fresh: !a.cached, whole: a.passed, shard: a.shard, attempt: a.attempt}
			if recs != nil {
				o.inputs = recs.For(test)
			}
			if prev, seen := r.outcome[test]; seen && (prev.fresh && !o.fresh || prev.fresh == o.fresh && prev.result == "failed") {
				continue
			}
			r.outcome[test] = o
		}
	}
	return nil
}

var casURI = regexp.MustCompile(`^bytestream://[^/]+/blobs/([0-9a-f]{64})/[0-9]+$`)

func readRecords(ctx context.Context, uri string, zipped bool, remote *store.Remote) (*record.Records, error) {
	var raw []byte
	u, err := url.Parse(uri)
	if err != nil {
		return nil, err
	}
	switch m := casURI.FindStringSubmatch(uri); {
	case u.Scheme == "file":
		if raw, err = os.ReadFile(u.Path); err != nil {
			return nil, err
		}
	case m != nil && remote != nil:
		var ok bool
		if raw, ok, err = remote.Blob(ctx, m[1]); err != nil {
			return nil, err
		} else if !ok {
			return nil, fmt.Errorf("the cache holds no %s", uri)
		}
	default:
		return nil, fmt.Errorf("no way to read %s", uri)
	}
	if !zipped {
		return record.Decode(bytes.NewReader(raw))
	}
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, err
	}
	for _, f := range zr.File {
		if f.Name != record.RecordsPath {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer rc.Close()
		return record.Decode(rc)
	}
	return nil, nil
}

func readBEP(path, target string) ([]attempt, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []attempt
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	cut := false
	for sc.Scan() {
		if cut {
			return nil, fmt.Errorf("a line of %s before its last is not JSON", path)
		}
		var ev struct {
			ID struct {
				TestResult *struct {
					Label   string `json:"label"`
					Run     int    `json:"run"`
					Shard   int    `json:"shard"`
					Attempt int    `json:"attempt"`
				} `json:"testResult"`
			} `json:"id"`
			TestResult *struct {
				Status        string `json:"status"`
				CachedLocally bool   `json:"cachedLocally"`
				ExecutionInfo struct {
					CachedRemotely bool `json:"cachedRemotely"`
				} `json:"executionInfo"`
				Outputs []struct {
					Name string `json:"name"`
					URI  string `json:"uri"`
				} `json:"testActionOutput"`
			} `json:"testResult"`
		}
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			cut = true
			continue
		}
		id := ev.ID.TestResult
		if id == nil || ev.TestResult == nil {
			continue
		}
		shard, ok := shardOf(id.Label, target)
		if !ok {
			continue
		}
		_, name, _ := strings.Cut(id.Label, ":")
		a := attempt{name: name, run: max(id.Run, 1), bazelShard: max(id.Shard, 1), attempt: max(id.Attempt, 1),
			cached: ev.TestResult.CachedLocally || ev.TestResult.ExecutionInfo.CachedRemotely, passed: ev.TestResult.Status == "PASSED"}
		a.shard = a.bazelShard
		if shard > 1 {
			a.shard = shard
		}
		for _, o := range ev.TestResult.Outputs {
			switch {
			case o.Name == "test.outputs__outputs.zip":
				a.records, a.zipped = o.URI, true
			case strings.HasSuffix(o.Name, record.RecordsPath):
				a.records, a.zipped = o.URI, false
			}
		}
		out = append(out, a)
	}
	return out, sc.Err()
}

func shardOf(label, target string) (int, bool) {
	if label == target {
		return 1, true
	}
	n, err := strconv.Atoi(strings.TrimPrefix(label, target+"_shard_"))
	return n, err == nil && n > 1 && strings.HasPrefix(label, target+"_shard_")
}

type junitCase struct {
	Name    string    `xml:"name,attr"`
	Failure *struct{} `xml:"failure"`
	Error   *struct{} `xml:"error"`
	Skipped *struct{} `xml:"skipped"`
}

type junitSuite struct {
	Cases []junitCase `xml:"testcase"`
}

func readJUnit(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc struct {
		XMLName xml.Name
		Suites  []junitSuite `xml:"testsuite"`
		Cases   []junitCase  `xml:"testcase"`
	}
	if err := xml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	cases := doc.Cases
	for _, s := range doc.Suites {
		cases = append(cases, s.Cases...)
	}
	out := map[string]string{}
	for _, c := range cases {
		switch {
		case c.Failure != nil || c.Error != nil:
			out[c.Name] = "failed"
		case c.Skipped != nil:
			out[c.Name] = "skipped"
		default:
			out[c.Name] = "passed"
		}
	}
	return out, nil
}

func (r *report) compare(ctx context.Context, st store.Store, root, target, commit string) {
	run := strings.Join([]string{os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_RUN_ID"), os.Getenv("GITHUB_RUN_ATTEMPT")}, "/")
	r.refused, r.envLoss = map[string][]string{}, map[string][]string{}
	for _, t := range r.keys.Tests {
		if t.Key == "" {
			continue
		}
		o, ran := r.outcome[t.Name]
		prev, err := storedPass(ctx, st, target, t.Name, t.Key)
		if err != nil {
			r.failures++
		}
		same := false
		if prev != nil {
			why := ""
			switch {
			case prev.Inputs == nil:
				why = "its stored pass holds no record of what it used"
			case !prev.Inputs.Complete:
				why = "the record of its stored pass is incomplete: " + prev.Inputs.Reason
			default:
				changes, known := record.Compare(prev.Inputs, nowOf(root, o))
				for _, ch := range changes {
					if ch.Kind == "env" {
						r.envLoss[ch.What] = append(r.envLoss[ch.What], t.Name)
					}
				}
				switch {
				case len(changes) > 0:
					why = fmt.Sprintf("what it used changed: %s %s", changes[0].Kind, changes[0].What)
				case !known:
					why = "this job does not show all that its record names"
				default:
					same = true
				}
			}
			if why != "" {
				r.refused[why] = append(r.refused[why], t.Name)
			} else {
				r.covered = append(r.covered, t.Name)
				if ran && o.fresh && o.result == "failed" {
					r.wrong = append(r.wrong, t.Name)
				}
			}
		}
		if !ran || !o.fresh || !o.whole || o.result != "passed" || same {
			continue
		}
		if prev != nil && prev.Inputs != nil && prev.Inputs.Complete && (o.inputs == nil || !o.inputs.Complete) {
			continue
		}
		rec := passRecord{Format: passFormat, State: "candidate", Target: target, Test: t.Name, Key: t.Key, Binary: r.keys.Binary, Commit: commit,
			Run: run, Shard: o.shard, Attempt: o.attempt, Inputs: o.inputs, At: time.Now().UTC()}
		value, _ := json.Marshal(rec)
		if err := st.Put(ctx, passKey(target, t.Name, t.Key), value); err != nil {
			r.failures++
			continue
		}
		r.written++
	}
}

func (r *report) groupRows(b *strings.Builder) []keys.Join {
	inGroups, largest := 0, 0
	var vars []keys.Join
	for _, g := range r.keys.Groups {
		inGroups += len(g.Tests)
		largest = max(largest, len(g.Tests))
		vars = append(vars, g.Vars...)
	}
	fmt.Fprintf(b, "| Groups of top-level tests that share a written variable (report only) | %d |\n", len(r.keys.Groups))
	fmt.Fprintf(b, "| Top-level tests in those groups | %d |\n", inGroups)
	fmt.Fprintf(b, "| Largest group | %d |\n", largest)
	return vars
}

func nowOf(root string, o outcome) record.Now {
	now := record.Now{Tree: record.Tree{Root: root}}
	if o.inputs != nil {
		now.Env = o.inputs.EnvMap()
		now.Services = o.inputs.ServiceMap()
		now.Seen = map[string]string{}
		for _, f := range o.inputs.Files {
			now.Seen[f.Path] = f.State
		}
	}
	return now
}

func (r *report) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "### Test keys of `%s` (shadow)\n\n", r.target)
	b.WriteString("Every test ran as it would without this step; the step only reports.\n\n")
	if r.keys == nil {
		fmt.Fprintf(&b, "No keys: %v\n", r.err)
		return b.String()
	}
	total, ran, skipped, cachedOnly, notRun, reflected, complete := 0, 0, 0, 0, 0, 0, 0
	reasons := map[string][]string{}
	incomplete := map[string][]string{}
	for _, t := range r.keys.Tests {
		total++
		o, ok := r.outcome[t.Name]
		switch {
		case !ok:
			notRun++
		case o.fresh && o.result == "skipped":
			skipped++
		case o.fresh:
			ran++
		default:
			cachedOnly++
		}
		switch {
		case !ok || !o.fresh:
		case o.inputs == nil:
			incomplete["this job's run recorded nothing of it"] = append(incomplete["this job's run recorded nothing of it"], t.Name)
		case o.inputs.Complete:
			complete++
		default:
			incomplete[o.inputs.Reason] = append(incomplete[o.inputs.Reason], t.Name)
		}
		if t.Key == "" {
			reasons[t.Unknown] = append(reasons[t.Unknown], t.Name)
		} else if t.Reflect {
			reflected++
		}
	}
	unknown, refused := 0, 0
	for _, names := range reasons {
		unknown += len(names)
	}
	for _, names := range r.refused {
		refused += len(names)
	}
	s := r.keys.Stats
	fmt.Fprintf(&b, "| Tests with no key (not reusable) | %d |\n|---|---:|\n", unknown)
	fmt.Fprintf(&b, "| Test functions and subtests with a constant name | %d |\n", total)
	fmt.Fprintf(&b, "| Ran in this job | %d |\n", ran)
	fmt.Fprintf(&b, "| Of those, with a complete record of what they used | %d |\n", complete)
	fmt.Fprintf(&b, "| Skipped in this job | %d |\n", skipped)
	fmt.Fprintf(&b, "| Results Bazel copied from its cache, not runs | %d |\n", cachedOnly)
	fmt.Fprintf(&b, "| Not run in this job | %d |\n", notRun)
	fmt.Fprintf(&b, "| An unchanged key would have covered | %d |\n", len(r.covered))
	fmt.Fprintf(&b, "| Of those, failed in this job | %d |\n", len(r.wrong))
	fmt.Fprintf(&b, "| A stored pass under an unchanged static key, not covering | %d |\n", refused)
	fmt.Fprintf(&b, "| Keys that reach a method call chosen by reflection | %d |\n", reflected)
	joins := r.groupRows(&b)
	fmt.Fprintf(&b, "| Candidate passes written | %d |\n\n", r.written)
	fmt.Fprintf(&b, "| Packages in the test binary | %d |\n|---|---:|\n", s.Packages)
	fmt.Fprintf(&b, "| Analysed in this job | %d |\n", s.Analysed)
	fmt.Fprintf(&b, "| Read from the store | %d |\n", s.FromStore)
	fmt.Fprintf(&b, "| Packages Bazel builds otherwise than the analysis reads them | %d |\n", len(r.differ))
	keysFrom := "computed"
	if s.KeysFromStore {
		keysFrom = "read from the store"
	}
	fmt.Fprintf(&b, "| Test keys | %s |\n", keysFrom)
	fmt.Fprintf(&b, "| Store | %s |\n", r.storeKind())
	fmt.Fprintf(&b, "| Store calls that failed | %d |\n", s.StoreErrors+r.failures)
	fmt.Fprintf(&b, "| Seconds of analysis | %.1f |\n\n", s.Seconds)
	fmt.Fprintf(&b, "Bazel ran %d shard attempts of the target, %d of them copied from its cache; %d recorded what their tests used.\n\n", r.shards, r.cached, r.recorded)
	details(&b, "Why tests are not reusable", reasons)
	details(&b, "Why a test that ran has no complete record", incomplete)
	details(&b, "Why a stored pass under an unchanged static key does not cover the test", r.refused)
	details(&b, "Variables whose change kept a stored pass from covering a test", r.envLoss)
	if len(r.differ) > 0 {
		b.WriteString("<details><summary>Packages Bazel builds otherwise than the analysis reads them, and so are not reusable</summary>\n\n")
		var names []string
		for name := range r.differ {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			fmt.Fprintf(&b, "- %s\n", r.differ[name])
		}
		b.WriteString("\n</details>\n\n")
	}
	if len(joins) > 0 {
		b.WriteString("<details><summary>Variables that join the most tests</summary>\n\n")
		sort.SliceStable(joins, func(i, j int) bool { return joins[i].Tests > joins[j].Tests })
		for i, j := range joins {
			if i == 10 {
				fmt.Fprintf(&b, "- and %d more\n", len(joins)-i)
				break
			}
			fmt.Fprintf(&b, "- %s: %d tests reach it\n", j.ID, j.Tests)
		}
		b.WriteString("\n</details>\n\n")
	}
	if len(r.wrong) > 0 {
		fmt.Fprintf(&b, "A stored pass covers these failing tests: %s\n\n", strings.Join(r.wrong, ", "))
	}
	if r.err != nil {
		fmt.Fprintf(&b, "The report is incomplete: %v\n\n", r.err)
	}
	return b.String()
}

func details(b *strings.Builder, summary string, reasons map[string][]string) {
	if len(reasons) == 0 {
		return
	}
	fmt.Fprintf(b, "<details><summary>%s</summary>\n\n", summary)
	list := make([]string, 0, len(reasons))
	for reason := range reasons {
		list = append(list, reason)
	}
	sort.Slice(list, func(i, j int) bool {
		return len(reasons[list[i]]) > len(reasons[list[j]]) || len(reasons[list[i]]) == len(reasons[list[j]]) && list[i] < list[j]
	})
	for _, reason := range list {
		fmt.Fprintf(b, "- %d: %s (for example %s)\n", len(reasons[reason]), reason, reasons[reason][0])
	}
	b.WriteString("\n</details>\n\n")
}

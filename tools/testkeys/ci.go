package main

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/testkeys/internal/keys"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

const passFormat = 1

type passRecord struct {
	Format  int       `json:"format"`
	State   string    `json:"state"`
	Target  string    `json:"target"`
	Test    string    `json:"test"`
	Key     string    `json:"key"`
	Commit  string    `json:"commit"`
	Run     string    `json:"run"`
	Shard   int       `json:"shard"`
	Attempt int       `json:"attempt"`
	Inputs  any       `json:"inputs"`
	At      time.Time `json:"at"`
}

func passKey(target, test, key string) string {
	return store.Key("pass/v1", target, test, key)
}

type attempt struct {
	run, shard, attempt int
	cached              bool
}

type outcome struct {
	result  string
	fresh   bool
	shard   int
	attempt int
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
	if err := fs.Parse(args); err != nil {
		return err
	}
	pkg, err := labelPackage(*target)
	if err != nil || fs.NArg() != 0 || *bep == "" || *reports == "" {
		return errors.New("usage: testkeys ci [flags] -target //<package>:<name> -bep <file> -reports <dir> -commit <sha>")
	}
	st, err := store.Open(c.store)
	if err != nil {
		return err
	}
	rep := &report{target: *target}
	e, err := c.engine(st)
	if err == nil {
		var res *keys.Result
		res, err = compute(ctx, e, root, pkg, c.tagList())
		if err == nil {
			rep.keys = res
			err = rep.outcomes(*bep, *reports, *target)
		}
		if err == nil {
			rep.compare(ctx, st, *target, *commit)
		}
	}
	rep.err = err
	text := rep.markdown()
	fmt.Fprint(stdout, text)
	if *summaryPath != "" {
		f, ferr := os.OpenFile(*summaryPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if ferr != nil {
			return errors.Join(err, ferr)
		}
		_, werr := io.WriteString(f, text)
		return errors.Join(err, werr, f.Close())
	}
	return err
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
	keys     *keys.Result
	outcome  map[string]outcome
	shards   int
	cached   int
	covered  []string
	wrong    []string
	written  int
	failures int
	err      error
}

func (r *report) outcomes(bepPath, reports, target string) error {
	attempts, err := readBEP(bepPath, target)
	if err != nil {
		return err
	}
	r.outcome = map[string]outcome{}
	dir, name, _ := strings.Cut(strings.TrimPrefix(target, "//"), ":")
	for _, a := range attempts {
		r.shards++
		if a.cached {
			r.cached++
		}
		suffix := ""
		if a.run != 1 || a.shard != 1 || a.attempt != 1 {
			suffix = fmt.Sprintf("run-%d-shard-%d-attempt-%d", a.run, a.shard, a.attempt)
		}
		var cases map[string]string
		for _, top := range []string{"test-reports", "failed-tests"} {
			path := filepath.Join(reports, top, filepath.FromSlash(dir), name, suffix, "test.xml")
			if cases, err = readJUnit(path); err == nil {
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		for test, result := range cases {
			o := outcome{result: result, fresh: !a.cached, shard: a.shard, attempt: a.attempt}
			if prev, seen := r.outcome[test]; seen && (prev.fresh && !o.fresh || prev.fresh == o.fresh && prev.result == "failed") {
				continue
			}
			r.outcome[test] = o
		}
	}
	return nil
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
	for sc.Scan() {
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
				CachedLocally bool `json:"cachedLocally"`
				ExecutionInfo struct {
					CachedRemotely bool `json:"cachedRemotely"`
				} `json:"executionInfo"`
			} `json:"testResult"`
		}
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			break
		}
		id := ev.ID.TestResult
		if id == nil || ev.TestResult == nil || id.Label != target {
			continue
		}
		out = append(out, attempt{run: max(id.Run, 1), shard: max(id.Shard, 1), attempt: max(id.Attempt, 1),
			cached: ev.TestResult.CachedLocally || ev.TestResult.ExecutionInfo.CachedRemotely})
	}
	return out, sc.Err()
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

func (r *report) compare(ctx context.Context, st store.Store, target, commit string) {
	run := strings.Join([]string{os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_RUN_ID"), os.Getenv("GITHUB_RUN_ATTEMPT")}, "/")
	for _, t := range r.keys.Tests {
		if t.Key == "" {
			continue
		}
		o, ran := r.outcome[t.Name]
		b, ok, err := st.Get(ctx, passKey(target, t.Name, t.Key))
		if err != nil {
			r.failures++
		}
		var prev passRecord
		if ok && json.Unmarshal(b, &prev) == nil && prev.Format == passFormat && prev.Key == t.Key && prev.Test == t.Name {
			r.covered = append(r.covered, t.Name)
			if ran && o.fresh && o.result == "failed" {
				r.wrong = append(r.wrong, t.Name)
			}
		}
		if !ran || !o.fresh || o.result != "passed" {
			continue
		}
		rec := passRecord{Format: passFormat, State: "candidate", Target: target, Test: t.Name, Key: t.Key, Commit: commit,
			Run: run, Shard: o.shard, Attempt: o.attempt, At: time.Now().UTC()}
		value, _ := json.Marshal(rec)
		if err := st.Put(ctx, passKey(target, t.Name, t.Key), value); err != nil {
			r.failures++
			continue
		}
		r.written++
	}
}

func (r *report) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "### Test keys of `%s` (shadow)\n\n", r.target)
	b.WriteString("Every test ran as it would without this step; the step only reports.\n\n")
	if r.keys == nil {
		fmt.Fprintf(&b, "No keys: %v\n", r.err)
		return b.String()
	}
	total, ran, cachedOnly, notRun := 0, 0, 0, 0
	reasons := map[string][]string{}
	for _, t := range r.keys.Tests {
		total++
		switch o, ok := r.outcome[t.Name]; {
		case !ok:
			notRun++
		case o.fresh:
			ran++
		default:
			cachedOnly++
		}
		if t.Key == "" {
			reasons[t.Unknown] = append(reasons[t.Unknown], t.Name)
		}
	}
	unknown := 0
	for _, names := range reasons {
		unknown += len(names)
	}
	s := r.keys.Stats
	fmt.Fprintf(&b, "| Test functions and subtests with a constant name | %d |\n|---|---:|\n", total)
	fmt.Fprintf(&b, "| Ran in this job | %d |\n", ran)
	fmt.Fprintf(&b, "| Results Bazel copied from its cache, not runs | %d |\n", cachedOnly)
	fmt.Fprintf(&b, "| Not run in this job | %d |\n", notRun)
	fmt.Fprintf(&b, "| An unchanged key would have covered | %d |\n", len(r.covered))
	fmt.Fprintf(&b, "| Of those, failed in this job | %d |\n", len(r.wrong))
	fmt.Fprintf(&b, "| Not reusable | %d |\n", unknown)
	fmt.Fprintf(&b, "| Candidate passes written | %d |\n\n", r.written)
	fmt.Fprintf(&b, "| Packages in the test binary | %d |\n|---|---:|\n", s.Packages)
	fmt.Fprintf(&b, "| Analysed in this job | %d |\n", s.Analysed)
	fmt.Fprintf(&b, "| Read from the store | %d |\n", s.FromStore)
	keysFrom := "computed"
	if s.KeysFromStore {
		keysFrom = "read from the store"
	}
	fmt.Fprintf(&b, "| Test keys | %s |\n", keysFrom)
	fmt.Fprintf(&b, "| Store calls that failed | %d |\n", s.StoreErrors+r.failures)
	fmt.Fprintf(&b, "| Seconds of analysis | %.1f |\n\n", s.Seconds)
	fmt.Fprintf(&b, "Bazel ran %d shard attempts of the target, %d of them copied from its cache.\n\n", r.shards, r.cached)
	if len(reasons) > 0 {
		b.WriteString("<details><summary>Why tests are not reusable</summary>\n\n")
		var list []string
		for reason := range reasons {
			list = append(list, reason)
		}
		sort.Slice(list, func(i, j int) bool {
			return len(reasons[list[i]]) > len(reasons[list[j]]) || len(reasons[list[i]]) == len(reasons[list[j]]) && list[i] < list[j]
		})
		for _, reason := range list {
			fmt.Fprintf(&b, "- %d: %s (for example %s)\n", len(reasons[reason]), reason, reasons[reason][0])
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

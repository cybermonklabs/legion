package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/keys"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

const passFormat = 2

// passState is the state of every pass this writes: a candidate, which a later reader promotes or
// drops. A record of any other state is no pass of this program.
const passState = "candidate"

type passRecord struct {
	Format  int       `json:"format"`
	State   string    `json:"state"`
	Target  string    `json:"target"`
	Test    string    `json:"test"`
	Key     string    `json:"key"`
	Binary  string    `json:"binary"`
	Commit  string    `json:"commit"`
	Run     string    `json:"run"`
	Event   string    `json:"event"`
	Ref     string    `json:"ref"`
	Tree    string    `json:"tree"`
	Shard   int       `json:"shard"`
	Attempt int       `json:"attempt"`
	Inputs  any       `json:"inputs"`
	At      time.Time `json:"at"`
}

// runOf names the run a record comes from, as the runner states it and with nothing read into it:
// GITHUB_EVENT_NAME and GITHUB_REF. It says which runs are alike and not which to trust: any job
// that can write the store can write any event and ref into a record.
type runOf struct {
	event string
	ref   string
}

// refKind is the kind of ref a run tested, so that two runs of one kind are equal while the
// number of the pull request or of the merge bot's staging group is not. A ref of no kind this
// names is its own kind.
func refKind(ref string) string {
	switch {
	case strings.HasPrefix(ref, "refs/pull/"):
		return "refs/pull/*"
	case strings.HasPrefix(ref, "refs/heads/automation/merge-bot/"):
		return "refs/heads/automation/merge-bot/*"
	default:
		return ref
	}
}

// sameKind reports whether the run that wrote the stored pass and this run are of one kind: the
// same event, on the same kind of ref. A record that names no run is unknown — every record
// stored before this field is — and is of no kind, so the next run writes over it once.
func sameKind(stored, mine runOf) bool {
	return stored.event != "" && stored.ref != "" && stored.event == mine.event && refKind(stored.ref) == refKind(mine.ref)
}

// treeOf is the tree of the commit the job tested, as git writes it: the content the tests ran
// on. The merge bot squashes a staging group again when it lands it, so the commit on main is
// never the commit a job tested, while the tree can be the same tree.
//
// It answers for the checkout whose root is root and for no other: git would take the repository
// that GIT_DIR or GIT_WORK_TREE names in place of root's, and from a directory inside a checkout
// it would answer for that whole checkout.
func treeOf(ctx context.Context, root string) (string, error) {
	revParse := func(arg string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", arg)
		cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
			return strings.HasPrefix(kv, "GIT_DIR=") || strings.HasPrefix(kv, "GIT_WORK_TREE=")
		})
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("git rev-parse %s: %w: %s", arg, err, strings.TrimSpace(stderr.String()))
		}
		return strings.TrimSpace(string(out)), nil
	}
	inside, err := revParse("--show-prefix")
	if err != nil {
		return "", err
	}
	if inside != "" {
		return "", fmt.Errorf("%s is the directory %s of a checkout and not its root", root, inside)
	}
	return revParse("HEAD^{tree}")
}

// treeCell is the tree of the checkout as one cell of the table, or why it is unknown.
func (r *report) treeCell() string {
	if r.treeErr != nil {
		return "unknown: " + strings.NewReplacer("|", "\\|", "\n", " ").Replace(r.treeErr.Error())
	}
	return r.tree
}

func passKey(target, test, key string) string {
	return store.Key("pass/v3", target, test, key)
}

// attempt is one result of a public test. public numbers the public tests that share out the tests of
// one binary, as shardOf reads it from the label.
type attempt struct {
	name                            string
	public                          int
	run, shard, bazelShard, attempt int
	cached, passed                  bool
}

type outcome struct {
	result  string
	fresh   bool
	whole   bool
	shard   int
	attempt int
}

func ciCommand(ctx context.Context, root string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("ci", flag.ContinueOnError)
	var c common
	c.register(fs)
	target := fs.String("target", "", "the Bazel label of the Go test target, such as //packages/envoy/internal/cistore:cistore_test")
	var from bazelOutput
	fs.StringVar(&from.bep, "bep", "", "the Build Event Protocol file (--build_event_json_file) of the job's bazel test")
	reports := fs.String("reports", "", "the directory that holds test-reports/ and failed-tests/, as CI's report step copies them")
	commit := fs.String("commit", "", "the commit the job tested")
	summaryPath := fs.String("summary", os.Getenv("GITHUB_STEP_SUMMARY"), "the file the report is appended to")
	fs.StringVar(&from.cquery, "bazel-cquery", "", "the output of bazel cquery --transitions=lite --output=jsonproto over the target's dependencies, with the options of the job's bazel test")
	fs.StringVar(&from.runfiles, "bazel-runfiles", "", "the output of bazel cquery --output=starlark --starlark:file=tools/testkeys/runfiles.bzl for the target, with the same options")
	fs.StringVar(&from.repos, "bazel-repos", "", `the output of bazel mod dump_repo_mapping ""`)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if _, err := labelPackage(*target); err != nil || fs.NArg() != 0 || *reports == "" || from.bep == "" || from.cquery == "" || from.runfiles == "" || from.repos == "" {
		return errors.New("usage: testkeys ci [flags] -target //<package>:<name> -bep <file> -reports <dir> -bazel-cquery <file> -bazel-runfiles <file> -bazel-repos <file> -commit <sha>")
	}
	st, err := store.Open(c.store)
	if err != nil {
		return err
	}
	rep := &report{target: *target, store: c.store, local: platform() == localPlatform}
	rep.err = rep.run(ctx, &c, st, root, from, *reports, *commit)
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

// built is a target's test binary as one run of Bazel built it: what the go command lists for it, with
// each package that Bazel builds otherwise marked as unknown and named in differ, and the engine
// that holds the settings Bazel gave the build and the run.
type built struct {
	bin    *golist.Binary
	engine *keys.Engine
	run    *bazelRun
	differ map[string]string
}

// bazelOutput are the files that hold what Bazel says of one run: its build events, and what bazel cquery
// and bazel mod print with the options of that run.
type bazelOutput struct{ bep, cquery, runfiles, repos string }

func (c *common) builtBy(ctx context.Context, st store.Store, root, target string, from bazelOutput) (*built, error) {
	pkg, err := labelPackage(target)
	if err != nil {
		return nil, err
	}
	run, err := readBEP(from.bep, target)
	if err != nil {
		return nil, err
	}
	g, err := readBazelCquery(from.cquery)
	if err != nil {
		return nil, err
	}
	if g.repos, err = readRepositories(from.repos); err != nil {
		return nil, err
	}
	gets, err := readRunfiles(from.runfiles, target)
	if err != nil {
		return nil, err
	}
	view, err := g.viewOf(target, run.config)
	if err != nil {
		return nil, err
	}
	g.account(view, gets)
	run.keep(view.shards)
	bin, err := golist.Load(ctx, root, pkg, golist.Options{Tags: append(c.tagList(), view.tags...), Race: view.race, Env: []string{"CGO_ENABLED=1"}})
	if err != nil {
		return nil, err
	}
	differ := view.mismatches(root, bin)
	view.named = append(view.named, view.readAsText(bin)...)
	contents, unread := view.contents(root, run.bazel)
	tags, unparsed := constraints(root, bin)
	if why := cmp.Or(unread, unparsed); why != "" {
		differ[ownPackage] = cmp.Or(differ[ownPackage], why)
	}
	view.mark(bin, differ)
	bin.Unknown = cmp.Or(bin.Unknown, run.unknown)
	e, err := c.engine(st)
	if err != nil {
		return nil, err
	}
	e.Settings = slices.Concat(e.Settings, view.settings, contents, tags, run.options)
	e.BazelRoot = root
	return &built{bin: bin, engine: e, run: run, differ: differ}, nil
}

func (r *report) run(ctx context.Context, c *common, st store.Store, root string, from bazelOutput, reports, commit string) error {
	start := time.Now()
	b, err := c.builtBy(ctx, st, root, r.target, from)
	if err != nil {
		return err
	}
	r.reading = time.Since(start)
	r.differ, r.apart = b.differ, b.run.apart
	if r.keys, err = runIn(ctx, b.engine, root, b.bin); err != nil {
		return err
	}
	if err := r.outcomes(b.run.attempts, reports, r.target); err != nil {
		return err
	}
	r.tree, r.treeErr = treeOf(ctx, root)
	start = time.Now()
	r.compare(ctx, st, r.target, commit)
	r.comparing = time.Since(start)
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
	tree     string
	treeErr  error
	store    string
	keys     *keys.Result
	differ   map[string]string
	outcome  map[string]outcome
	shards   int
	cached   int
	noReport int
	apart    []string
	covered  []string
	// unread are the tests whose lookup failed, and unreadErr says why the last of them did.
	unread    []string
	unreadErr error
	wrong     []string
	written   int
	kept      int
	local     bool
	failures  int
	err       error

	reading   time.Duration
	comparing time.Duration
}

func (r *report) outcomes(attempts []attempt, reports, target string) error {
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
		var err error
		for _, top := range []string{"test-reports", "failed-tests"} {
			path := filepath.Join(reports, top, filepath.FromSlash(dir), a.name, suffix, "test.xml")
			if cases, err = readJUnit(path); err == nil {
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if err != nil {
			r.noReport++
		}
		for test, result := range cases {
			o := outcome{result: result, fresh: !a.cached, whole: a.passed, shard: a.shard, attempt: a.attempt}
			if prev, seen := r.outcome[test]; seen && (prev.fresh && !o.fresh || prev.fresh == o.fresh && prev.result == "failed") {
				continue
			}
			r.outcome[test] = o
		}
	}
	return nil
}

var (
	// harmlessOptions change neither what Bazel compiles nor what a test meets when it runs.
	// build_runfile_links is one since it says when Bazel writes the links to a test's runfiles, for
	// every target it builds or for a test about to run, and the test finds the same links.
	harmlessOptions = regexp.MustCompile(`^--(no)?(build_runfile_links|config|enable_platform_specific_config|repo_env|build_metadata|symlink_prefix|downloader_config|lockfile_mode|` +
		`keep_going|jobs|local_resources|verbose_failures|rewind_lost_inputs|skip_incompatible_explicit_targets|target_pattern_file|build_tests_only|` +
		`(build|test)_tag_filters|test_size_filters|test_output|cache_test_results|experimental_ui_\w+|(show|build_event|bes|execution_log|remote|experimental_remote)_\w+)(=|$)`)
	// The program of --run_under is put before every test, and Bazel's list of what a test gets leaves it out.
	// Every key holds the files of bazel/sh, so it can be one of those and no other.
	runOptions = regexp.MustCompile(`^--((no)?(test_env|test_arg|test_filter|test_timeout|test_sharding_strategy|flaky_test_attempts|runs_per_test|` +
		`sandbox_\w+|spawn_strategy|color|repository_cache|repo_contents_cache|experimental_circuit_breaker_strategy|` +
		`incompatible_strict_action_env|incompatible_remote_local_fallback_for_remote_cache)(=|$)|run_under=//bazel/sh:[\w.-]+$)`)
	harmlessFlags = regexp.MustCompile(`^--@@?rules_itest\+?//:allow_configuring_tmpdir(=|$)`)
	// linkFlags change how rules_go links a test binary and not which files it compiles, so they join
	// the key with their values and leave the analysis as it is.
	linkFlags = regexp.MustCompile(`^--@@?rules_go\+?//go/config:gc_linkopts(=|$)`)
)

// bazelRun is what the build event file says of one bazel test command. config is the checksum of
// the configuration the target's test ran in, apart names the test targets whose results are left
// out of attempts, since their names say shard and the target's arguments do not, and bazel is the
// directory that Bazel keeps for the checkout (its output base).
type bazelRun struct {
	attempts []attempt
	apart    []string
	config   string
	bazel    string
	options  []string
	unknown  string
}

func readBEP(path, target string) (*bazelRun, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := &bazelRun{}
	refuse := func(option string) {
		if out.unknown == "" {
			out.unknown = "the bazel command holds " + option + ", and testkeys does not know what it makes Bazel compile"
		}
	}
	parsed, canonical := false, false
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
					Config  struct {
						ID string `json:"id"`
					} `json:"configuration"`
				} `json:"testResult"`
			} `json:"id"`
			TestResult *struct {
				Status        string `json:"status"`
				CachedLocally bool   `json:"cachedLocally"`
				ExecutionInfo struct {
					CachedRemotely bool `json:"cachedRemotely"`
				} `json:"executionInfo"`
			} `json:"testResult"`
			OptionsParsed *struct {
				CmdLine []string `json:"cmdLine"`
			} `json:"optionsParsed"`
			CommandLine *struct {
				Label    string `json:"commandLineLabel"`
				Sections []struct {
					OptionList struct {
						Option []struct {
							CombinedForm string `json:"combinedForm"`
						} `json:"option"`
					} `json:"optionList"`
				} `json:"sections"`
			} `json:"structuredCommandLine"`
			Workspace struct {
				LocalExecRoot string `json:"localExecRoot"`
			} `json:"workspaceInfo"`
		}
		if err := json.Unmarshal(sc.Bytes(), &ev); err != nil {
			cut = true
			continue
		}
		if at := ev.Workspace.LocalExecRoot; at != "" {
			// Bazel runs its actions in execroot/_main, beside external, where it fetches to.
			out.bazel = filepath.Dir(filepath.Dir(at))
		}
		if ev.OptionsParsed != nil {
			parsed = true
			for _, o := range ev.OptionsParsed.CmdLine {
				if harmlessOptions.MatchString(o) {
					continue
				}
				if !runOptions.MatchString(o) {
					refuse(o)
				}
				out.options = append(out.options, "bazel option "+strconv.Itoa(len(out.options))+" "+o)
			}
		}
		if ev.CommandLine != nil && ev.CommandLine.Label == "canonical" {
			canonical = true
			for _, section := range ev.CommandLine.Sections {
				for _, o := range section.OptionList.Option {
					flag := o.CombinedForm
					if !strings.HasPrefix(flag, "--@") && !strings.HasPrefix(flag, "--//") || harmlessFlags.MatchString(flag) {
						continue
					}
					if !linkFlags.MatchString(flag) {
						refuse(flag)
					}
					out.options = append(out.options, "bazel flag "+flag)
				}
			}
		}
		id := ev.ID.TestResult
		if id == nil || ev.TestResult == nil {
			continue
		}
		shard, ok := shardOf(id.Label, target)
		if !ok {
			continue
		}
		if id.Config.ID == "" || len(out.attempts) > 0 && out.config != id.Config.ID {
			return nil, fmt.Errorf("%s holds results of %s in the configurations %q and %q, so nothing says which one the keys are of", path, target, out.config, id.Config.ID)
		}
		out.config = id.Config.ID
		_, name, _ := strings.Cut(id.Label, ":")
		a := attempt{name: name, public: shard, run: max(id.Run, 1), bazelShard: max(id.Shard, 1), attempt: max(id.Attempt, 1),
			cached: ev.TestResult.CachedLocally || ev.TestResult.ExecutionInfo.CachedRemotely, passed: ev.TestResult.Status == "PASSED"}
		a.shard = a.bazelShard
		if shard > 1 {
			a.shard = shard
		}
		out.attempts = append(out.attempts, a)
	}
	if (!parsed || !canonical) && out.unknown == "" {
		out.unknown = "the build event file does not list the options of the bazel command"
	}
	return out, sc.Err()
}

// keep leaves in attempts the results of the public tests that share out the tests of the target's binary,
// and names the others in apart: a macro can number test targets of their own in the same way.
func (r *bazelRun) keep(shards int) {
	r.attempts = slices.DeleteFunc(r.attempts, func(a attempt) bool {
		if a.public > shards && !slices.Contains(r.apart, a.name) {
			r.apart = append(r.apart, a.name)
		}
		return a.public > shards
	})
	slices.Sort(r.apart)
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

// storeWorkers is how many store calls compare makes at once. A job's store is the bazel-remote
// cache on the job's own loopback, which reads from the R2 bucket whatever its disk lacks, and
// its disk is empty when the job starts; so a call waits on the network far longer than it
// computes, and the count is not bounded by the processors. Twelve took the gain that counted
// when the step had five minutes, and six jobs then ask the bucket for 72 requests at once, where
// twenty-four workers would ask for 144. Pull request #14525 has the measurements. With twelve,
// comparing 384 tests took 4 to 10 seconds of the report's 90 in pull request #13900's runs. The
// analysis before it asks as many at once, and never at the same time as compare.
const storeWorkers = keys.StoreCalls

// compared is what the store said about one test, as the table counts it. Each worker fills its
// own, and compare folds them in the order of the tests, so the report does not turn on which
// worker answered first.
type compared struct {
	unread   error
	covered  bool
	wrong    bool
	written  bool
	kept     bool
	failures int
}

func (r *report) compare(ctx context.Context, st store.Store, target, commit string) {
	if r.local {
		return
	}
	run := strings.Join([]string{os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_RUN_ID"), os.Getenv("GITHUB_RUN_ATTEMPT")}, "/")
	mine := runOf{event: os.Getenv("GITHUB_EVENT_NAME"), ref: os.Getenv("GITHUB_REF")}
	said := make([]compared, len(r.keys.Tests))
	sem := make(chan struct{}, storeWorkers)
	var wg sync.WaitGroup
	for i, t := range r.keys.Tests {
		if t.Key == "" {
			continue
		}
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			said[i] = r.pass(ctx, st, target, commit, run, mine, t)
		})
	}
	wg.Wait()
	for i, c := range said {
		name := r.keys.Tests[i].Name
		if c.covered {
			r.covered = append(r.covered, name)
		}
		if c.wrong {
			r.wrong = append(r.wrong, name)
		}
		if c.written {
			r.written++
		}
		if c.kept {
			r.kept++
		}
		if c.unread != nil {
			r.unread = append(r.unread, name)
			r.unreadErr = c.unread
		}
		r.failures += c.failures
	}
}

// pass reads the store's pass for one test and writes this job's where the store holds none from
// a run of this kind. It only reads r, so the workers of compare share nothing they write.
func (r *report) pass(ctx context.Context, st store.Store, target, commit, run string, mine runOf, t keys.TestKey) compared {
	var c compared
	o, ran := r.outcome[t.Name]
	key := passKey(target, t.Name, t.Key)
	b, ok, err := st.Get(ctx, key)
	if err != nil {
		c.failures++
		c.unread = err
	}
	var prev passRecord
	// Every field the record names of itself is checked, as each analysis record of internal/keys
	// checks its own: the store key binds the target and the key, so a record that names another
	// target, or no candidate state, is a read that went wrong rather than this test's pass. It
	// covers nothing and this run writes its own over it, since a pass of a run of this kind is
	// written again no more.
	held := ok && json.Unmarshal(b, &prev) == nil && prev.Format == passFormat && prev.Key == t.Key &&
		prev.Test == t.Name && prev.Target == target && prev.State == passState
	if held {
		c.covered = true
		c.wrong = ran && o.fresh && o.result == "failed"
	}
	if !ran || !o.fresh || !o.whole || o.result != "passed" {
		return c
	}
	if held && sameKind(runOf{event: prev.Event, ref: prev.Ref}, mine) {
		c.kept = true
		return c
	}
	rec := passRecord{Format: passFormat, State: passState, Target: target, Test: t.Name, Key: t.Key, Binary: r.keys.Binary, Commit: commit,
		Run: run, Event: mine.event, Ref: mine.ref, Tree: r.tree, Shard: o.shard, Attempt: o.attempt, At: time.Now().UTC()}
	value, _ := json.Marshal(rec)
	if err := st.Put(ctx, key, value); err != nil {
		c.failures++
		return c
	}
	c.written = true
	return c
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

// byCount are the reasons, the one of the most tests first.
func byCount(reasons map[string][]string) []string {
	return slices.SortedFunc(maps.Keys(reasons), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(reasons[b]), len(reasons[a])), cmp.Compare(a, b))
	})
}

func noKeyReason(reasons map[string][]string) string {
	if len(reasons) == 0 {
		return "the binary holds no test"
	}
	names := byCount(reasons)
	text := names[0]
	switch more := len(names) - 1; more {
	case 0:
	case 1:
		text += " (and 1 more reason, below)"
	default:
		text += fmt.Sprintf(" (and %d more reasons, below)", more)
	}
	return strings.ReplaceAll(text, "\n", " ")
}

// listed are the names of at most two thousand tests, one line each: a step's summary holds at
// most 1 MiB, and GitHub drops a larger one whole.
func listed(b *strings.Builder, names []string) {
	const most = 2000
	for i, name := range names {
		if i == most {
			fmt.Fprintf(b, "- and %d more\n", len(names)-most)
			return
		}
		fmt.Fprintf(b, "- `%s`\n", name)
	}
}

func (r *report) markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "### Test keys of `%s`: which tests a stored pass would have covered\n\n", r.target)
	b.WriteString("Each test has a key, a hash of all that the test can use. A test with the key of a pass that an earlier run stored would not have had to run again. ")
	b.WriteString("A job that uses the shared cache stores the passes of the tests it runs, a pull request's job too, so no stored pass may stand in for a run yet. ")
	b.WriteString("A job without it, such as one of a fork or of Dependabot, stores none. ")
	b.WriteString("**Nothing was skipped:** this is a report alone, Bazel ran each test or took its result from its own cache as it would without it, and the report cannot fail the job.\n\n")
	if r.err != nil {
		fmt.Fprintf(&b, "**There is no table for this run:** %v\n\n", r.err)
		return b.String()
	}
	total, subtests, ran, skipped, cachedOnly, notRun := 0, 0, 0, 0, 0, 0
	covered, unread := map[string]bool{}, map[string]bool{}
	for _, name := range r.covered {
		covered[name] = true
	}
	for _, name := range r.unread {
		unread[name] = true
	}
	var fresh []string
	reasons := map[string][]string{}
	for _, t := range r.keys.Tests {
		total++
		if strings.Contains(t.Name, "/") {
			subtests++
		}
		switch o, ok := r.outcome[t.Name]; {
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
		case t.Key == "":
			reasons[t.Unknown] = append(reasons[t.Unknown], t.Name)
		case !covered[t.Name] && !unread[t.Name]:
			fresh = append(fresh, t.Name)
		}
	}
	unknown := 0
	for _, names := range reasons {
		unknown += len(names)
	}
	failures := r.keys.Stats.StoreErrors + r.failures
	switch {
	case unknown == total:
		fmt.Fprintf(&b, "**No test has a key, so nothing could be compared:** %s\n\n", noKeyReason(reasons))
	case r.local:
		b.WriteString("**Nothing was compared:** this job does not use the shared cache, which holds the passes of earlier runs (it has no LEGION_PLATFORM).\n\n")
	case len(r.unread) == total-unknown:
		fmt.Fprintf(&b, "**Nothing was compared:** the store of earlier runs did not answer: %v\n\n", r.unreadErr)
	default:
		fmt.Fprintf(&b, "| Tests and subtests of this target | %d |\n|---|---:|\n", total)
		fmt.Fprintf(&b, "| Same key as a stored pass: would not have had to run again | %d |\n", len(r.covered))
		fmt.Fprintf(&b, "| No stored pass with this key | %d |\n", len(fresh))
		fmt.Fprintf(&b, "| No key: the tool cannot tell what the test uses | %d |\n\n", unknown)
		if len(r.unread) > 0 {
			fmt.Fprintf(&b, "**The store of earlier runs did not answer for %d of these tests, so they were not compared:** %v\n\n", len(r.unread), r.unreadErr)
		}
		if len(r.wrong) > 0 {
			fmt.Fprintf(&b, "**Failed here although a stored pass has the same key:** %s. Such a test is flaky, or its key misses something.\n\n", strings.Join(r.wrong, ", "))
		}
		if len(fresh) > 0 {
			fmt.Fprintf(&b, "<details><summary>The %d tests with no stored pass for their key</summary>\n\n", len(fresh))
			listed(&b, fresh)
			b.WriteString("\n</details>\n\n")
		}
		if len(r.covered) > 0 {
			fmt.Fprintf(&b, "<details><summary>The %d tests that a stored pass would have covered</summary>\n\n", len(r.covered))
			listed(&b, r.covered)
			b.WriteString("\n</details>\n\n")
		}
	}
	if len(reasons) > 0 {
		b.WriteString("<details><summary>Why tests have no key</summary>\n\n")
		for _, reason := range byCount(reasons) {
			fmt.Fprintf(&b, "- %d: %s (for example %s)\n", len(reasons[reason]), reason, reasons[reason][0])
		}
		b.WriteString("\n</details>\n\n")
	}
	if len(r.differ) > 0 {
		b.WriteString("<details><summary>Packages that Bazel builds otherwise than the analysis reads them</summary>\n\n")
		for _, name := range slices.Sorted(maps.Keys(r.differ)) {
			fmt.Fprintf(&b, "- %s\n", r.differ[name])
		}
		b.WriteString("\n</details>\n\n")
	}
	s := r.keys.Stats
	b.WriteString("<details><summary>Numbers for those who work on this report</summary>\n\n")
	fmt.Fprintf(&b, "| Of the tests, subtests | %d |\n|---|---:|\n", subtests)
	fmt.Fprintf(&b, "| Ran in this job | %d |\n", ran)
	fmt.Fprintf(&b, "| Skipped in this job | %d |\n", skipped)
	fmt.Fprintf(&b, "| Results Bazel copied from its cache, not runs | %d |\n", cachedOnly)
	fmt.Fprintf(&b, "| Not run in this job | %d |\n", notRun)
	joins := r.groupRows(&b)
	fmt.Fprintf(&b, "| Candidate passes written | %d |\n", r.written)
	fmt.Fprintf(&b, "| Already stored, not written again | %d |\n", r.kept)
	fmt.Fprintf(&b, "| Packages in the test binary | %d |\n", s.Packages)
	fmt.Fprintf(&b, "| Of our own modules | %d |\n", s.Own)
	fmt.Fprintf(&b, "| Analysed in this job | %d |\n", s.Analysed)
	fmt.Fprintf(&b, "| Read from the store | %d |\n", s.FromStore)
	fmt.Fprintf(&b, "| Packages Bazel builds otherwise than the analysis reads them | %d |\n", len(r.differ))
	keysFrom := "computed"
	if s.KeysFromStore {
		keysFrom = "read from the store"
	}
	fmt.Fprintf(&b, "| Test keys | %s |\n", keysFrom)
	fmt.Fprintf(&b, "| Store | %s |\n", r.storeKind())
	fmt.Fprintf(&b, "| Tree of the checkout the job tested | %s |\n", r.treeCell())
	fmt.Fprintf(&b, "| Store calls that failed | %d |\n", failures)
	fmt.Fprintf(&b, "| Seconds to read the build, to analyse it and to compare | %.1f + %.1f + %.1f |\n\n", r.reading.Seconds(), s.Seconds, r.comparing.Seconds())
	fmt.Fprintf(&b, "Bazel ran %d shard attempts of the target, %d of them copied from its cache.\n\n", r.shards, r.cached)
	if r.noReport > 0 {
		fmt.Fprintf(&b, "%d of them left no test report, so their tests count as not run.\n\n", r.noReport)
	}
	if len(r.apart) > 0 {
		fmt.Fprintf(&b, "Not counted: the results of %s. Each is named like a shard of the target, but the target's arguments do not make it one, so it is a test of its own.\n\n", strings.Join(r.apart, ", "))
	}
	if len(joins) > 0 {
		b.WriteString("Variables that join the most tests:\n\n")
		sort.SliceStable(joins, func(i, j int) bool { return joins[i].Tests > joins[j].Tests })
		for i, j := range joins {
			if i == 10 {
				fmt.Fprintf(&b, "- and %d more\n", len(joins)-i)
				break
			}
			fmt.Fprintf(&b, "- %s: %d tests reach it\n", j.ID, j.Tests)
		}
		b.WriteString("\n")
	}
	b.WriteString("</details>\n\n")
	return b.String()
}

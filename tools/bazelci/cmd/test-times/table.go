package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// slowSeconds is the pull-request 90th percentile above which a target is slow, in every table: it
// runs in merge groups, not on pull requests.
const slowSeconds = 600

// minLintHeads is the fewest heads whose samples place a lint check target from the cut's own
// runs: three, one sample a run at successive heads. Any other p90 rests on one sample or more; a
// target with none keeps its placement before the cut.
const minLintHeads = 3

type table struct {
	Base    string            `json:"base"`
	Runs    tableRuns         `json:"runs"`
	Targets map[string]*row   `json:"targets"`
	Limits  map[string]*limit `json:"limits"`
	// unheld names each hold the first table did not carry over to some of its targets, why, and
	// those targets, by hold and why; the report prints it, and the table file does not hold it.
	unheld map[string]*unheldHold
}

type unheldHold struct {
	hold, why string
	targets   []string
}

type tableRuns struct {
	Pack     []string `json:"pack"`
	PR       []string `json:"pr"`
	LintPR   []string `json:"lint_pr"`
	Ordinary []string `json:"ordinary"`
	Pair     []string `json:"pair"`
}

type row struct {
	PackS      float64  `json:"pack_s"`
	PackRuns   []string `json:"pack_runs"`
	Placement  string   `json:"placement"`
	PRP90S     *float64 `json:"pr_p90_s"`
	PRSamples  int      `json:"pr_samples"`
	PRRuns     []string `json:"pr_runs"`
	PRHeads    []string `json:"pr_heads"`
	PRProfiles []string `json:"pr_profiles"`
	PRSince    string   `json:"pr_since"`
	Owners     []owner  `json:"owners"`
	Slow       bool     `json:"slow"`
}

type limit struct {
	OrdinaryMinutes *int `json:"ordinary_minutes"`
	PairMinutes     *int `json:"pair_minutes"`
	SetupMinutes    *int `json:"setup_minutes"`
}

// deps are the table's reads of the checkout, which the tests answer themselves.
type deps struct {
	// resolve returns the full commit a revision names.
	resolve func(rev string) (string, error)
	// show returns a file as the commit holds it.
	show func(sha, path string) ([]byte, error)
	// plan writes the commit's configured plan and returns its path and what removes it.
	plan func(sha string) (string, func(), error)
}

type options struct {
	pack, pr, lintPR, ordinary, pair                       []string
	base, artifacts, basePlan, replaces, popFile, previous string
	preHold                                                string
}

// packed is one target's packing time: the largest of its pack runs, and the runs that gave it.
type packed struct {
	seconds float64
	runs    []string
}

func runTable(args []string, stdout, stderr io.Writer, d deps) int {
	flags := flag.NewFlagSet("test-times table", flag.ContinueOnError)
	flags.SetOutput(stderr)
	var pack, pr, lintPR, ordinary, pair runIDs
	flags.Var(&pack, "pack-runs", "the fresh named-job dispatches at the candidate head, whose executed times pack the legs")
	flags.Var(&pr, "pr-runs", "pull-request runs of main's history, whose executed times place each target")
	flags.Var(&lintPR, "lint-pr-runs", "the cut's own draft pull-request runs, three or more at distinct heads, whose times place lint's check targets")
	flags.Var(&ordinary, "ordinary-runs", "the named-job dispatches at the candidate head with fresh: false, whose legs give the ordinary limits")
	flags.Var(&pair, "pair-runs", "the named-job dispatches whose legs bound the scheduled pair; may be the same runs as --pack-runs")
	base := flags.String("base", "", "the cut's start head")
	artifacts := flags.String("artifacts", "", "the directory holding each run's run.json, jobs.json and bazel-bep-* artifacts under its id")
	basePlan := flags.String("base-plan", "", "the configured-plan.json bazel-shards plan wrote at --base (written here when absent)")
	replaces := flags.String("replaces", "", `JSON {"<target the cut adds>": ["<caller>/<unit>[/<leg>]", ...]}: the work each new target replaces`)
	preHold := flags.String("pre-hold-readings", "", `JSON {"<hold>": {"p90_s": <seconds>, "runs": ["<run id>", ...], "samples": <n>}}: each start-head hold's pull-request p90 before the hold, by the hold's name (<caller>, <caller>/<job> or <caller>/<job>/<leg>), which a pre-cut target every owner of which was held carries; p90_s may be left out where the start head's hold policy carries the reading`)
	population := flags.String("population", "", "the labels the table must hold, one a line")
	previous := flags.String("previous", "", "the table this one follows, whose holds it keeps (default: .github/ci/test-times.json in --root, where the checkout holds one)")
	root := flags.String("root", defaultRoot(), "the checkout")
	out := flags.String("out", "", "where the table goes (default .github/ci/test-times.json in --root)")
	bazel := flags.String("bazel", "bazel", "the Bazel that writes the start head's plan")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || len(pack) == 0 || *base == "" || *artifacts == "" {
		fmt.Fprint(stderr, "test-times table: requires --pack-runs, --base and --artifacts\n"+usage)
		return 2
	}
	if d.resolve == nil {
		d.resolve = func(rev string) (string, error) {
			return gitOutput(*root, "rev-parse", "--verify", rev+"^{commit}")
		}
	}
	if d.show == nil {
		d.show = func(sha, path string) ([]byte, error) {
			text, err := gitOutput(*root, "show", sha+":"+path)
			return []byte(text), err
		}
	}
	if d.plan == nil {
		d.plan = func(sha string) (string, func(), error) { return writeStartPlan(*root, *bazel, sha, stderr) }
	}
	target := *out
	if target == "" {
		target = filepath.Join(*root, ".github", "ci", "test-times.json")
	} else {
		target = fromWorkingDirectory(target)
	}
	prior := fromWorkingDirectory(*previous)
	if prior == "" {
		prior = filepath.Join(*root, ".github", "ci", "test-times.json")
		if _, err := os.Stat(prior); errors.Is(err, fs.ErrNotExist) {
			prior = ""
		}
	}
	o := options{
		pack: pack, pr: pr, lintPR: lintPR, ordinary: ordinary, pair: pair,
		base: *base, artifacts: fromWorkingDirectory(*artifacts), basePlan: fromWorkingDirectory(*basePlan),
		replaces: fromWorkingDirectory(*replaces), popFile: fromWorkingDirectory(*population), previous: prior,
		preHold: fromWorkingDirectory(*preHold),
	}
	t, err := buildTable(o, d, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "test-times table:", err)
		return 1
	}
	data, err := json.MarshalIndent(t, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(target), 0o755)
	}
	if err == nil {
		err = os.WriteFile(target, append(data, '\n'), 0o644)
	}
	if err != nil {
		fmt.Fprintln(stderr, "test-times table:", err)
		return 1
	}
	report(stdout, t, target, prior)
	return 0
}

// report prints what the table holds, and where its holds came from.
func report(w io.Writer, t *table, path, prior string) {
	placed, held := map[string]int{}, 0
	for _, r := range t.Targets {
		placed[r.Placement]++
		if r.Slow {
			held++
		}
	}
	fmt.Fprintf(w, "test-times: %d targets (%d placed by pull-request samples, %d by their work before the cut), %d slow, in merge groups only; wrote %s\n",
		len(t.Targets), placed["pull_request"], placed["pre-cut"], held, path)
	if prior == "" {
		fmt.Fprintln(w, "test-times: no previous table, so every slow row is the evidence's: this is the first table")
	} else {
		fmt.Fprintf(w, "test-times: kept every slow row of %s with the evidence it was read from, and marked slow each row read above %d s on pull requests\n", prior, slowSeconds)
	}
	keys := make([]string, 0, len(t.unheld))
	for key := range t.unheld {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		u := t.unheld[key]
		fmt.Fprintf(w, "test-times: carried hold %s left unheld (%s): %s\n", u.hold, u.why, strings.Join(sortedUnique(u.targets), ", "))
	}
	for _, family := range families {
		l := t.Limits[family]
		fmt.Fprintf(w, "test-times: %s: ordinary %s, pair %s, setup %s minutes\n", family, minutes(l.OrdinaryMinutes), minutes(l.PairMinutes), minutes(l.SetupMinutes))
	}
}

func minutes(m *int) string {
	if m == nil {
		return "pending"
	}
	return strconv.Itoa(*m)
}

func buildTable(o options, d deps, warn io.Writer) (*table, error) {
	lists := []struct {
		name string
		ids  []string
	}{{"--pack-runs", o.pack}, {"--pr-runs", o.pr}, {"--lint-pr-runs", o.lintPR}, {"--ordinary-runs", o.ordinary}, {"--pair-runs", o.pair}}
	named := map[string]string{}
	for _, list := range lists {
		for _, id := range list.ids {
			if other, ok := named[id]; ok {
				// An uncached pass of the whole population can also bound the scheduled pair's
				// cached ordinary pass and uncached subset. The two measurements keep separate
				// fields even where the same runs supply both.
				if other == "--pack-runs" && list.name == "--pair-runs" {
					continue
				}
				return nil, fmt.Errorf("run %s is in %s and in %s", id, other, list.name)
			}
			named[id] = list.name
		}
	}
	sha, err := d.resolve(o.base)
	if err != nil {
		return nil, fmt.Errorf("--base %s: %w", o.base, err)
	}
	// The slow rows of the table this one follows. With none, this is the first table. Each table
	// marks slow a target read above 600 s on pull requests, and keeps each slow row it follows.
	prev, err := readPrevious(o.previous)
	if err != nil {
		return nil, err
	}
	first := prev == nil
	held := map[string]*row{}
	if prev != nil {
		for label, r := range prev.Targets {
			if r != nil && r.Slow {
				held[label] = r
			}
		}
	}

	// Packing: every target the pack runs reached, each executed there.
	pack := map[string]*packed{}
	reached := map[string]bool{}
	packHead := ""
	for _, id := range o.pack {
		r, err := readRun(o.artifacts, id, "workflow_dispatch", true, warn, nil)
		if err != nil {
			return nil, err
		}
		if packHead != "" && r.info.HeadSHA != packHead {
			return nil, fmt.Errorf("pack run %s tested %s and an earlier pack run %s: the pack runs measure one candidate head", id, r.info.HeadSHA, packHead)
		}
		packHead = r.info.HeadSHA
		for label := range r.reached {
			reached[label] = true
		}
		for label, s := range r.samples {
			p := pack[label]
			if p == nil {
				p = &packed{}
				pack[label] = p
			}
			p.seconds = max(p.seconds, s.pack)
			p.runs = append(p.runs, id)
		}
	}
	var served []string
	for label := range reached {
		if pack[label] == nil {
			served = append(served, label)
		}
	}
	if len(served) > 0 {
		return nil, fmt.Errorf("the pack runs reached %s and executed none of them: a cache served every result, so they have no packing time", sample10(served))
	}
	if o.popFile != "" {
		population, err := readLabels(o.popFile)
		if err != nil {
			return nil, err
		}
		var missing, extra []string
		for label := range population {
			if pack[label] == nil {
				missing = append(missing, label)
			}
		}
		for label := range pack {
			if !population[label] {
				extra = append(extra, label)
			}
		}
		if len(missing) > 0 {
			return nil, fmt.Errorf("the pack runs executed no result of %s, which the population holds", sample10(missing))
		}
		if len(extra) > 0 {
			return nil, fmt.Errorf("the pack runs executed %s, which the population does not hold", sample10(extra))
		}
	}
	var gone []string
	for label := range held {
		if pack[label] == nil {
			gone = append(gone, label)
		}
	}
	if len(gone) > 0 {
		return nil, fmt.Errorf("%s holds %s, which no pack run executed: a hold ends only in a change to the table, so the change that deletes a held target removes its hold", o.previous, sample10(gone))
	}

	// Placement samples: main's pull-request runs, and the cut's own for lint's check targets. A
	// p90 counts only a test leg whose job concluded success or failure and ran its current form:
	// its family's definition at the run's head equals the one at the table's head, the head the
	// pack runs measured.
	defs := &definitions{show: d.show, at: map[string]map[string]string{}}
	current := map[string]string{}
	if len(o.pr)+len(o.lintPR) > 0 {
		for _, family := range families {
			definition, err := defs.of(packHead, family)
			if err != nil {
				return nil, fmt.Errorf("the table's head %s: %w", packHead, err)
			}
			if definition == "" {
				return nil, fmt.Errorf("the table's head %s: %s holds no job %s", packHead, workflowPath, family)
			}
			current[family] = definition
		}
	}
	samples := func(ids []string) (map[string][]*sample, map[string]bool, error) {
		byLabel, heads := map[string][]*sample{}, map[string]bool{}
		for _, id := range ids {
			info, err := readRunInfo(o.artifacts, id, "pull_request")
			if err != nil {
				return nil, nil, err
			}
			keep, err := sampledLegs(o.artifacts, id, info.HeadSHA, defs, current, warn)
			if err != nil {
				return nil, nil, err
			}
			r, err := readRun(o.artifacts, id, "pull_request", false, warn, keep)
			if err != nil {
				return nil, nil, err
			}
			heads[r.info.HeadSHA] = true
			for label, s := range r.samples {
				byLabel[label] = append(byLabel[label], s)
			}
		}
		return byLabel, heads, nil
	}
	pr, _, err := samples(o.pr)
	if err != nil {
		return nil, err
	}
	lintPR, lintHeads, err := samples(o.lintPR)
	if err != nil {
		return nil, err
	}
	if len(o.lintPR) > 0 && len(lintHeads) < minLintHeads {
		return nil, fmt.Errorf("--lint-pr-runs tested %d heads; lint's check targets are placed from three runs or more at successive heads", len(lintHeads))
	}

	// The start head: each target's owners and whether pull requests ran them.
	planPath := o.basePlan
	if planPath == "" {
		path, remove, err := d.plan(sha)
		if err != nil {
			return nil, fmt.Errorf("the configured plan of the start head %s: %w", sha, err)
		}
		defer remove()
		planPath = path
	}
	head, err := readStartHead(planPath, sha, func(path string) ([]byte, error) { return d.show(sha, path) })
	if err != nil {
		return nil, err
	}
	readings, err := readPreHold(o.preHold, head.readings)
	if err != nil {
		return nil, err
	}
	replaced, err := readReplaces(o.replaces, head, pack)
	if err != nil {
		return nil, err
	}

	t := &table{
		Base:    sha,
		Runs:    tableRuns{Pack: nonNil(o.pack), PR: nonNil(o.pr), LintPR: nonNil(o.lintPR), Ordinary: nonNil(o.ordinary), Pair: nonNil(o.pair)},
		Targets: map[string]*row{},
		Limits:  map[string]*limit{},
		unheld:  map[string]*unheldHold{},
	}
	var unowned, thin []string
	for label, p := range pack {
		owners := head.owners[label]
		if works, ok := replaced[label]; ok {
			if len(owners) > 0 {
				return nil, fmt.Errorf("%s is in the start head's plan, so --replaces may not name owners for it", label)
			}
			owners = works
		}
		lint := len(owners) > 0
		for _, w := range owners {
			lint = lint && w.Caller == "lint"
		}
		taken := pr[label]
		if lint {
			taken = append(slices.Clone(taken), lintPR[label]...)
		}
		r := &row{
			PackS:      round1(p.seconds),
			PackRuns:   sortedRuns(p.runs),
			PRRuns:     []string{},
			PRHeads:    []string{},
			PRProfiles: []string{},
			Owners:     nonNil(owners),
		}
		if old := held[label]; old != nil {
			// A slow target runs on no pull request, so it gets no new sample: it stays slow with the
			// evidence it was read from, and nothing expires it. Only the change that makes the
			// target fast, with readings at or under 600 s, sets its slow to false in the table.
			r.Placement, r.PRP90S, r.PRSamples, r.Owners, r.Slow = old.Placement, old.PRP90S, old.PRSamples, nonNil(old.Owners), true
			r.PRRuns, r.PRHeads, r.PRProfiles, r.PRSince = nonNil(old.PRRuns), nonNil(old.PRHeads), nonNil(old.PRProfiles), old.PRSince
			t.Targets[label] = r
			continue
		}
		if lint && len(lintPR[label]) > 0 {
			// Placed by the cut's own runs: today's three heads, once the filters have dropped what
			// they drop.
			heads := map[string]bool{}
			for _, s := range lintPR[label] {
				heads[s.head] = true
			}
			if len(heads) < minLintHeads {
				thin = append(thin, fmt.Sprintf("%s (%d)", label, len(heads)))
			}
		}
		if len(taken) > 0 {
			walls := make([]float64, 0, len(taken))
			earliest := taken[0]
			for _, s := range taken {
				walls = append(walls, s.wall)
				r.PRRuns = append(r.PRRuns, s.run)
				r.PRHeads = append(r.PRHeads, s.head)
				r.PRProfiles = append(r.PRProfiles, s.profiles...)
				if runLess(s.run, earliest.run) {
					earliest = s
				}
			}
			// The first head of the current form the p90 read from: every sample is of it.
			r.PRSince = earliest.head
			p90 := round1(nearestRank(walls, 0.9))
			r.Placement = "pull_request"
			r.PRP90S = &p90
			r.PRSamples = len(taken)
			r.PRRuns = sortedRuns(r.PRRuns)
			r.PRHeads = sortedUnique(r.PRHeads)
			r.PRProfiles = sortedUnique(r.PRProfiles)
			r.Slow = p90 > slowSeconds
		} else {
			if len(owners) == 0 {
				unowned = append(unowned, label)
			}
			r.Placement = "pre-cut"
			allHeld := len(owners) > 0
			for _, w := range owners {
				allHeld = allHeld && w.Held
			}
			if first && allHeld {
				// Its work was held off pull requests before the cut. R4 holds a test, not the job it
				// came from, so the hold carries over only to a target whose own packing time is
				// above 600 s, and only on the pull-request p90 its holds were read at before the
				// hold, above 600 s, which the row carries as it was read, with the runs it was read
				// from. Any other target runs on pull requests.
				pre, left := carry(owners, readings)
				if pre != nil {
					r.PRP90S, r.PRRuns, r.PRSamples = pre.P90S, pre.Runs, pre.Samples
				}
				if len(left) == 0 && r.PackS <= slowSeconds {
					for _, w := range owners {
						left[w.Hold] = fmt.Sprintf("the target's own pack_s is %d s or less", slowSeconds)
					}
				}
				r.Slow = len(left) == 0
				for hold, why := range left {
					key := hold + "\x00" + why
					u := t.unheld[key]
					if u == nil {
						u = &unheldHold{hold: hold, why: why}
						t.unheld[key] = u
					}
					u.targets = append(u.targets, label)
				}
			}
		}
		t.Targets[label] = r
	}
	if len(unowned) > 0 {
		return nil, fmt.Errorf("%s have no pull-request sample and no owner at the start head; name the work each replaces in --replaces", sample10(unowned))
	}
	if len(thin) > 0 {
		return nil, fmt.Errorf("%s rest on the cut's own runs at fewer than %d heads, once the samples of jobs that neither succeeded nor failed, or that ran another definition than the table's head, are dropped", sample10(thin), minLintHeads)
	}

	ordinaryLongest, setup, err := legTimes(o.artifacts, o.ordinary)
	if err != nil {
		return nil, err
	}
	pairLongest, _, err := legTimes(o.artifacts, o.pair)
	if err != nil {
		return nil, err
	}
	for _, family := range families {
		l := &limit{}
		if seconds, ok := ordinaryLongest[family]; ok {
			l.OrdinaryMinutes = new(limitMinutes(seconds))
		}
		if seconds, ok := pairLongest[family]; ok {
			l.PairMinutes = new(limitMinutes(seconds))
		}
		if seconds, ok := setup[family]; ok {
			l.SetupMinutes = new(int(math.Ceil(seconds / 60)))
		}
		t.Limits[family] = l
	}
	return t, nil
}

// readReplaces reads --replaces: each target the cut adds, and the start head's plan entries of
// the work it replaces, each named <caller>/<unit> (every leg) or <caller>/<unit>/<leg>.
func readReplaces(path string, head *startHead, targets map[string]*packed) (map[string][]owner, error) {
	replaced := map[string][]owner{}
	if path == "" {
		return replaced, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var names map[string][]string
	if err := json.Unmarshal(data, &names); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for label, works := range names {
		if _, ok := targets[label]; !ok {
			return nil, fmt.Errorf("%s names %s, which no pack run executed", path, label)
		}
		for _, work := range works {
			parts := strings.Split(work, "/")
			if len(parts) < 2 || len(parts) > 3 {
				return nil, fmt.Errorf("%s: %s: %q is no <caller>/<unit>[/<leg>]", path, label, work)
			}
			found := false
			for _, o := range head.entries {
				if o.Caller != parts[0] || o.Unit != parts[1] || (len(parts) == 3 && strconv.Itoa(o.Leg) != parts[2]) {
					continue
				}
				found = true
				if !slices.Contains(replaced[label], o) {
					replaced[label] = append(replaced[label], o)
				}
			}
			if !found {
				return nil, fmt.Errorf("%s: %s: no entry of the start head's plan is %s", path, label, work)
			}
		}
	}
	return replaced, nil
}

// readPrevious reads the table this one follows: --previous, or the table the checkout holds. An
// empty path is no previous table, so this is the first.
func readPrevious(path string) (*table, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the previous table: %w", err)
	}
	var t table
	if err := json.Unmarshal(data, &t); err != nil {
		return nil, fmt.Errorf("the previous table %s: %w", path, err)
	}
	if t.Targets == nil {
		return nil, fmt.Errorf("the previous table %s holds no targets", path)
	}
	return &t, nil
}

// nearestRank is the nearest-rank percentile: the value at rank ceil(p*n) of the sorted values.
func nearestRank(values []float64, p float64) float64 {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	rank := int(math.Ceil(p * float64(len(sorted))))
	return sorted[max(rank, 1)-1]
}

func round1(x float64) float64 { return math.Round(x*10) / 10 }

func nonNil[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}

// sortedRuns sorts run ids as numbers, once each.
func sortedRuns(ids []string) []string {
	ids = sortedUnique(ids)
	sort.Slice(ids, func(i, j int) bool { return runLess(ids[i], ids[j]) })
	return ids
}

// runLess orders two run ids as numbers: GitHub numbers runs in the order it creates them.
func runLess(a, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

func sortedUnique(values []string) []string {
	values = slices.Clone(values)
	slices.Sort(values)
	return nonNil(slices.Compact(values))
}

// sample10 names at most ten labels, sorted, and how many more there are.
func sample10(labels []string) string {
	slices.Sort(labels)
	if len(labels) <= 10 {
		return strings.Join(labels, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(labels[:10], ", "), len(labels)-10)
}

// readLabels reads one label a line; blank lines and # comments are passed over.
func readLabels(path string) (map[string]bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	labels := map[string]bool{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" && !strings.HasPrefix(line, "#") {
			labels[line] = true
		}
	}
	return labels, scanner.Err()
}

func gitOutput(root string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// writeStartPlan writes the start head's configured plan as the scheduled run planned it: in a
// worktree of the start head, with that head's own bazel-shards and catalog. It returns the plan's
// path and what removes the worktree, its Bazel server and the plan.
func writeStartPlan(root, bazel, sha string, stderr io.Writer) (string, func(), error) {
	scratch, err := os.MkdirTemp("", "test-times-")
	if err != nil {
		return "", nil, err
	}
	tree := filepath.Join(scratch, "start-head")
	if _, err := gitOutput(root, "worktree", "add", "--detach", tree, sha); err != nil {
		os.RemoveAll(scratch)
		return "", nil, err
	}
	remove := func() {
		shutdown := exec.Command(bazel, "shutdown")
		shutdown.Dir = tree
		shutdown.Stderr = stderr
		_ = shutdown.Run()
		_, _ = gitOutput(root, "worktree", "remove", "--force", tree)
		os.RemoveAll(scratch)
	}
	event := filepath.Join(scratch, "schedule.json")
	if err := os.WriteFile(event, []byte("{\"schedule\":\"37 16 * * *\"}\n"), 0o644); err != nil {
		remove()
		return "", nil, err
	}
	out := filepath.Join(scratch, "plan", "configured-plan.json")
	cmd := exec.Command(bazel, "run", "--config=ci", "//tools/bazelci/cmd/bazel-shards", "--", "plan",
		"--configurations", ".github/ci/configurations.json", "--workflow", workflowPath,
		"--registry-mode", "head", "--base", sha, "--event-name", "schedule", "--event-path", event, "--out", out)
	cmd.Dir = tree
	cmd.Stdout = stderr
	cmd.Stderr = stderr
	// The outer `bazel run` names its own workspace and runfiles; the inner run names its own.
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "BUILD_WORKSPACE_DIRECTORY", "BUILD_WORKING_DIRECTORY", "RUNFILES_DIR", "RUNFILES_MANIFEST_FILE", "JAVA_RUNFILES", "GITHUB_RUN_ID", "GITHUB_RUN_ATTEMPT":
			continue
		}
		cmd.Env = append(cmd.Env, entry)
	}
	cmd.Env = append(cmd.Env, "GITHUB_RUN_ID=1", "GITHUB_RUN_ATTEMPT=1")
	if err := cmd.Run(); err != nil {
		remove()
		return "", nil, fmt.Errorf("bazel-shards plan at %s: %w", sha, err)
	}
	return out, remove, nil
}

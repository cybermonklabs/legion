package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
)

// cshapedSplit is how one check's live kinds run as Jobs at once: each part one Job, each run kind
// whole in exactly one part, so every set's pairs stay on one node, and the record's sets with the
// counts stored, its fill, its sweep and its controls in the one part marked stored. The control
// and the calibration split the same way and ignore the mark.
type cshapedSplit struct {
	Parts []cshapedSplitPart `json:"parts"`
}

type cshapedSplitPart struct {
	Name   string   `json:"name"`
	Kinds  []string `json:"kinds"`
	Stored bool     `json:"stored,omitempty"`
}

var cshapedSplitRoles = []string{"record", "control", "calibration"}

func (s cshapedSplit) check() error {
	if len(s.Parts) == 0 {
		return errors.New("the split names no part")
	}
	var names, kinds []string
	stored := 0
	for _, p := range s.Parts {
		if p.Name == "" || strings.ContainsAny(p.Name, " \t\n/") {
			return fmt.Errorf("part name %q is empty or holds a blank or a slash", p.Name)
		}
		if slices.Contains(names, p.Name) {
			return fmt.Errorf("part %s is named twice", p.Name)
		}
		names = append(names, p.Name)
		if err := cshapedDistinctIn("kind of part "+p.Name, p.Kinds, cshapedRunKinds); err != nil {
			return err
		}
		for _, k := range p.Kinds {
			if slices.Contains(kinds, k) {
				return fmt.Errorf("kind %s is in two parts", k)
			}
		}
		kinds = append(kinds, p.Kinds...)
		if p.Stored {
			stored++
		}
	}
	for _, k := range cshapedRunKinds {
		if !slices.Contains(kinds, k) {
			return fmt.Errorf("kind %s is in no part", k)
		}
	}
	if stored != 1 {
		return fmt.Errorf("%d parts hold the record's sets with the counts stored, want one", stored)
	}
	return nil
}

func (s cshapedSplit) part(name string) (cshapedSplitPart, error) {
	for _, p := range s.Parts {
		if p.Name == name {
			return p, nil
		}
	}
	return cshapedSplitPart{}, fmt.Errorf("the split has no part %q", name)
}

func cshapedReadSplit(path string) (cshapedSplit, error) {
	var s cshapedSplit
	if err := cshapedReadJSON(path, &s); err != nil {
		return s, err
	}
	if err := s.check(); err != nil {
		return s, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

// cshapedSplitPlan is one part's plan: the whole check's plan drawn for the part's kinds alone. Each
// kind draws from a stream of its own (cshapedStream), so the part's starts, pairs and minutes are
// the whole plan's of those kinds, and m stays the whole check's.
func cshapedSplitPlan(seed uint64, role string, issues, forms []string, split cshapedSplit, part string, dry bool, delays *cshapedDelayFile, commentPerStart string) (cshapedPlan, error) {
	if !slices.Contains(cshapedSplitRoles, role) {
		return cshapedPlan{}, fmt.Errorf("role %s does not split; the record, the second control and the calibration do", role)
	}
	if err := split.check(); err != nil {
		return cshapedPlan{}, err
	}
	p, err := split.part(part)
	if err != nil {
		return cshapedPlan{}, err
	}
	plan, err := cshapedMakePlan(seed, role, issues, forms, p.Kinds, dry, delays, commentPerStart)
	if err != nil {
		return cshapedPlan{}, err
	}
	plan.Split, plan.Part = &split, part
	return plan, nil
}

// cshapedSplitJob is one part's Job as its evidence holds it.
type cshapedSplitJob struct {
	Dir    string
	Plan   cshapedPlan
	Starts []cshapedStartRecord
	Reads  []cshapedRead
}

// cshapedSameCheck is nil where two parts' plans are of one check: one seed, role, issues, forms,
// comment kind, sizes, layout, delay table and split.
func cshapedSameCheck(a, b cshapedPlan) error {
	for _, c := range []struct {
		what string
		x, y any
	}{
		{"seed", a.Seed, b.Seed},
		{"role", a.Role, b.Role},
		{"issues", a.Issues, b.Issues},
		{"forms", a.Forms, b.Forms},
		{"comment per start", a.CommentPerStart, b.CommentPerStart},
		{"dry run", a.DryRun, b.DryRun},
		{"sizes", a.Sizes, b.Sizes},
		{"alternate slots", a.AlternateSlots, b.AlternateSlots},
		{"delays", a.Delays, b.Delays},
		{"max passing", a.MaxPassing, b.MaxPassing},
		{"delays source", a.DelaysSource, b.DelaysSource},
		{"split", a.Split, b.Split},
	} {
		if !reflect.DeepEqual(c.x, c.y) {
			return fmt.Errorf("the %s differ: %v and %v", c.what, c.x, c.y)
		}
	}
	return nil
}

// cshapedJudgeSplit judges one check run as the Jobs of a split: every part's Job judged on its own
// sets, at the family limit 0.05/m with m every set of the check, not the Job's own; the second
// control's passing sets counted over the whole check. A part with no Job, or two, leaves the check
// no result.
func cshapedJudgeSplit(jobs []cshapedSplitJob) (cshapedJudgement, error) {
	if len(jobs) == 0 {
		return cshapedJudgement{}, errors.New("no Job given")
	}
	ref := jobs[0].Plan
	if ref.Split == nil || ref.Part == "" {
		return cshapedJudgement{}, fmt.Errorf("%s: its plan is no part of a split", jobs[0].Dir)
	}
	split := *ref.Split
	if err := split.check(); err != nil {
		return cshapedJudgement{}, err
	}
	byPart := map[string]int{}
	for i, job := range jobs {
		if job.Plan.AttributionBlocks != 0 {
			return cshapedJudgement{}, fmt.Errorf("%s: the attribution Job is judged by its own rule", job.Dir)
		}
		if err := cshapedSameCheck(ref, job.Plan); err != nil {
			return cshapedJudgement{}, fmt.Errorf("%s and %s are not one check: %w", jobs[0].Dir, job.Dir, err)
		}
		part, err := split.part(job.Plan.Part)
		if err != nil {
			return cshapedJudgement{}, fmt.Errorf("%s: %w", job.Dir, err)
		}
		if !slices.Equal(job.Plan.Kinds, part.Kinds) {
			return cshapedJudgement{}, fmt.Errorf("%s: part %s ran kinds %v, and the split gives it %v", job.Dir, part.Name, job.Plan.Kinds, part.Kinds)
		}
		if prev, ok := byPart[part.Name]; ok {
			return cshapedJudgement{}, fmt.Errorf("part %s has two Jobs, %s and %s", part.Name, jobs[prev].Dir, job.Dir)
		}
		byPart[part.Name] = i
	}
	for _, part := range split.Parts {
		if _, ok := byPart[part.Name]; !ok {
			return cshapedJudgement{}, fmt.Errorf("part %s (kinds %s) has no Job, so the check has no result", part.Name, strings.Join(part.Kinds, " "))
		}
	}
	m := len(cshapedSetKinds) * len(ref.Issues) * len(ref.Forms)
	alpha := cshapedFamilyAlpha / float64(m)
	j := cshapedJudgement{Role: ref.Role, M: m, Alpha: alpha, MaxPassing: ref.MaxPassing, DryRun: ref.DryRun}
	judged := map[cshapedSetKey]string{}
	rerun := map[string]bool{}
	for _, part := range split.Parts {
		job := jobs[byPart[part.Name]]
		if job.Plan.M != m {
			return cshapedJudgement{}, fmt.Errorf("%s: its plan holds m = %d, and the check %d", job.Dir, job.Plan.M, m)
		}
		plan := job.Plan
		plan.M, plan.Alpha = m, alpha
		pj := cshapedJudge(plan, job.Starts, job.Reads)
		for _, s := range pj.Sets {
			key := cshapedSetKey{s.Kind, s.Issue, s.Form}
			if other, ok := judged[key]; ok {
				return cshapedJudgement{}, fmt.Errorf("set %s is judged in parts %s and %s", key, other, part.Name)
			}
			judged[key] = part.Name
		}
		j.Sets = append(j.Sets, pj.Sets...)
		j.Passing += pj.Passing
		j.Non200 = append(j.Non200, pj.Non200...)
		j.Unlogged = append(j.Unlogged, pj.Unlogged...)
		j.NoSource = append(j.NoSource, pj.NoSource...)
		j.NotQnull = append(j.NotQnull, pj.NotQnull...)
		j.NotLive = append(j.NotLive, pj.NotLive...)
		j.Over200 = append(j.Over200, pj.Over200...)
		j.Architect = append(j.Architect, pj.Architect...)
		j.CommentCounts = append(j.CommentCounts, pj.CommentCounts...)
		j.TracesFailed = j.TracesFailed || pj.TracesFailed
		for _, k := range pj.RerunKinds {
			rerun[k] = true
		}
		j.Parts = append(j.Parts, cshapedJudgedPart{Name: part.Name, Kinds: part.Kinds, Job: job.Dir, Sets: len(pj.Sets)})
	}
	if len(judged) != m {
		return cshapedJudgement{}, fmt.Errorf("the parts judge %d sets of the check's %d", len(judged), m)
	}
	for _, kind := range cshapedRunKinds {
		if rerun[kind] {
			j.RerunKinds = append(j.RerunKinds, kind)
		}
	}
	if ref.Role == "control" {
		ok := j.Passing <= ref.MaxPassing
		j.ControlOK = &ok
		if !ok {
			j.Architect = append(j.Architect, fmt.Sprintf("the second control: %d judged sets pass it, more than %d", j.Passing, ref.MaxPassing))
		}
	}
	return j, nil
}

// cshapedJudgedPart names the Job that judged a part's sets.
type cshapedJudgedPart struct {
	Name  string   `json:"name"`
	Kinds []string `json:"kinds"`
	Job   string   `json:"job"`
	Sets  int      `json:"sets"`
}

type cshapedDirs []string

func (d *cshapedDirs) String() string     { return strings.Join(*d, ",") }
func (d *cshapedDirs) Set(v string) error { *d = append(*d, v); return nil }

func runCshapedJudgeSplit(args []string) error {
	fs := flag.NewFlagSet("cshaped-judge-split", flag.ExitOnError)
	var dirs cshapedDirs
	fs.Var(&dirs, "job", "one part's Job: a directory holding its plan.json, live-starts.jsonl and live-reads.jsonl (repeat for each part)")
	out := fs.String("out", "", "where the judgement is written as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if len(dirs) == 0 {
		return errors.New("-job is required, once for each part")
	}
	jobs := make([]cshapedSplitJob, 0, len(dirs))
	for _, dir := range dirs {
		job := cshapedSplitJob{Dir: dir}
		if err := cshapedReadJSON(filepath.Join(dir, "plan.json"), &job.Plan); err != nil {
			return err
		}
		// A Job that ended before its first start wrote no records; its sets are judged unfinished.
		var err error
		if job.Starts, err = cshapedReadJSONLines[cshapedStartRecord](filepath.Join(dir, "live-starts.jsonl")); err != nil {
			return err
		}
		if job.Reads, err = cshapedReadJSONLines[cshapedRead](filepath.Join(dir, "live-reads.jsonl")); err != nil {
			return err
		}
		jobs = append(jobs, job)
	}
	j, err := cshapedJudgeSplit(jobs)
	if err != nil {
		fmt.Printf("LIVE-SPLIT-NO-RESULT %v\n", err)
		return err
	}
	for _, p := range j.Parts {
		fmt.Printf("LIVE-SPLIT part=%s kinds=%s sets=%d job=%s\n", p.Name, strings.Join(p.Kinds, ","), p.Sets, p.Job)
	}
	j.print(os.Stdout)
	if *out != "" {
		data, err := json.MarshalIndent(j, "", " ")
		if err != nil {
			return err
		}
		return os.WriteFile(*out, append(data, '\n'), 0o644)
	}
	return nil
}

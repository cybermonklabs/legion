package envoyload

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"time"
)

//go:embed runs/*.yaml runs/controls/*.yaml
var committedRunFiles embed.FS

//go:embed controls/*.patch
var committedPatches embed.FS

const memoryRunFile = "runs/h-v-memory.yaml"

var committedRunPattern = regexp.MustCompile(`(?:^|/)(runs/(?:controls/)?[A-Za-z0-9][-A-Za-z0-9_.]*\.yaml)$`)

type committedRun struct {
	file string
	run  *EffectiveRun
	meta RunMeta
}

func (o JudgeOptions) runFiles() fs.FS {
	if o.RunFiles != nil {
		return o.RunFiles
	}
	return committedRunFiles
}

func statedRun(files fs.FS, stated RunMeta, harnessCommit string) (committedRun, error) {
	named := committedRunPattern.FindStringSubmatch(stated.File)
	if named == nil {
		return committedRun{}, fmt.Errorf("the record names the run file %q, which is no committed run file (runs/<name>.yaml or runs/controls/<name>.yaml)", stated.File)
	}
	data, err := fs.ReadFile(files, named[1])
	if err != nil {
		return committedRun{}, fmt.Errorf("the record names the run file %s, which this build of the judge does not hold: %w", named[1], err)
	}
	refuse := func(err error) (committedRun, error) {
		return committedRun{}, fmt.Errorf("the committed run file %s: %w", named[1], err)
	}
	var effective struct {
		ResultsFolder string `json:"results_folder"`
		Builds        []struct {
			Program string `json:"program"`
			Commit  string `json:"commit"`
		} `json:"builds"`
	}
	raw, err := json.Marshal(stated.Effective)
	if err == nil {
		err = json.Unmarshal(raw, &effective)
	}
	if err != nil {
		return committedRun{}, fmt.Errorf("the record's effective run does not read: %w", err)
	}
	recorded := func(program string) (string, error) {
		for _, b := range effective.Builds {
			if b.Program == program {
				return b.Commit, nil
			}
		}
		return "", errors.New("the record's effective run has no such build")
	}
	rendered, err := resolveBuildCommits(data, harnessCommit, recorded, recorded)
	if err != nil {
		return refuse(err)
	}
	file, err := ParseRunFile(rendered)
	if err != nil {
		return refuse(err)
	}
	file.Harness.Commit, file.ResultsFolder = harnessCommit, effective.ResultsFolder
	scheduled := make([][]PhaseEvent, len(file.Phases))
	kinds := RegisteredEventMakers()
	for i := range file.Phases {
		scheduled[i] = file.Phases[i].Events
		file.Phases[i].Events = slices.DeleteFunc(slices.Clone(scheduled[i]), func(e PhaseEvent) bool { return kinds[e.Event] == "" })
	}
	run, err := ValidateRunFile(file, stated.ObserversOverride)
	if err != nil {
		return refuse(err)
	}
	for i := range run.Run.Phases {
		run.Run.Phases[i].Events = scheduled[i]
	}
	meta, err := run.Meta(stated.File, rendered)
	if err != nil {
		return refuse(err)
	}
	return committedRun{file: named[1], run: run, meta: meta.normalized()}, nil
}

func (c committedRun) differences(stated RunMeta) ([]string, error) {
	plain := func(meta RunMeta) (any, error) {
		meta = meta.normalized()
		meta.FileSHA256 = ""
		data, err := json.Marshal(meta)
		if err != nil {
			return nil, err
		}
		var value any
		return value, json.Unmarshal(data, &value)
	}
	want, err := plain(c.meta)
	if err != nil {
		return nil, err
	}
	got, err := plain(stated)
	if err != nil {
		return nil, err
	}
	var differences issueList
	compareJSON("run", got, want, &differences)
	return differences, nil
}

func compareJSON(path string, got, want any, differences *issueList) {
	switch want := want.(type) {
	case map[string]any:
		if got, ok := got.(map[string]any); ok {
			names := maps.Clone(want)
			maps.Copy(names, got)
			for _, name := range slices.Sorted(maps.Keys(names)) {
				compareJSON(path+"."+name, got[name], want[name], differences)
			}
			return
		}
	case []any:
		if got, ok := got.([]any); ok {
			if len(got) != len(want) {
				differences.addf("%s has %d entries, not %d", path, len(got), len(want))
			}
			for i := range min(len(got), len(want)) {
				compareJSON(path+"["+strconv.Itoa(i)+"]", got[i], want[i], differences)
			}
			return
		}
	default:
		if got == want {
			return
		}
	}
	said, _ := json.Marshal(got)
	stated, _ := json.Marshal(want)
	if !bytes.Equal(said, stated) {
		differences.addf("%s is %s, not %s", path, clipMessage(said), clipMessage(stated))
	}
}

type owedStep struct {
	phase          RunPhase
	profile        ResolvedProfile
	index          int
	scale          string
	factor         float64
	ramp, duration time.Duration
}

func (s owedStep) name() string { return stepKey(s.phase.Name, s.index) }

func owedSteps(run *EffectiveRun) []owedStep {
	var owed []owedStep
	for i, phase := range run.Phases {
		file := run.Run.Phases[i]
		if len(file.Steps) == 0 {
			factor, err := strconv.ParseFloat(file.Scale, 64)
			if err != nil {
				factor = 1
			}
			owed = append(owed, owedStep{phase: file, profile: phase.Profiles[0], scale: file.Scale, factor: factor, ramp: phase.Ramp, duration: phase.Duration})
			continue
		}
		for index, factor := range file.Steps {
			owed = append(owed, owedStep{phase: file, profile: phase.Profiles[index], index: index, scale: strconv.FormatFloat(factor, 'g', -1, 64), factor: factor, ramp: phase.Ramp, duration: phase.StepDuration})
		}
	}
	return owed
}

func startedGenerations(run *EffectiveRun) (instances []string, programOf map[string]string) {
	programOf = map[string]string{}
	add := func(program, instance string) {
		if _, found := programOf[instance]; !found {
			instances, programOf[instance] = append(instances, instance), program
		}
	}
	for _, p := range run.Run.Programs {
		if len(p.Generations) == 0 || p.Program == programDispatch && !run.Dispatch {
			continue
		}
		add(p.Program, p.Generations[0].InstanceID)
	}
	for _, phase := range run.Phases {
		for _, e := range phase.Events {
			if next := eventString(e.Params, "new_instance_id"); e.Name == "rolling_restart" && next != "" {
				add(programListener, next)
			}
		}
	}
	return instances, programOf
}

func clusterAccounts(run *EffectiveRun) []string {
	return AuthClusterSpec{IncludeNOJS: run.Run.Audit != nil && run.Run.Audit.NoJS}.Accounts()
}

func (in *JudgeInput) memoryRun() (*EffectiveRun, error) {
	data, err := fs.ReadFile(in.RunFiles, memoryRunFile)
	if err != nil {
		return nil, err
	}
	rendered, err := resolveBuildCommits(data, in.Record.Harness.Commit, nil, nil)
	if err != nil {
		return nil, err
	}
	file, err := ParseRunFile(rendered)
	if err != nil {
		return nil, err
	}
	return ValidateRunFile(file, nil)
}

func (in *JudgeInput) memoryScheduleIssues() []string {
	var issues issueList
	memory, err := in.memoryRun()
	if err != nil {
		issues.addf("the run file of h-v-memory, whose schedule this run repeats, does not read: %v", err)
		return issues
	}
	run, repeated := in.Run.Run, memory.Run
	for _, part := range []struct {
		name          string
		run, repeated any
	}{
		{"seed", run.Seed, repeated.Seed},
		{"builds", run.Builds, repeated.Builds},
		{"programs", run.Programs, repeated.Programs},
		{"session_assignment", run.Sessions, repeated.Sessions},
		{"nats.memory", run.NATS.Memory, repeated.NATS.Memory},
	} {
		if !reflect.DeepEqual(part.run, part.repeated) {
			issues.addf("the run's %s is %+v, and that of %s is %+v", part.name, part.run, memoryRunFile, part.repeated)
		}
	}
	steps := owedSteps(memory)
	for _, s := range owedSteps(in.Run) {
		if !slices.ContainsFunc(steps, func(m owedStep) bool {
			return m.phase.Profile == s.phase.Profile && maps.Equal(m.phase.Axes, s.phase.Axes) && m.scale == s.scale && m.ramp == s.ramp && m.duration == s.duration
		}) {
			issues.addf("step %s runs %s at %s times for %v after a ramp of %v, which is no step of %s", s.name(), s.phase.Profile, s.scale, s.duration, s.ramp, memoryRunFile)
		}
	}
	return issues
}

const scheduledLengthSlack = time.Second

func (v *judgeView) phaseIssues() []string {
	var issues issueList
	owed := owedSteps(v.run)
	if len(v.phases) != len(owed) {
		issues.addf("the record holds %d phase(s) and steps, and its run file states %d", len(v.phases), len(owed))
	}
	for i, p := range v.phases[:min(len(v.phases), len(owed))] {
		want := owed[i]
		if p.Name != want.phase.Name || p.Step == nil || *p.Step != want.index {
			issues.addf("the record's phase %d is %s, and its run file's is %s", i, p.Name, want.name())
			continue
		}
		at, profile := want.name(), p.Profile
		if profile.Version != want.phase.Profile || profile.Seed != v.run.Run.Seed {
			issues.addf("phase %s ran profile version %q with seed %d, not %q with seed %d as its run file states", at, profile.Version, profile.Seed, want.phase.Profile, v.run.Run.Seed)
		}
		if deref(profile.Scale) != want.scale || !slices.Equal(profile.Steps, want.phase.Steps) || !maps.Equal(profile.Axes, want.phase.Axes) {
			issues.addf("phase %s ran at scale %q of the steps %v with the axes %v, not at %q of %v with %v as its run file states",
				at, deref(profile.Scale), profile.Steps, profile.Axes, want.scale, want.phase.Steps, want.phase.Axes)
		}
		if ramp := p.RampEndAt.Sub(p.StartedAt); ramp != want.ramp {
			issues.addf("phase %s ramped for %v, not the %v its run file states", at, ramp, want.ramp)
		}
		if length := p.EndedAt.Sub(p.RampEndAt); length < want.duration || length > want.duration+scheduledLengthSlack {
			issues.addf("phase %s ran for %v, not the %v its run file states", at, length, want.duration)
		}
	}
	return issues
}

func (v *judgeView) profileRunIssues() []string {
	issues := issueList(v.phaseIssues())
	owed := owedSteps(v.run)
	for i, p := range v.phases {
		if issue := p.loadIssue(); issue != "" {
			issues.addf("phase %s at %s times %s", p.Name, deref(p.Profile.Scale), issue)
		}
		if i < len(owed) {
			issues = slices.Concat(issues, owed[i].statedIssues(p), owed[i].loadIssues(p))
		}
	}
	return issues
}

func (v *judgeView) stepIssues() []string {
	var issues issueList
	owed := owedSteps(v.run)
	if len(v.steps) != len(owed) {
		issues.addf("the record holds the reads of %d step(s), and its run file states %d", len(v.steps), len(owed))
	}
	for i, s := range v.steps[:min(len(v.steps), len(owed))] {
		if want := owed[i]; s.Phase != want.phase.Name || s.Index != want.index || s.LoadFactor != want.factor {
			issues.addf("the record's step %d is %s, and its run file's is %s (%vx)", i, stepName(s), want.name(), want.factor)
		}
	}
	return issues
}

func (v *judgeView) serverIssues(what string, listed []string) []string {
	var issues issueList
	count := map[string]int{}
	for _, name := range listed {
		count[name]++
		if !slices.Contains(jobServers, name) {
			issues.addf("%s names server %q, which is none of the run's %v", what, name, jobServers)
		}
	}
	for _, name := range jobServers {
		if count[name] != 1 {
			issues.addf("%s holds server %s %d times, not once", what, name, count[name])
		}
	}
	return issues
}

func (v *judgeView) stepServerIssues(s StepRecord) []string {
	names := make([]string, 0, len(s.Servers))
	for _, server := range s.Servers {
		names = append(names, server.Server)
	}
	return v.serverIssues(stepName(s), names)
}

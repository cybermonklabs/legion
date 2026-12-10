package cijobs

import (
	"bytes"
	"errors"
	"maps"
	"slices"
	"time"
)

// replayCheckpoint is a paused stream pass's replay, after an answer: the cursor, the repository
// and phase it stands in with the evidence it holds there, and each repository's stream state.
// Count tallies are not in it: the stream's lines depend on none that crosses an answer boundary.
type replayCheckpoint struct {
	Derived    State                  `json:"derived"`
	At         replayFrom             `json:"at"`
	Repo       int                    `json:"repo"`
	Phase      string                 `json:"phase"`
	Run        int64                  `json:"run"`
	Evidence   *evidenceCheckpoint    `json:"evidence,omitempty"`
	Repository []int                  `json:"repository_bytes"`
	Parts      []Part                 `json:"parts"`
	Problems   []string               `json:"problems,omitempty"`
	Streams    []repoStreamCheckpoint `json:"streams"`
}

type repoStreamCheckpoint struct {
	RunList    *EncoderRepository `json:"run_list,omitempty"`
	Actions    map[string]float64 `json:"actions,omitempty"`
	ChecksDone bool               `json:"checks_done,omitempty"`
}

// The evidence of the repository and phase a pause falls in. Record bytes stay compressed as the
// pass keeps them (raw_flate), so a checkpoint never holds a plain record; JSON carries them
// exactly, so a resumed line holds the bytes its answer held.
type evidenceCheckpoint struct {
	Name         string                   `json:"name"`
	Repository   int                      `json:"repository_bytes"`
	Runs         []runCheckpoint          `json:"runs"`
	EnvIDs       map[string]int64         `json:"env_ids"`
	Deployments  []deploymentCheckpoint   `json:"deployments"`
	Statuses     []statusCheckpoint       `json:"statuses"`
	Checks       []checkCheckpoint        `json:"checks"`
	Source       InputSource              `json:"source"`
	Inputs       []InputSource            `json:"inputs"`
	EnvSources   []InputSource            `json:"env_sources"`
	JoinSources  []InputSource            `json:"join_sources"`
	Enumerations map[string][]InputSource `json:"enumerations"`
}

type runCheckpoint struct {
	ID        int64                `json:"id"`
	Attempt   int                  `json:"attempt"`
	Created   time.Time            `json:"created"`
	Started   time.Time            `json:"started"`
	Updated   time.Time            `json:"updated"`
	Status    string               `json:"status"`
	Size      int                  `json:"size"`
	Jobs      []jobCheckpoint      `json:"jobs"`
	Attempts  []attemptCheckpoint  `json:"attempts"`
	Approvals []approvalCheckpoint `json:"approvals"`
	Source    InputSource          `json:"source"`
	Raw       keptRecord           `json:"raw_flate,omitempty"`
}

type jobCheckpoint struct {
	ID           int64       `json:"id"`
	Created      time.Time   `json:"created"`
	Started      time.Time   `json:"started"`
	Completed    time.Time   `json:"completed"`
	Conclusion   string      `json:"conclusion"`
	WithSteps    int         `json:"with_steps"`
	WithoutSteps int         `json:"without_steps"`
	Source       InputSource `json:"source"`
	CheckRun     int64       `json:"check_run"`
	Raw          keptRecord  `json:"raw_flate,omitempty"`
}

type attemptCheckpoint struct {
	Number  int         `json:"number"`
	Started time.Time   `json:"started"`
	Updated time.Time   `json:"updated"`
	Status  string      `json:"status"`
	Size    int         `json:"size"`
	Source  InputSource `json:"source"`
	Raw     keptRecord  `json:"raw_flate,omitempty"`
}

type approvalCheckpoint struct {
	Names  []string    `json:"names"`
	IDs    []int64     `json:"ids"`
	Source InputSource `json:"source"`
}

type deploymentCheckpoint struct {
	ID          int64       `json:"id"`
	Environment string      `json:"environment"`
	Created     time.Time   `json:"created"`
	Source      InputSource `json:"source"`
}

type statusCheckpoint struct {
	Deployment int64       `json:"deployment"`
	URLs       [2]string   `json:"urls"`
	Source     InputSource `json:"source"`
}

type checkCheckpoint struct {
	ID        int64       `json:"id"`
	App       string      `json:"app"`
	Started   time.Time   `json:"started"`
	Completed time.Time   `json:"completed"`
	Size      int         `json:"size"`
	Source    InputSource `json:"source"`
	Raw       keptRecord  `json:"raw_flate,omitempty"`
}

func (r *replayer) checkpoint(streams []*repoStream) (*replayCheckpoint, error) {
	cp := &replayCheckpoint{Derived: r.ev.derived, At: r.at, Repo: r.repo, Phase: r.phase, Run: r.run, Repository: slices.Clone(r.ev.repository), Parts: slices.Clone(r.ev.parts), Problems: slices.Clone(r.ev.problems)}
	for _, h := range streams {
		if len(h.reps) != 0 {
			return nil, errors.New("a pause fell inside a repository's check finish")
		}
		cp.Streams = append(cp.Streams, repoStreamCheckpoint{RunList: h.runList, Actions: maps.Clone(h.actions), ChecksDone: h.checksDone})
	}
	if e := r.evidence; e != nil {
		c := &evidenceCheckpoint{Name: e.name, Repository: e.repository, EnvIDs: e.envIDs, Source: e.source, Inputs: e.inputs, EnvSources: e.envSources, JoinSources: e.joinSources, Enumerations: e.enumerations}
		for _, id := range slices.Sorted(maps.Keys(e.runs)) {
			run := e.runs[id]
			rc := runCheckpoint{ID: id, Attempt: run.attempt, Created: run.created, Started: run.started, Updated: run.updated, Status: run.status, Size: run.size, Source: run.source, Raw: run.raw}
			for _, jid := range slices.Sorted(maps.Keys(run.jobs)) {
				j := run.jobs[jid]
				rc.Jobs = append(rc.Jobs, jobCheckpoint{ID: jid, Created: j.created, Started: j.started, Completed: j.completed, Conclusion: j.conclusion, WithSteps: j.sizes.withSteps, WithoutSteps: j.sizes.withoutSteps, Source: j.source, CheckRun: j.checkRun, Raw: j.raw})
			}
			for _, n := range slices.Sorted(maps.Keys(run.attempts)) {
				a := run.attempts[n]
				rc.Attempts = append(rc.Attempts, attemptCheckpoint{Number: n, Started: a.started, Updated: a.updated, Status: a.status, Size: a.size, Source: a.source, Raw: a.raw})
			}
			for _, a := range run.approvals {
				rc.Approvals = append(rc.Approvals, approvalCheckpoint{Names: a.names, IDs: a.ids, Source: a.source})
			}
			c.Runs = append(c.Runs, rc)
		}
		for _, id := range slices.Sorted(maps.Keys(e.deployments)) {
			d := e.deployments[id]
			c.Deployments = append(c.Deployments, deploymentCheckpoint{ID: id, Environment: d.environment, Created: d.created, Source: d.source})
		}
		for _, s := range e.statuses {
			c.Statuses = append(c.Statuses, statusCheckpoint{Deployment: s.deployment, URLs: s.urls, Source: s.source})
		}
		for _, id := range slices.Sorted(maps.Keys(e.checks)) {
			k := e.checks[id]
			c.Checks = append(c.Checks, checkCheckpoint{ID: id, App: k.app, Started: k.started, Completed: k.completed, Size: k.size, Source: k.source, Raw: k.raw})
		}
		cp.Evidence = c
	}
	return cp, nil
}

// restoreReplayer continues a paused replay of saved, the state the checkpoint was made from.
func restoreReplayer(cp *replayCheckpoint, saved State, w ReadingWindow) (*replayer, error) {
	n := len(saved.Repositories)
	if len(cp.Derived.Repositories) != n || len(cp.Repository) != n || len(cp.Streams) != n || cp.Derived.Installation != saved.Installation {
		return nil, errors.New("the stream progress was made from another collection state")
	}
	ev := &installationEvidence{saved: saved, derived: cp.Derived, repository: cp.Repository, parts: cp.Parts, problems: cp.Problems}
	for range saved.Repositories {
		ev.repos = append(ev.repos, newRepoCounts())
	}
	r := &replayer{w: w, ev: ev, subjects: subjectSet{}, repo: cp.Repo, phase: cp.Phase, run: cp.Run, at: cp.At}
	if c := cp.Evidence; c != nil {
		e := newRepoEvidence(c.Name)
		e.repository, e.source, e.inputs, e.envSources, e.joinSources = c.Repository, c.Source, c.Inputs, c.EnvSources, c.JoinSources
		if c.EnvIDs != nil {
			e.envIDs = c.EnvIDs
		}
		if c.Enumerations != nil {
			e.enumerations = c.Enumerations
		}
		for _, rc := range c.Runs {
			run := &runEvidence{attempt: rc.Attempt, created: rc.Created, started: rc.Started, updated: rc.Updated, status: rc.Status, size: rc.Size, jobs: map[int64]jobEvidence{}, attempts: map[int]attemptEvidence{}, source: rc.Source, raw: rc.Raw}
			for _, j := range rc.Jobs {
				run.jobs[j.ID] = jobEvidence{created: j.Created, started: j.Started, completed: j.Completed, conclusion: j.Conclusion, sizes: recordSizes{withSteps: j.WithSteps, withoutSteps: j.WithoutSteps}, source: j.Source, checkRun: j.CheckRun, raw: j.Raw}
			}
			for _, a := range rc.Attempts {
				run.attempts[a.Number] = attemptEvidence{started: a.Started, updated: a.Updated, status: a.Status, size: a.Size, source: a.Source, raw: a.Raw}
			}
			for _, a := range rc.Approvals {
				run.approvals = append(run.approvals, approvalEntry{names: a.Names, ids: a.IDs, source: a.Source})
			}
			e.runs[rc.ID] = run
		}
		for _, d := range c.Deployments {
			e.deployments[d.ID] = deploymentEvidence{environment: d.Environment, created: d.Created, source: d.Source}
		}
		for _, s := range c.Statuses {
			e.statuses = append(e.statuses, statusEvidence{deployment: s.Deployment, urls: s.URLs, source: s.Source})
		}
		for _, k := range c.Checks {
			e.checks[k.ID] = checkEvidence{app: k.App, started: k.Started, completed: k.Completed, size: k.Size, source: k.Source, raw: k.Raw}
		}
		r.evidence = e
	}
	return r, nil
}

func (h *repoStream) restore(cp repoStreamCheckpoint) {
	if cp.RunList != nil {
		identity := *cp.RunList
		identity.ID = bytes.Clone(identity.ID)
		h.runList = &identity
	}
	for axis, n := range cp.Actions {
		h.actions[axis] = n
	}
	h.checksDone = cp.ChecksDone
}

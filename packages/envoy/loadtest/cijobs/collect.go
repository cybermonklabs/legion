package cijobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

var installationID = regexp.MustCompile(`^[0-9]+$`)

func LoadState(path string) (State, error) {
	var s State
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	return s, err
}
func (e *Engine) clock() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}
func (e *Engine) saveState(o Options, s *State) error {
	path := filepath.Join(o.Dir, s.fileName())
	if e.Save != nil {
		return e.Save(path, s)
	}
	return atomicJSON(path, s)
}
func readPopulation(dir string) (Population, error) {
	var p Population
	b, err := os.ReadFile(filepath.Join(dir, "population.json"))
	if err == nil {
		err = json.Unmarshal(b, &p)
	}
	return p, err
}
func findInstallation(p *Population, id string) (*Installation, error) {
	for i := range p.Installations {
		if p.Installations[i].ID == id {
			return &p.Installations[i], nil
		}
	}
	return nil, fmt.Errorf("installation %s is absent from population.json", id)
}
func window(end time.Time) (time.Time, time.Time, error) {
	if end.IsZero() || !end.Equal(end.UTC().Truncate(24*time.Hour)) {
		return time.Time{}, time.Time{}, errors.New("-window-end must be an RFC3339 UTC midnight")
	}
	start := end.UTC().AddDate(0, 0, -7)
	return start, start.AddDate(0, 0, -65), nil
}

// rereadWindow is one UTC day, discovered from 65 days before it, as the seven-day window is.
func rereadWindow(day time.Time) (time.Time, time.Time, time.Time, error) {
	if day.IsZero() || !day.Equal(day.UTC().Truncate(24*time.Hour)) {
		return time.Time{}, time.Time{}, time.Time{}, errors.New("-day must be a UTC date")
	}
	start := day.UTC()
	return start, start.AddDate(0, 0, 1), start.AddDate(0, 0, -65), nil
}
func (o Options) stateFile() string {
	if o.Reread != nil {
		return RereadStateName(o.Installation)
	}
	return StateName(o.Installation)
}
func (e *Engine) loadCollection(o Options) (State, error) {
	path := filepath.Join(o.Dir, o.stateFile())
	s, err := LoadState(path)
	if errors.Is(err, os.ErrNotExist) {
		p, err := readPopulation(o.Dir)
		if err != nil {
			return s, err
		}
		installation, err := findInstallation(&p, o.Installation)
		if err != nil {
			return s, err
		}
		if !installation.Listed {
			return s, errors.New("list this installation's repositories with population first")
		}
		start, end, discovery := time.Time{}, o.WindowEnd.UTC(), time.Time{}
		if o.Reread != nil {
			start, end, discovery, err = rereadWindow(o.Reread.Day)
		} else {
			start, discovery, err = window(o.WindowEnd)
		}
		if err != nil {
			return s, err
		}
		s = State{Version: 1, Installation: o.Installation, Owner: installation.Owner, PopulationProof: p.Proof, PopulationComplete: p.Complete, WindowStart: start, WindowEnd: end, DiscoveryStart: discovery, Phase: "A", NextAt: e.clock()}
		s.Pace = installation.Pace
		if o.Reread != nil {
			scope := *o.Reread
			scope.Day = start
			s.Reread = &scope
			for _, name := range scope.Repositories {
				i := slices.IndexFunc(installation.Repositories, func(r Repository) bool { return r.Name == name })
				if i < 0 {
					return s, fmt.Errorf("re-read repository %s is not in this installation's population", name)
				}
				if installation.Repositories[i].Excluded != "" {
					return s, fmt.Errorf("re-read repository %s is excluded: %s", name, installation.Repositories[i].Excluded)
				}
				s.Repositories = append(s.Repositories, RepoState{Repository: installation.Repositories[i]})
			}
		} else {
			for _, repo := range installation.Repositories {
				s.Repositories = append(s.Repositories, RepoState{Repository: repo})
			}
		}
		err = e.saveState(o, &s)
		if err != nil {
			return s, err
		}
	} else if err != nil {
		return s, err
	}
	if s.Installation != o.Installation || s.Version != 1 {
		return s, errors.New("state version or installation differs from the requested collection")
	}
	if !o.WindowEnd.IsZero() && !s.WindowEnd.Equal(o.WindowEnd) {
		return s, errors.New("-window-end differs from the fixed collection window")
	}
	if (o.Reread == nil) != (s.Reread == nil) || o.Reread != nil && (!o.Reread.Day.Equal(s.Reread.Day) || !slices.Equal(o.Reread.Repositories, s.Reread.Repositories)) {
		return s, errors.New("the re-read day or repositories differ from the saved re-read")
	}
	meter, err := e.charges(o.Dir, o.Installation, s.Pace, s.Seq, s.PodID, s.Unclean, false)
	if err != nil {
		return s, err
	}
	s.charges = &meter
	copyRecovery(&s.Pace, meter.Pace)
	s.PodID = meter.PodID
	if router, ok := e.Transport.(Router); ok && len(router.Owners) == 0 {
		router.Owners = []string{s.Owner}
		e.Transport = router
	}
	s.Unclean = false
	if meter.Pace.PauseUntil.After(s.NextAt) {
		s.NextAt = meter.Pace.PauseUntil
	}
	// Persist the recovery guard before admitting any request.
	if err = e.saveState(o, &s); err != nil {
		return s, err
	}
	for _, part := range s.Parts {
		if filepath.Base(part.Name) != part.Name {
			return s, errors.New("invalid part path in state")
		}
		if _, err = os.Stat(filepath.Join(o.Dir, part.Name)); err != nil {
			return s, err
		}
	}
	if s.OpenPart != nil {
		if filepath.Base(s.OpenPart.Name) != s.OpenPart.Name {
			return s, errors.New("invalid open part path")
		}
		open := filepath.Join(o.Dir, s.OpenPart.Name+".open")
		if _, err = os.Stat(open); errors.Is(err, os.ErrNotExist) {
			err = os.Rename(filepath.Join(o.Dir, s.OpenPart.Name), open)
		}
		if err != nil {
			return s, err
		}
		info, err := os.Stat(open)
		if err != nil {
			return s, err
		}
		if info.Size() < s.OpenPart.Size {
			return s, errors.New("open raw part is shorter than its saved frontier")
		}
		if err = os.Truncate(open, s.OpenPart.Size); err != nil {
			return s, err
		}
	}
	if s.RestorePending {
		return s, errors.New("finish restoring this installation with ci-jobs upload before collecting")
	}
	return s, nil
}
func (e *Engine) sleep(ctx context.Context, d time.Duration) error {
	if e.Sleep != nil {
		return e.Sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Collect commits each answer and cursor together locally. Unclean stays true while a batch
// can issue requests: a killed process can have spent a call that never returned an answer.
func (e *Engine) Collect(ctx context.Context, o Options) (batch Batch, err error) {
	batch = Batch{Installation: o.Installation, BatchStart: e.clock(), Exit: 1}
	if o.BatchSeconds == 0 {
		o.BatchSeconds = DefaultBatchSeconds
	}
	if o.Dir == "" || !installationID.MatchString(o.Installation) || o.BatchSeconds < 1 || o.BatchSeconds > 170 || o.PartBytes < 0 || o.PartBytes > MaxPartBytes {
		batch.Exit = 2
		return batch, errors.New("set -dir, a numeric -installation, -batch-seconds 1..170 and -part-bytes 0..26214400")
	}
	if o.Reread != nil {
		if len(o.Reread.Repositories) == 0 || !o.WindowEnd.IsZero() {
			batch.Exit = 2
			return batch, errors.New("a re-read names its repositories and a day, not -window-end")
		}
		if _, end, _, e1 := rereadWindow(o.Reread.Day); e1 != nil || end.After(e.clock()) {
			batch.Exit = 2
			if e1 == nil {
				e1 = errors.New("a re-read day must have ended")
			}
			return batch, e1
		}
	} else if _, _, err = window(o.WindowEnd); err != nil {
		batch.Exit = 2
		return batch, err
	}
	if err = os.MkdirAll(o.Dir, 0700); err != nil {
		return batch, err
	}
	var s State
	s, err = e.loadCollection(o)
	if err != nil {
		if s.Installation != "" && !o.WindowEnd.IsZero() && !s.WindowEnd.Equal(o.WindowEnd) {
			batch.Exit = 2
		}
		return batch, err
	}
	p := NewPacer(e.clock, s.charges.Pace)
	p.BeginBatch()
	p.batchStart = batch.BatchStart
	batch.Repos = len(s.Repositories)
	batch.Remaining = p.State.Remaining
	batch.Limit = p.State.Limit
	if e.Log != nil {
		e.Log(batch)
	}
	finish := func(exit int, next time.Time, cause error) (Batch, error) {
		batch.Exit = exit
		batch.NextAt = next
		s.NextAt = next
		copyRecovery(&s.Pace, p.State)
		if p.State.PauseUntil.IsZero() {
			s.Pace.PauseUntil = time.Time{}
			s.Pace.PauseReason = ""
		}
		if p.State.UploadResumeUntil.IsZero() {
			s.Pace.UploadResumeUntil = time.Time{}
		}
		if !p.State.ResetAt.IsZero() {
			s.Pace.ResetAt = p.State.ResetAt
		}
		if s.Pace.OwnCalls == 0 && p.State.OwnCalls > 0 {
			s.Pace.OwnCalls = p.State.OwnCalls
		}
		if p.State.Stopped || o.ResumeAfterLimit {
			s.Pace.Stopped = p.State.Stopped
			s.Pace.SecondaryStreak = p.State.SecondaryStreak
			s.Pace.StopAnswer = p.State.StopAnswer
		}
		if cause == nil {
			if e1 := e.saveState(o, &s); e1 != nil {
				cause = e1
			}
			if cause == nil && (exit == 0 || exit == 20 || o.PartBytes == 0 || s.OpenPart != nil && s.OpenPart.Size >= o.PartBytes) {
				cause = e.closePart(ctx, o, &s)
			}
			if cause == nil {
				s.Unclean = false
				cause = e.saveState(o, &s)
				if cause == nil {
					cause = e.cleanCharges(o.Dir, o.Installation, s.charges, p)
				}
			}
		} else {
			// Retain prior saved progress and close only its already saved answer frontier.
			// A write failure must not publish the current, unsaved cursor.
			if saved, e1 := LoadState(filepath.Join(o.Dir, o.stateFile())); e1 == nil && saved.Seq == s.Seq {
				_ = e.closePart(ctx, o, &saved)
			}
		}
		if cause != nil {
			batch.Exit = 1
			if saved, e1 := LoadState(filepath.Join(o.Dir, o.stateFile())); e1 == nil {
				s = saved
			}
		}
		batch.BatchEnd = e.clock()
		batch.Remaining = p.State.Remaining
		batch.Limit = p.State.Limit
		for _, repo := range s.Repositories {
			if repo.Stage == "done" || repo.Excluded != "" {
				batch.DoneRepos++
			}
			batch.ReadRuns += repo.SettledRuns
			for _, run := range repo.Runs {
				if run.JobsDone || run.Omitted {
					batch.ReadRuns++
				} else {
					batch.PendingRuns++
				}
			}
		}
		if e.Log != nil {
			e.Log(batch)
		}
		return batch, cause
	}
	if s.Done && !p.State.Stopped {
		return finish(0, s.NextAt, nil)
	}
	if p.State.Stopped {
		d := p.Before(o.ResumeAfterLimit)
		if d.Action == Stop {
			return finish(20, s.NextAt, nil)
		}
		if d.Action == Pause || d.Action == EndBatch {
			return finish(10, d.NextAt, nil)
		}
	}
	if e.clock().Before(s.NextAt) {
		return finish(10, s.NextAt, nil)
	}
	resume := o.ResumeAfterLimit
	for {
		d := p.beforeRead(ctx, resume, o.BatchSeconds)
		resume = false
		if d.Action == Stop {
			return finish(20, d.NextAt, nil)
		}
		if d.Action == Pause || d.Action == EndBatch {
			return finish(10, d.NextAt, nil)
		}
		if o.MaxCalls > 0 && batch.Calls >= o.MaxCalls {
			return finish(10, e.clock(), nil)
		}
		if d.Action == Backoff {
			if err = e.sleep(ctx, d.Delay); err != nil {
				if ctx.Err() != nil {
					continue
				}
				return finish(1, e.clock(), err)
			}
			continue
		}
		if !s.prepare() {
			s.Done = true
			return finish(0, e.clock(), nil)
		}
		req := s.Pending[0]
		repo := &s.Repositories[s.RepoIndex]
		call := requestCall(repo.Name, req, s.WindowStart, s.WindowEnd)
		var a Answer
		var readErr error
		stored := false
		if e.ActionsState != nil {
			attempts := 0
			if req.Purpose == "jobs" {
				if run := repo.run(req.RunID); run != nil {
					attempts = run.Attempt
				}
			}
			if a, stored, err = e.ActionsState.answer(repo.Name, req, attempts); err != nil {
				return finish(1, e.clock(), err)
			}
		}
		if !stored {
			if e.Transport == nil {
				return finish(1, e.clock(), errors.New("set a GitHub transport"))
			}
			if !s.Unclean {
				s.Unclean = true
				s.Pace = p.State
				if err = e.saveState(o, &s); err != nil {
					return finish(1, e.clock(), err)
				}
			}
			if err = e.admit(o.Dir, o.Installation, s.charges, p); err != nil {
				return finish(1, e.clock(), err)
			}
			a, readErr = e.Transport.Get(ctx, call)
		}
		a.Seq = s.charges.Seq + 1
		a.Installation = s.Installation
		a.Purpose = req.Purpose
		a.Repo = repo.Name
		a.RunID = req.RunID
		a.Attempt = req.Attempt
		a.Page = req.Page
		a.RangeFrom = req.From
		a.RangeTo = req.To
		a.Environment = req.Environment
		a.DeploymentID = req.DeploymentID
		a.SuiteID = req.SuiteID
		a.SHA = req.SHA
		a.Call = call
		if a.At.IsZero() {
			a.At = e.clock()
		}
		d = Decision{Action: Continue, Commit: true}
		if stored {
			batch.ActionsStateAnswers++
		} else {
			d = p.Observe(a, readErr)
			if failedRead(a, d) {
				a.RequestFailures = req.TransientFailures + 1
			}
			batch.Calls++
		}
		s.charges.Seq = a.Seq
		if !stored {
			if err = e.accounted(o.Dir, o.Installation, s.charges, p); err != nil {
				return finish(1, e.clock(), err)
			}
		}
		if err = e.appendAnswer(ctx, o, &s, a); err != nil {
			return finish(1, e.clock(), err)
		}
		s.Seq = a.Seq
		s.Pace = p.State
		s.count(req.Purpose, stored)
		success := readErr == nil && a.Status >= 200 && a.Status < 300
		s.advance(req, a, d, success)
		if err = e.saveState(o, &s); err != nil {
			return finish(1, e.clock(), err)
		}
		if s.OpenPart != nil && s.OpenPart.Size >= o.PartBytes && o.PartBytes > 0 {
			if err = e.closePart(ctx, o, &s); err != nil {
				return finish(1, e.clock(), err)
			}
		}
		if d.Action == Stop {
			return finish(20, d.NextAt, nil)
		}
		if d.Action == Pause || d.Action == EndBatch {
			return finish(10, d.NextAt, nil)
		}
	}
}

// A part upload can succeed before its checkpoint does. Restore such an orphan by replaying
// its saved responses, not by issuing the requests again or replacing the uploaded bytes.
func (e *Engine) restoreUploadedParts(ctx context.Context, o Options, s *State) error {
	for {
		name := fmt.Sprintf("ci-raw-%s-%05d.tar.gz", s.Installation, len(s.Parts)+1)
		raw, err := e.Uploader.Get(ctx, name)
		if errors.Is(err, os.ErrNotExist) {
			s.RestorePending = false
			if s.CheckpointPending {
				return e.closePart(ctx, o, s)
			}
			return e.saveState(o, s)
		}
		if err != nil {
			return err
		}
		if int64(len(raw)) > MaxPartBytes {
			return errors.New("uploaded raw part exceeds 25 MiB")
		}
		if s.charges.RecoveryNotBefore.IsZero() {
			p := NewPacer(e.clock, s.charges.Pace)
			p.ResumeFromUpload()
			if p.State.ResetAt.After(p.State.PauseUntil) {
				p.State.PauseUntil = p.State.ResetAt
			}
			s.charges.Pace = p.State
			s.charges.RecoveryNotBefore = p.State.PauseUntil
			copyRecovery(&s.Pace, p.State)
			s.NextAt = p.State.PauseUntil
			if err = e.saveCharges(o.Dir, o.Installation, s.charges); err != nil {
				return err
			}
			if err = e.saveState(o, s); err != nil {
				return err
			}
		}
		file, err := os.CreateTemp(o.Dir, ".ci-orphan-*")
		if err != nil {
			return err
		}
		tmp := file.Name()
		_, err = file.Write(raw)
		if err == nil {
			err = file.Sync()
		}
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(tmp)
			return err
		}
		var first, last uint64
		err = walkRawPart(tmp, func(a Answer) error {
			if _, err := s.replayAnswer(a); err != nil {
				return fmt.Errorf("orphan part: %w", err)
			}
			if first == 0 {
				first = a.Seq
			}
			last = a.Seq
			return nil
		})
		if err != nil {
			_ = os.Remove(tmp)
			return err
		}
		if first == 0 {
			_ = os.Remove(tmp)
			return errors.New("uploaded raw part has no answer")
		}
		if err = os.Rename(tmp, filepath.Join(o.Dir, name)); err != nil {
			_ = os.Remove(tmp)
			return err
		}
		sum := sha256.Sum256(raw)
		s.Parts = append(s.Parts, Part{Name: name, Size: int64(len(raw)), SHA256: hex.EncodeToString(sum[:]), First: first, Last: last, Uploaded: true})
		if s.Seq >= s.charges.Seq {
			guard := s.charges.Pace
			s.charges.Pace = s.Pace
			copyRecovery(&s.charges.Pace, guard)
		}
		if s.Pace.Stopped {
			s.charges.Pace.Stopped = true
			s.charges.Pace.StopAnswer = s.Pace.StopAnswer
		}
		s.charges.Seq = max(s.charges.Seq, s.Seq)
		copyRecovery(&s.Pace, s.charges.Pace)
		if s.charges.Pace.PauseUntil.After(s.NextAt) {
			s.NextAt = s.charges.Pace.PauseUntil
		}
		if err = e.saveCharges(o.Dir, o.Installation, s.charges); err != nil {
			return err
		}
		if err = e.closePart(ctx, o, s); err != nil {
			return err
		}
	}
}

// ReplayStep is how one saved answer moved the collection cursor.
type ReplayStep struct {
	Request  Request
	Repo     int
	Phase    string
	Decision Decision
	Accepted bool
}

// replayAnswer applies a saved answer exactly as the batch that read it did, without a request.
// Restore and the inventory readers share it, so an answer means the same in each.
func (s *State) replayAnswer(a Answer) (ReplayStep, error) {
	if a.Installation != s.Installation || a.Seq <= s.Seq {
		return ReplayStep{}, errors.New("a raw answer has a wrong installation or a non-increasing sequence")
	}
	if !s.prepare() {
		return ReplayStep{}, errors.New("a raw answer extends a completed collection")
	}
	q := s.Pending[0]
	step := ReplayStep{Request: q, Repo: s.RepoIndex, Phase: s.Phase}
	call := requestCall(s.Repositories[s.RepoIndex].Name, q, s.WindowStart, s.WindowEnd)
	if a.Call != call || a.Purpose != q.Purpose {
		return step, &cursorError{Seq: a.Seq, Want: q, Call: call, GotCall: a.Call}
	}
	stored := a.Source == ActionsStateSource
	if a.Source != "" && !stored {
		return step, fmt.Errorf("raw answer %d names the unknown source %q", a.Seq, a.Source)
	}
	var readErr error
	if a.Error != "" {
		readErr = &ReadError{Kind: a.ErrorKind, Detail: a.Error}
	}
	step.Decision = Decision{Action: Continue, Commit: true}
	if !stored {
		p := NewPacer(func() time.Time { return a.At }, s.Pace)
		step.Decision = p.Observe(a, readErr)
		s.Pace = p.State
	}
	success := readErr == nil && a.Status >= 200 && a.Status < 300
	step.Accepted = s.advance(q, a, step.Decision, success)
	s.Seq = a.Seq
	s.count(q.Purpose, stored)
	return step, nil
}

func (s *State) count(purpose string, stored bool) {
	counts := &s.RequestCounts
	if stored {
		counts = &s.ActionsStateCounts
	}
	if *counts == nil {
		*counts = map[string]int{}
	}
	(*counts)[purpose]++
}

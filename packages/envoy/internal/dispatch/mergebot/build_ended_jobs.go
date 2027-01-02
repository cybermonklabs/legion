package mergebot

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

func (t *BuildTester) deleteRefusedCreate(ctx context.Context, s Staging, push int, key, name, uid string, now time.Time) error {
	reason := "the journal refused the record of the Job's create: its push's run ended"
	if err := t.append(ctx, s, push, BuildEvent{Kind: BuildJobLost, Job: key, Name: name, UID: uid, Reason: reason, At: now}); err != nil {
		errs := []error{fmt.Errorf("record Job %s of a push whose run ended: %w", name, err)}
		if err := t.Manager.DeleteJob(ctx, name, uid); errors.Is(err, ErrBuildPreconditionFailed) {
			refusal := BuildEvent{Kind: BuildRefusal, Job: key, Name: name, At: now,
				Reason: fmt.Sprintf("the manager refused the delete's precondition on UID %s of the create's answer: another Job of this name replaced Dispatch's", uid)}
			if job, found, readErr := t.Manager.GetJob(ctx, name); readErr == nil && found {
				refusal.Labels, refusal.UID = job.Labels, job.UID
			}
			if err := t.append(ctx, s, push, refusal); err != nil {
				errs = append(errs, fmt.Errorf("record the refused delete of Job %s: %w", name, err))
			}
			return errors.Join(errs...)
		} else if err != nil {
			return errors.Join(append(errs, fmt.Errorf("delete Job %s of a push whose run ended by the UID of its create's answer: %w", name, err))...)
		}
		if err := t.append(ctx, s, push, BuildEvent{Kind: BuildJobDeleted, Job: key, Name: name, UID: uid, At: now}); err != nil {
			errs = append(errs, fmt.Errorf("record the delete of Job %s: %w", name, err))
		}
		return errors.Join(errs...)
	}
	if _, err := t.deleteOwn(ctx, s, push, name); err != nil {
		return fmt.Errorf("delete Job %s of a push whose run ended: %w", name, err)
	}
	return nil
}

// EndedJobDeletesPerStep is the most Jobs of ended build runs that one staging step of a repository
// checks and deletes or refuses; the rest wait for its next step. The steps check the Jobs in rounds,
// in the journal's order: a round ends at the newest Job listed when it began, and the round after
// it begins with the oldest, so a Job whose check keeps failing holds back no other and is checked
// again in each round, however fast Jobs of ended runs are listed, and a Job listed while a round
// runs waits for the next round.
const EndedJobDeletesPerStep = 16

// EndedJobsStepBudget is the time after which a staging step of a repository checks no further Job of
// an ended build run, so that a slow manager holds back the steps of the repositories after it by no
// more than this, the calls of one Job, and the journal's list and close queries.
const EndedJobsStepBudget = 10 * time.Second

func (t *BuildTester) deleteEndedJobs(ctx context.Context, repo string) error {
	events, err := t.Journal.BuildJobsToDelete(ctx, repo)
	if err != nil {
		return fmt.Errorf("list the build Jobs of ended runs: %w", err)
	}
	limit, budget := cmp.Or(t.endedJobsPerStep, EndedJobDeletesPerStep), cmp.Or(t.endedJobsBudget, EndedJobsStepBudget)
	began := time.Now()
	now := began.UTC()
	var newest int64
	for _, e := range events {
		newest = max(newest, e.ID)
	}
	t.mu.Lock()
	round := t.endedJobsRound[repo]
	t.mu.Unlock()
	checked := map[int64]bool{}
	var errs []error
	for fresh := false; len(checked) < limit && (len(checked) == 0 || time.Since(began) < budget); {
		i := slices.IndexFunc(events, func(e BuildEvent) bool { return e.ID > round.after && e.ID <= round.end && !checked[e.ID] })
		if i < 0 {
			if fresh {
				break
			}
			round, fresh = endedJobsRound{end: newest}, true
			continue
		}
		fresh = false
		e := events[i]
		checked[e.ID], round.after = true, e.ID
		s := Staging{Repo: repo, ID: e.Staging}
		if e.Kind == BuildJobIntent {
			if err := t.refuseUnanswered(ctx, s, e.Push, e, now); err != nil {
				errs = append(errs, fmt.Errorf("refuse the Jobs of run %s of push %d of staging %s: %w", e.Job, e.Push, e.Staging, err))
			}
			continue
		}
		if _, err := t.deleteOwn(ctx, s, e.Push, e.Name); err != nil {
			errs = append(errs, fmt.Errorf("delete Job %s of push %d of staging %s: %w", e.Name, e.Push, e.Staging, err))
		}
	}
	t.mu.Lock()
	if t.endedJobsRound == nil {
		t.endedJobsRound = map[string]endedJobsRound{}
	}
	t.endedJobsRound[repo] = round
	t.mu.Unlock()
	if err := t.Journal.MarkBuildJobsCleaned(ctx, repo); err != nil {
		errs = append(errs, fmt.Errorf("mark the cleanup of the ended build stagings closed: %w", err))
	}
	return errors.Join(errs...)
}

type endedJobsRound struct{ after, end int64 }

func (t *BuildTester) refuseUnanswered(ctx context.Context, s Staging, push int, intent BuildEvent, now time.Time) error {
	jobs, err := t.Manager.ListJobs(ctx, t.Settings.TokenLabel, intent.Token)
	if err != nil {
		return err
	}
	if len(jobs) == 0 && now.Before(intent.At.Add(t.Settings.EndGrace)) {
		return nil
	}
	reason := fmt.Sprintf("the manager holds no Job with the run token of this create %s after its intent", t.Settings.EndGrace)
	if len(jobs) > 0 {
		names := make([]string, len(jobs))
		for i, j := range jobs {
			names[i] = j.Name + "/" + j.UID
		}
		slices.Sort(names)
		reason = "the create got no answer, so the journal binds no UID to it and no Job with its run token is known to be Dispatch's: " +
			strings.Join(names, ", ")
	}
	t.log().Warn("dispatch: merge bot: refused a delete of the Job of a create that Dispatch did not see made",
		"repo", s.Repo, "staging", s.ID, "push", push, "run", intent.Job, "reason", reason)
	return t.append(ctx, s, push, BuildEvent{Kind: BuildRefusal, Job: intent.Job, Reason: reason, At: now})
}

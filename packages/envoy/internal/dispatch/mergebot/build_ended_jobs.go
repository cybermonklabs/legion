package mergebot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

func (t *BuildTester) deleteRefusedCreate(ctx context.Context, s Staging, push int, key, name, uid string, now time.Time) error {
	reason := "the journal refused the record of the Job's create: its push's run ended"
	if err := t.append(ctx, s, push, BuildEvent{Kind: BuildJobLost, Job: key, Name: name, UID: uid, Reason: reason, At: now}); err != nil {
		return fmt.Errorf("record Job %s of a push whose run ended: %w", name, err)
	}
	if _, err := t.deleteOwn(ctx, s, push, name); err != nil {
		return fmt.Errorf("delete Job %s of a push whose run ended: %w", name, err)
	}
	return nil
}

func (t *BuildTester) deleteEndedJobs(ctx context.Context, repo string) error {
	events, err := t.Journal.BuildJobsToDelete(ctx, repo)
	if err != nil {
		return fmt.Errorf("list the build Jobs of ended runs: %w", err)
	}
	var errs []error
	for _, e := range events {
		s := Staging{Repo: repo, ID: e.Staging}
		if e.Kind == BuildJobIntent {
			if err := t.deleteUnanswered(ctx, s, e.Push, e, time.Now().UTC()); err != nil {
				errs = append(errs, fmt.Errorf("delete the Job of run %s of push %d of staging %s: %w", e.Job, e.Push, e.Staging, err))
			}
			continue
		}
		if _, err := t.deleteOwn(ctx, s, e.Push, e.Name); err != nil {
			errs = append(errs, fmt.Errorf("delete Job %s of push %d of staging %s: %w", e.Name, e.Push, e.Staging, err))
		}
	}
	if err := t.Journal.MarkBuildJobsCleaned(ctx, repo); err != nil {
		errs = append(errs, fmt.Errorf("mark the cleanup of the ended build stagings closed: %w", err))
	}
	return errors.Join(errs...)
}

func (t *BuildTester) deleteUnanswered(ctx context.Context, s Staging, push int, intent BuildEvent, now time.Time) error {
	jobs, err := t.Manager.ListJobs(ctx, t.Settings.TokenLabel, intent.Token)
	if err != nil {
		return err
	}
	refuse := func(reason string) error {
		t.log().Warn("dispatch: merge bot: refused a delete of the Job of a create that Dispatch did not see made",
			"repo", s.Repo, "staging", s.ID, "push", push, "run", intent.Job, "reason", reason)
		return t.append(ctx, s, push, BuildEvent{Kind: BuildRefusal, Job: intent.Job, Reason: reason, At: now})
	}
	switch {
	case len(jobs) == 0 && now.Before(intent.At.Add(t.Settings.EndGrace)):
		return nil
	case len(jobs) == 0:
		return refuse(fmt.Sprintf("the manager holds no Job with the run token of this create %s after its intent", t.Settings.EndGrace))
	case len(jobs) > 1 || jobs[0].UID == "" || !strings.HasPrefix(jobs[0].Name, intent.Job+"-"):
		names := make([]string, len(jobs))
		for i, j := range jobs {
			names[i] = j.Name + "/" + j.UID
		}
		return refuse(fmt.Sprintf("the Jobs on the manager with the run token of this create are %s, not one Job of name prefix %s-",
			strings.Join(names, ", "), intent.Job))
	}
	job := jobs[0]
	reason := "the create got no answer, and this is the one Job on the manager with its run token"
	if err := t.append(ctx, s, push, BuildEvent{Kind: BuildJobLost, Job: intent.Job, Name: job.Name, UID: job.UID, Reason: reason, At: now}); err != nil {
		return err
	}
	_, err = t.deleteOwn(ctx, s, push, job.Name)
	return err
}

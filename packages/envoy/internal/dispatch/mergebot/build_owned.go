package mergebot

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ErrBuildJobRefused is a delete or cancel that Dispatch refused: the Job is not one that its
// journal binds to its own create.
var ErrBuildJobRefused = errors.New("build service: the Job is not Dispatch's own")

// DeleteOwnJob deletes, or cancels, the Job name on the manager only where Dispatch created it
// (spec R18). Before the call it reads the Job and checks its run-token label and its UID against
// the token and UID that its journal binds to its own create: the create's answer (BuildJobCreated),
// or a lost Job's name and UID (BuildJobLost) from the answer of a create whose record the journal
// refused. It sends the delete with a precondition on that UID. For any other Job, also one of the
// same name, and where it cannot read its journal, it sends no call and records the refusal with the
// Job's name and its labels.
func (t *BuildTester) DeleteOwnJob(ctx context.Context, repo, name string) error {
	refused, err := t.deleteJob(ctx, repo, name, BuildEvent{Repo: repo}, func() ([]BuildEvent, error) {
		return t.Journal.BuildJobEvents(ctx, repo, name)
	})
	if err != nil {
		return err
	}
	if refused != "" {
		return fmt.Errorf("%w: %s: %s", ErrBuildJobRefused, name, refused)
	}
	return nil
}

func (t *BuildTester) deleteOwn(ctx context.Context, s Staging, push int, name string) (string, error) {
	return t.deleteJob(ctx, s.Repo, name, BuildEvent{Repo: s.Repo, Staging: s.ID, Push: push}, func() ([]BuildEvent, error) {
		return t.Journal.BuildEvents(ctx, s.Repo, s.ID, push)
	})
}

func (t *BuildTester) deleteJob(ctx context.Context, repo, name string, at BuildEvent, journal func() ([]BuildEvent, error)) (string, error) {
	// key is the run key of Dispatch's create that the API server named name, where there is one.
	key := name
	refuse := func(reason string, labels map[string]string, uid string) (string, error) {
		e := at
		e.Kind, e.Job, e.Name, e.Reason, e.Labels, e.UID, e.At = BuildRefusal, key, name, reason, labels, uid, time.Now().UTC()
		if err := t.Journal.AppendBuildEvent(ctx, e); err != nil {
			t.log().Error("dispatch: merge bot: could not record a refused delete of a build Job", "job", name, "reason", reason, "error", err)
			return reason, err
		}
		t.log().Warn("dispatch: merge bot: refused a delete of a build Job that is not its own", "job", name, "reason", reason, "labels", labels)
		return reason, nil
	}
	events, err := journal()
	if err != nil {
		var labels map[string]string
		var uid string
		if job, found, readErr := t.Manager.GetJob(ctx, name); readErr == nil && found {
			labels, uid = job.Labels, job.UID
		}
		return refuse("the journal could not be read: "+err.Error(), labels, uid)
	}
	var token, uid string
	unknown, boundByLoss := false, false
	for _, e := range events {
		if e.bindsJob(name) {
			key, uid, boundByLoss = e.Job, e.UID, e.Kind == BuildJobLost
		}
	}
	for _, e := range events {
		if e.Job != key {
			continue
		}
		switch e.Kind {
		case BuildJobIntent:
			token = e.Token
		case BuildJobUnknown:
			unknown = true
		}
	}
	job, found, err := t.Manager.GetJob(ctx, name)
	if err != nil {
		return "", err
	}
	if !found {
		return refuse("the manager holds no Job of this name", nil, "")
	}
	switch {
	case token == "" || uid == "":
		return refuse("the journal binds no create of Dispatch's to this name", job.Labels, job.UID)
	case unknown && !boundByLoss:
		return refuse("the journal records this create's outcome as unknown", job.Labels, job.UID)
	case job.Labels[t.Settings.TokenLabel] != token:
		return refuse("the Job does not carry the run token of Dispatch's create", job.Labels, job.UID)
	case job.UID != uid:
		return refuse(fmt.Sprintf("the Job's UID %s is not the UID %s of Dispatch's create", job.UID, uid), job.Labels, job.UID)
	}
	if err := t.Manager.DeleteJob(ctx, name, uid); errors.Is(err, ErrBuildPreconditionFailed) {
		return refuse(fmt.Sprintf("the manager refused the delete's precondition on UID %s: the Job of this name changed after the read", uid), job.Labels, job.UID)
	} else if err != nil {
		return "", err
	}
	e := at
	e.Kind, e.Job, e.Name, e.UID, e.At = BuildJobDeleted, key, name, uid, time.Now().UTC()
	return "", t.Journal.AppendBuildEvent(ctx, e)
}

package mergebot

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestBuildServiceJournalsARefusalWhereTheJobOfARefusedCreateChanged: the journal refuses the
// record of a Job's create because the push's run ended (ErrBuildRunEnded), and the bot then deletes
// the Job as its own, with a precondition on its UID (R18). Where the Job of that name changes
// between the bot's read of it and its delete, the manager refuses the precondition: the bot
// journals a refusal that names the Job, leaves the new Job on the manager and goes on with its read.
func TestBuildServiceJournalsARefusalWhereTheJobOfARefusedCreateChanged(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.jr.mu.Lock()
	r.jr.refuseAppend = func(e BuildEvent) error {
		if e.Kind == BuildJobCreated {
			return ErrBuildRunEnded
		}
		return nil
	}
	r.jr.mu.Unlock()
	var name, replaced string
	r.mgr.beforeDelete = func() {
		r.mgr.mu.Lock()
		defer r.mgr.mu.Unlock()
		if replaced != "" {
			return
		}
		for n, j := range r.mgr.jobs {
			j.job.UID = r.mgr.newUID()
			name, replaced = n, j.job.UID
			break
		}
	}
	r.now = r.now.Add(time.Second)
	_, err := r.tester.Read(context.Background(), r.s, r.push, r.now)
	r.mgr.mu.Lock()
	var keptUID string
	if j := r.mgr.jobs[name]; j != nil {
		keptUID = j.job.UID
	}
	r.mgr.mu.Unlock()
	if replaced == "" {
		t.Fatal("UNKNOWN: the bot sent no delete of the refused create's Job, so the row saw no precondition")
	}
	if err != nil {
		t.Fatalf("the read of a push whose run ended, where the refused create's Job changed before its delete: %v", err)
	}
	refusals := r.jr.kinds(BuildRefusal)
	if len(refusals) != 1 || refusals[0].Name != name || !strings.Contains(refusals[0].Reason, "precondition") {
		t.Fatalf("the journal's refusals are %+v; want one refusal of Job %s for the delete's precondition", refusals, name)
	}
	if keptUID != replaced {
		t.Fatalf("the manager's Job %s has UID %q; want the new Job of UID %s kept", name, keptUID, replaced)
	}
}

package mergebot_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

func TestStagingProgressSurvivesADeletedIssue(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"TEST-1", "TEST-999"} {
		t.Run(key, func(t *testing.T) {
			r := issueTellingRig(t, key)
			r.step(t)
			r.group.BaseSHA = "new-main"
			r.group.Members = []mergebot.Member{{Number: 7, Head: "head-7"}}
			r.recordGroup(t)
			r.g.jobs[100] = greenStagingJobs()
			for range 3 {
				r.step(t)
			}
			if all := r.all(t); len(all) != 2 || all[1].Verdict != mergebot.StagingPassed {
				t.Fatalf("a prior issue prevented the next group: %+v; %s", all, r.logs.String())
			}
			if key == "TEST-999" {
				if !strings.Contains(r.logs.String(), "finish staging") {
					t.Fatalf("failed tell was not logged: %s", r.logs.String())
				}
				left, err := r.s.UntoldLeft(t.Context(), stagingRepo, 100)
				if err != nil || len(left) != 1 {
					t.Fatalf("failed tell did not remain pending: %+v %v", left, err)
				}
			}
		})
	}
}

type permanentlyRefusingTeller struct{}

func (permanentlyRefusingTeller) Tell(context.Context, mergebot.StagingLeft) (bool, error) {
	return false, errors.New("issue was deleted")
}
func TestStagingRecoverySurvivesAPermanentTellError(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.step(t)
	r.g.noRuns = false
	prior := uuid.Must(uuid.NewV7())
	if _, err := r.p.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,ended_at,verdict) values($1,$2,$2,'old','[]','[]',now(),'leaves')`, stagingRepo, prior); err != nil {
		t.Fatal(err)
	}
	if _, err := r.p.Exec(t.Context(), `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test) values($1,$2,99,'old','MISSING-1','own_failure',99,'//old:test')`, stagingRepo, prior); err != nil {
		t.Fatal(err)
	}
	r.b.Teller = permanentlyRefusingTeller{}
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	r.g.jobs[200] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	for range 3 {
		r.step(t)
	}
	if s := r.first(t); len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel {
		t.Fatalf("tell error blocked recovery: %+v; %s", s, r.logs.String())
	}
}

func (permanentlyRefusingTeller) TellMerge(context.Context, mergebot.MergeNotice) (bool, error) {
	return false, errors.New("issue was deleted")
}

type refusingRefDeletion struct{ mergebot.StagingBuilder }

func (refusingRefDeletion) DeleteStagingRefs(context.Context, conflicts.DeleteRefsRequest) error {
	return errors.New("ref delete refused")
}
func TestStagingRecoverySurvivesAPermanentRefCleanupError(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.step(t)
	r.g.noRuns = false
	prior := uuid.Must(uuid.NewV7())
	if _, err := r.p.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,ended_at,verdict) values($1,$2,$2,'old','[]','[]',now()-interval '7 hours','passed')`, stagingRepo, prior); err != nil {
		t.Fatal(err)
	}
	if _, err := r.p.Exec(t.Context(), `insert into merge_bot_staging_pushes(repo,staging,n,ref,reason,sent_at) values($1,$2,1,$3,'first',now()-interval '7 hours')`, stagingRepo, prior, "automation/merge-bot/"+prior.String()+"/1"); err != nil {
		t.Fatal(err)
	}
	r.b.Builder = refusingRefDeletion{r.builder}
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	r.g.jobs[200] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	for range 3 {
		r.step(t)
	}
	if s := r.first(t); len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel {
		t.Fatalf("ref cleanup error blocked recovery: %+v; %s", s, r.logs.String())
	}
	pending, err := r.s.StagingRefsToDelete(t.Context(), stagingRepo, mergebot.StagingRefsKeep)
	if err != nil || len(pending) != 1 {
		t.Fatalf("failed cleanup did not remain pending: %+v %v", pending, err)
	}
}

type refusingOneNotice struct{ mergebot.Teller }

func (t refusingOneNotice) Tell(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
	if left.Number == 99 {
		return false, errors.New("issue was deleted")
	}
	return t.Teller.Tell(ctx, left)
}
func TestStagingCleanupContinuesAfterOneFailedNotice(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	prior := uuid.Must(uuid.NewV7())
	if _, err := r.p.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,ended_at,verdict) values($1,$2,$2,'old','[]','[]',now()-interval '7 hours','leaves')`, stagingRepo, prior); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{99, 100} {
		if _, err := r.p.Exec(t.Context(), `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test) values($1,$2,$3,'old','','own_failure',99,'//old:test')`, stagingRepo, prior, n); err != nil {
			t.Fatal(err)
		}
	}
	r.b.Teller = refusingOneNotice{r.b.Teller}
	r.step(t)
	var told int
	var cleaned bool
	if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_tells where staging=$1 and number=100`, prior).Scan(&told); err != nil {
		t.Fatal(err)
	}
	if err := r.p.QueryRow(t.Context(), `select refs_deleted_at is not null from merge_bot_stagings where id=$1`, prior).Scan(&cleaned); err != nil {
		t.Fatal(err)
	}
	if told != 1 || !cleaned {
		t.Fatalf("one failed issue blocked later cleanup: told=%d refs_deleted=%v", told, cleaned)
	}
}

func TestStagingCleanupDeletesAPushWhoseSendAcknowledgementWasLost(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.builder.stopAfterSend = true
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || !s.Pushes[0].SentAt.IsZero() || len(r.builder.sent) != 1 {
		t.Fatalf("lost-acknowledgement control did not push: %+v", s)
	}
	if ok, err := r.s.EndStaging(t.Context(), stagingRepo, s.ID, 1, 0, mergebot.StagingBuildChanged, nil, nil, mergebot.ModeStage); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set ended_at=now()-interval '7 hours' where id=$1`, s.ID); err != nil {
		t.Fatal(err)
	}
	r.group.Members = nil
	r.recordGroup(t)
	r.step(t)
	if len(r.builder.deleted) != 1 || r.builder.deleted[0] != s.Pushes[0].Ref {
		t.Fatalf("unacknowledged pushed ref leaked: deleted=%v want=%s", r.builder.deleted, s.Pushes[0].Ref)
	}
	if got := r.first(t); got.RefsDeletedAt.IsZero() {
		t.Fatalf("cleanup did not record its successful deletion: %+v", got)
	}
}

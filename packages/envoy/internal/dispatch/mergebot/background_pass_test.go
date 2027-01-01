//go:build testhooks

package mergebot_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestAStepOfTheMergeBotLetsTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	const earlier = "acme/gadgets"
	r := issueTellingRig(t, "")
	r.g.noRuns = true
	r.step(t)
	if _, err := r.p.Exec(t.Context(), `insert into issues(key,project_key,number,title,status,created_by,rank) values('TEST-2','TEST',2,'Another change','todo','{"kind":"user","id":"alice"}','V')`); err != nil {
		t.Fatal(err)
	}
	for number, one := range map[int]struct{ repo, issue string }{98: {earlier, "TEST-1"}, 99: {stagingRepo, "TEST-2"}} {
		prior := uuid.Must(uuid.NewV7())
		if _, err := r.p.Exec(t.Context(), `insert into merge_bot_groups(repo,id,pass_at,base_sha,members,size,left_out,mode,judgement) values($1,$2,now()-interval '1 hour','old','[]',4,'[]','stage',$3)`, one.repo, prior, number); err != nil {
			t.Fatal(err)
		}
		if _, err := r.p.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,ended_at,verdict) values($1,$2,$2,'old','[]','[]',now(),'leaves')`, one.repo, prior); err != nil {
			t.Fatal(err)
		}
		if _, err := r.p.Exec(t.Context(), `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test) values($1,$2,$3,'old',$4,'own_failure',99,'//old:test')`, one.repo, prior, number, one.issue); err != nil {
			t.Fatal(err)
		}
	}
	r.b.Modes[earlier] = mergebot.ModeStage
	r.b.Intervals.Staging = 1
	r.b.OnPass(t.Context(), earlier)
	r.b.OnPass(t.Context(), stagingRepo)
	storetest.RequireOneTimeToGiveWay(t, &store.Store{Pool: r.p}, store.IssueOwner("TEST-1"), store.IssueOwner("TEST-2"), func(ctx context.Context) error {
		r.b.Step(ctx)
		return nil
	})
	var told string
	if err := r.p.QueryRow(t.Context(), `select coalesce(string_agg(issue_key, ' ' order by issue_key), '') from comments`).Scan(&told); err != nil || told != "TEST-1 TEST-2" {
		t.Errorf("the merge bot told %q, %v; want TEST-1 and TEST-2 once each; logs %s", told, err, r.logs.String())
	}
}

package mergebotstore_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestDayTreeChecksReadsTheWholeStateWithinTheUTCDay(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ids := []uuid.UUID{newID(t), newID(t)}
	staging := newID(t)
	for _, r := range []struct {
		id   uuid.UUID
		repo string
		at   time.Time
	}{
		{ids[1], "acme/widgets", day.Add(23 * time.Hour)}, {ids[0], "acme/widgets", day},
		{newID(t), "acme/widgets", day.Add(-time.Microsecond)}, {newID(t), "acme/widgets", day.Add(24 * time.Hour)},
		{newID(t), "acme/other", day.Add(time.Hour)},
	} {
		_, err := pool.Exec(t.Context(), `insert into merge_bot_tree_checks
   (repo,id,kind,head_sha,head_ref,base_sha,members,verdict,staging,state,check_run,ci_run,ci_sends,conclusion,intended_at,sending_at)
   values ($1,$2::uuid,'merge_group',$2::uuid::text,'refs/heads/queue','base','[{"Number":7,"Head":"head","Position":1}]','runs_ci',$3,'ci_running',501,601,2,'failure',$4,$4)`, r.repo, r.id, staging, r.at)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, asked := range []time.Time{day, day.Add(12 * time.Hour)} {
		got, err := s.DayTreeChecks(t.Context(), "acme/widgets", asked)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].ID != ids[0] || got[1].ID != ids[1] {
			t.Fatalf("day/order/repository: %+v", got)
		}
		row := got[0]
		if row.Repo != "acme/widgets" || row.Kind != "merge_group" || row.HeadSHA != ids[0].String() || row.HeadRef != "refs/heads/queue" || row.BaseSHA != "base" || row.Verdict != "runs_ci" || row.Staging != staging || row.State != mergebot.TreeCIRunning || row.CheckRun != 501 || row.CIRun != 601 || row.CISends != 2 || row.Conclusion != "failure" || !row.IntendedAt.Equal(day) || !row.SendingAt.Equal(day) || !reflect.DeepEqual(row.Members, []mergebot.QueueEntry{{Number: 7, Head: "head", Position: 1}}) {
			t.Fatalf("state lost: %+v", row)
		}
	}
	// Unbound rows have null members, verdict, staging, run ids and sending time.
	_, err := pool.Exec(t.Context(), `insert into merge_bot_tree_checks (repo,id,kind,head_sha,head_ref,base_sha,state,intended_at) values ('acme/bare',$1,'merge_group','head','ref','base','binding',$2)`, newID(t), day)
	if err != nil {
		t.Fatal(err)
	}
	bare, err := s.DayTreeChecks(t.Context(), "acme/bare", day)
	if err != nil || len(bare) != 1 || bare[0].Staging != uuid.Nil || bare[0].CheckRun != 0 || !bare[0].SendingAt.IsZero() || bare[0].Members != nil {
		t.Fatalf("null fields: %+v, %v", bare, err)
	}
	empty, err := s.DayTreeChecks(t.Context(), "acme/none", day)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty read: %#v %v", empty, err)
	}
}

func TestDayStagingLeftReadsTellStateForTheExactHeadAndStaging(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	first, second := newID(t), newID(t)
	for _, r := range []struct {
		id   uuid.UUID
		repo string
		at   time.Time
	}{
		{second, "acme/widgets", day.Add(23 * time.Hour)}, {first, "acme/widgets", day},
		{newID(t), "acme/widgets", day.Add(-time.Microsecond)}, {newID(t), "acme/widgets", day.Add(24 * time.Hour)},
		{newID(t), "acme/other", day.Add(time.Hour)},
	} {
		_, err := pool.Exec(t.Context(), `insert into merge_bot_stagings (repo,id,group_id,base_sha,members,commits,started_at,ended_at) values ($1,$2,$2,'base','[]','[]',$3,$3)`, r.repo, r.id, r.at)
		if err != nil {
			t.Fatal(err)
		}
		_, err = pool.Exec(t.Context(), `insert into merge_bot_staging_left values ($1,$2,7,'head','ACME-7','own_failure',41,'//pkg:test')`, r.repo, r.id)
		if err != nil {
			t.Fatal(err)
		}
	}
	// Wrong repository, head or staging must not attach this comment to the untold first row.
	for _, r := range []struct {
		repo, head string
		staging    uuid.UUID
	}{
		{"acme/widgets", "head", second}, {"acme/other", "head", first}, {"acme/widgets", "other-head", first},
	} {
		_, err := pool.Exec(t.Context(), `insert into merge_bot_tells (repo,number,head,staging,comment_id) values ($1,7,$2,$3,'comment-seven')`, r.repo, r.head, r.staging)
		if err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.DayStagingLeft(t.Context(), "acme/widgets", day.Add(12*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Staging != first || got[0].Told || got[0].CommentID != "" || got[1].Staging != second || !got[1].Told || got[1].CommentID != "comment-seven" {
		t.Fatalf("day/tell identity: %+v", got)
	}
	if got[0].Repo != "acme/widgets" || got[0].Number != 7 || got[0].Head != "head" || got[0].IssueKey != "ACME-7" || got[0].Reason != "own_failure" || got[0].Run != 41 || got[0].Test != "//pkg:test" {
		t.Fatalf("departure state lost: %+v", got[0])
	}
	_, err = pool.Exec(t.Context(), `insert into merge_bot_tells (repo,number,head,staging) values ('acme/widgets',7,'head',$1)`, first)
	if err != nil {
		t.Fatal(err)
	}
	got, err = s.DayStagingLeft(t.Context(), "acme/widgets", day)
	if err != nil || !got[0].Told || got[0].CommentID != "" {
		t.Fatalf("tell without comment: %+v %v", got, err)
	}
	empty, err := s.DayStagingLeft(t.Context(), "acme/none", day)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty read: %#v %v", empty, err)
	}
}

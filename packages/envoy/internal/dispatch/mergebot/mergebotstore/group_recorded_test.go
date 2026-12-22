package mergebotstore_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A group RecordGroup inserts gets one merge_bot.group_recorded on each project that names its
// repository (ACME, its default, and OTHR, by an issue's repository) and on no other (ELSE), quiet,
// with its members by number and the pull request it leaves out behind a lower layer (#11 behind
// #10), its judgement, and no rank or issue key. A later group that leaves nothing out gets one with
// no wait. The controls: a group the store does not insert appends nothing: the same group judged
// again, and the first group replayed after the later one, whose judgement is then stale.
func TestARecordedGroupIsAnEventOfItsRepositorysProjects(t *testing.T) {
	t.Parallel()
	s, pool := openStore(t)
	ctx := t.Context()
	const repo = "cybermonklabs/legion"
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, default_repo) values ('ACME', 'Acme', 'alice', 'cybermonklabs/legion')`,
		`insert into projects (key, name, default_assignee) values ('OTHR', 'Other', 'alice')`,
		`insert into projects (key, name, default_assignee, default_repo) values ('ELSE', 'Else', 'alice', 'cybermonklabs/else')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank, repo)
			values ('OTHR-1', 'OTHR', 1, 'OTHR-1', 'todo', '{"kind":"system","id":"test"}'::jsonb, 'OTHR-1', 'cybermonklabs/legion')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	first := group(t, pool, repo, day.Add(9*time.Hour))
	record(t, s, first)
	again := first
	again.ID, again.PassAt, again.Judgement = newID(t), day.Add(9*time.Hour+time.Minute), storetest.Judgement(t, pool, day.Add(9*time.Hour+time.Minute))
	if recorded, err := s.RecordGroup(ctx, again); err != nil || recorded {
		t.Fatalf("RecordGroup of the same group judged again = %t, %v; want false", recorded, err)
	}
	bare := group(t, pool, repo, day.Add(10*time.Hour))
	bare.LeftOut = nil
	record(t, s, bare)
	if recorded, err := s.RecordGroup(ctx, first); err != nil || recorded {
		t.Fatalf("RecordGroup of the first group after the later one, a stale judgement = %t, %v; want false", recorded, err)
	}

	rows, err := pool.Query(ctx, `select project_key, payload::text, notify from events where type = $1 order by id`,
		mergebotstore.GroupRecordedEventType)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type event struct {
		project string
		payload mergebotstore.GroupRecordedPayload
	}
	var got []event
	for rows.Next() {
		var project, raw string
		var notify bool
		if err := rows.Scan(&project, &raw, &notify); err != nil {
			t.Fatal(err)
		}
		if notify || strings.Contains(raw, "ACME-") || strings.Contains(raw, "OTHER-") || strings.Contains(raw, "rank") {
			t.Errorf("the event on %s notifies (%t) or names a rank or an issue: %s", project, notify, raw)
		}
		var payload mergebotstore.GroupRecordedPayload
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			t.Fatal(err)
		}
		payload.PassAt = payload.PassAt.UTC()
		got = append(got, event{project, payload})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	members := []mergebotstore.GroupRecordedMember{{Number: 7}, {Number: 8}, {Number: 9}}
	waiting := mergebotstore.GroupRecordedPayload{Repo: repo, Group: first.ID, Judgement: first.Judgement, PassAt: first.PassAt.UTC(),
		Mode: string(first.Mode), Members: members, Waits: []mergebotstore.GroupRecordedWait{{Number: 11, Behind: 10}}}
	none := mergebotstore.GroupRecordedPayload{Repo: repo, Group: bare.ID, Judgement: bare.Judgement, PassAt: bare.PassAt.UTC(),
		Mode: string(bare.Mode), Members: members, Waits: []mergebotstore.GroupRecordedWait{}}
	want := []event{{"ACME", waiting}, {"OTHR", waiting}, {"ACME", none}, {"OTHR", none}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the group events are %+v, want %+v", got, want)
	}
}

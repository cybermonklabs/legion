package mergebotstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestRecordGroupWaitsForABusyProjectWithNoConnection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const repo = "acme/widgets"
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, default_repo)
		values ('ACME', 'Acme', 'alice', $1)`, repo); err != nil {
		t.Fatal(err)
	}
	s, waited := mergebotstore.New(database.Pool), group(t, database.Pool, repo, day.Add(9*time.Hour))
	storetest.RequireWaitWithoutConnection(t, database, store.ProjectOwner("ACME"), "the record of a merge group", func(ctx context.Context) error {
		recorded, err := s.RecordGroup(ctx, waited)
		if err == nil && !recorded {
			err = errors.New("the group was not recorded")
		}
		return err
	})
	if got, found, err := s.LastGroup(t.Context(), repo); err != nil || !found || got.ID != waited.ID {
		t.Errorf("LastGroup after the wait = %+v, %t, %v; want %+v", got, found, err, waited)
	}
	var recorded int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where project_key = 'ACME' and type = $1`,
		model.GroupRecordedEventType).Scan(&recorded); err != nil || recorded != 1 {
		t.Errorf("the project holds %d events of the group, %v; want 1", recorded, err)
	}
}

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
	stored := []map[string]int{{"number": 7, "lower": 0}, {"number": 8, "lower": 0}, {"number": 9, "lower": 0}}
	payloadcases.RequireNewest(t, pool, "../../model/testdata/event_payloads/merge_bot.group_recorded-writer.json", map[string]any{
		"repo": repo, "group": first.ID, "judgement": first.Judgement, "pass_at": first.PassAt.UTC(), "members": stored,
		"waits": []map[string]int{{"number": 11, "behind": 10}},
	})
	again := first
	again.ID, again.PassAt, again.Judgement = newID(t), day.Add(9*time.Hour+time.Minute), storetest.Judgement(t, pool, day.Add(9*time.Hour+time.Minute))
	if recorded, err := s.RecordGroup(ctx, again); err != nil || recorded {
		t.Fatalf("RecordGroup of the same group judged again = %t, %v; want false", recorded, err)
	}
	bare := group(t, pool, repo, day.Add(10*time.Hour))
	bare.LeftOut = nil
	record(t, s, bare)
	payloadcases.RequireNewest(t, pool, "../../model/testdata/event_payloads/merge_bot.group_recorded-writer-no-waits.json", map[string]any{
		"repo": repo, "group": bare.ID, "judgement": bare.Judgement, "pass_at": bare.PassAt.UTC(), "mode": bare.Mode, "members": stored,
	})
	if recorded, err := s.RecordGroup(ctx, first); err != nil || recorded {
		t.Fatalf("RecordGroup of the first group after the later one, a stale judgement = %t, %v; want false", recorded, err)
	}

	rows, err := pool.Query(ctx, `select project_key, payload::text, notify from events where type = $1 order by id`,
		model.GroupRecordedEventType)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type event struct {
		project string
		payload model.GroupRecordedPayload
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
		var payload model.GroupRecordedPayload
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			t.Fatal(err)
		}
		payload.PassAt = payload.PassAt.UTC()
		got = append(got, event{project, payload})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	members := []model.GroupRecordedMember{{Number: 7}, {Number: 8}, {Number: 9}}
	waiting := model.GroupRecordedPayload{Repo: repo, Group: first.ID, Judgement: first.Judgement, PassAt: first.PassAt.UTC(),
		Mode: string(first.Mode), Members: members, Waits: []model.GroupRecordedWait{{Number: 11, Behind: 10}}}
	none := model.GroupRecordedPayload{Repo: repo, Group: bare.ID, Judgement: bare.Judgement, PassAt: bare.PassAt.UTC(),
		Mode: string(bare.Mode), Members: members, Waits: []model.GroupRecordedWait{}}
	want := []event{{"ACME", waiting}, {"OTHR", waiting}, {"ACME", none}, {"OTHR", none}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the group events are %+v, want %+v", got, want)
	}
}

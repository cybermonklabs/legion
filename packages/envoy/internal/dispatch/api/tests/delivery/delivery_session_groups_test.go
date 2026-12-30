//go:build testhooks

package delivery_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func recordSessionTitles(t *testing.T, database *store.Store, at time.Time, titles map[string]string) {
	t.Helper()
	ctx := t.Context()
	pool := database.Pool
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('ACME', 'Acme', 'alice') on conflict do nothing`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('ACME-900', 'ACME', 900, 'Titles', 'todo', '{"kind":"system","id":"test"}', 'Z')
			on conflict do nothing`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed titles issue: %v", err)
		}
	}
	sessions := make([]string, 0, len(titles))
	for session := range titles {
		sessions = append(sessions, session)
	}
	slices.Sort(sessions)
	for _, session := range sessions {
		if _, err := pool.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select 'ACME-900', coalesce(max(seq), 0) + 1, 'message.created',
				jsonb_build_object('kind', 'session', 'id', $1::text, 'origin', jsonb_build_object('session_title', $2::text)),
				'{}', false, $3
			from events where issue_key = 'ACME-900'
		`, session, titles[session], at); err != nil {
			t.Fatalf("seed title of %s: %v", session, err)
		}
	}
}

type sessionGroupBody struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Sessions  []string `json:"sessions"`
	CreatedBy struct {
		ID string `json:"id"`
	} `json:"created_by"`
	UpdatedBy struct {
		ID string `json:"id"`
	} `json:"updated_by"`
}

func createSessionGroup(t *testing.T, database *store.Store, name string, sessions ...string) delivery.SessionGroup {
	t.Helper()
	group := delivery.SessionGroup{Name: name, Sessions: sessions}
	if err := database.Pool.QueryRow(t.Context(), `
		with created as (
			insert into delivery_session_groups (name, created_by, updated_by)
			values ($1, '{"kind":"user","id":"alice"}', '{"kind":"user","id":"alice"}') returning id
		), members as (
			insert into delivery_session_group_members (session_id, group_id)
			select named.session_id, created.id from created cross join unnest($2::text[]) named(session_id)
		)
		select id::text from created`, name, sessions).Scan(&group.ID); err != nil {
		t.Fatalf("seed group %q %v: %v", name, sessions, err)
	}
	return group
}

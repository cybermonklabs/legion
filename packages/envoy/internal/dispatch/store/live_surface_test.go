package store

import (
	"context"
	"slices"
	"testing"
)

func init() {
	registerRowSecurityKeyCases("live", liveUndeliveredKeyCases)
}

func liveUndeliveredKeyCases(t *testing.T, database *Store) []rowSecurityKeyCase {
	t.Helper()
	return []rowSecurityKeyCase{{
		Name:   "undelivered-note-source",
		Tables: []string{"outbox_role_undelivered_notes"},
		Seed: func(t *testing.T, database *Store) {
			seedLiveNote(t, database)
		},
		MoveNotApplicable: "An undelivered note keeps its event's issue, whose project identity is fixed; the protection that it copied from its source is a retained snapshot.",
		WriteOld: func(t *testing.T, database *Store) {
			changeRow(t, database, `update outbox_role_undelivered_notes set attempt_count = attempt_count + 1,
				next_attempt_at = now() + interval '1 minute' where role = 'reviewer'`)
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			var project string
			var targets []string
			if err := database.Pool.QueryRow(context.Background(), `select project_key, target_project_keys
				from outbox_role_undelivered_notes where role = 'reviewer'`).Scan(&project, &targets); err != nil {
				t.Fatal(err)
			}
			if project != "HOME" || !slices.Equal(targets, []string{"HOME", "SOURCE"}) {
				t.Fatalf("%s: note project=%s copied=%v; want HOME [HOME SOURCE]", phase, project, targets)
			}
		},
	}}
}

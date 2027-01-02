//go:build testhooks

package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

type failedDelivery struct {
	name, table, where      string
	source, restamp         []string
	pending, fail, inserted string
}

var failedDeliveries = []failedDelivery{
	{
		name: "a direct post", table: "comment_deliveries", where: "t.comment_id = '{id}'",
		source: []string{
			`insert into comments (id, direct_session_id, author, body) values ('{first}', 'reader', '` + agentWrites + `', 'One.')`,
			`insert into comments (id, direct_session_id, author, body, reply_to, replies_to_quote) values ('{id}', 'reader', '` + carolWrites + `', 'Two.', '{first}', 'One.')`,
		},
		restamp:  []string{`update comments set edited_at = now() where id = '{first}'`, `update comments set edited_at = now() where id = '{id}'`},
		pending:  `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state) values ('{id}', 'session:reader', 1, 'btw', 'reader', 'pending')`,
		fail:     `update comment_deliveries set state = 'failed', error = 'Words.', error_author = '{author}' where comment_id = '{id}'`,
		inserted: `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error, error_author) values ('{id}', 'session:reader', 1, 'btw', 'reader', 'failed', 'Words.', '{author}')`,
	},
	{
		name: "a comment", table: "comment_deliveries", where: "t.comment_id = '{id}'",
		source: []string{
			`insert into artifacts (id, session_id, slug, name, kind, created_by) values ('{first}', '{session}', 'notes-{first}', 'Notes', 'file', '` + carolWrites + `')`,
			`insert into comments (id, artifact_id, author, body) values ('{id}', '{first}', '` + carolWrites + `', 'Words.')`,
		},
		restamp:  []string{`update artifacts set name = name where id = '{first}'`, `update comments set body = body where id = '{id}'`},
		pending:  `insert into comment_deliveries (comment_id, target, attempt, delivery, state) values ('{id}', 'session:reader', 1, 'btw', 'pending')`,
		fail:     `update comment_deliveries set state = 'failed', error = 'Words.', error_author = '{author}' where comment_id = '{id}'`,
		inserted: `insert into comment_deliveries (comment_id, target, attempt, delivery, state, error, error_author) values ('{id}', 'session:reader', 1, 'btw', 'failed', 'Words.', '{author}')`,
	},
}

// TestAnErrorTextLeavesADeliveryWaitingForItsSource: a delivery copies the keys of an item that still waits for an agent's
// project, and gets the text of its failure meanwhile. The text adds the project of its own author and finishes nothing, so
// the delivery ends with the keys that it has where the agent was placed first. The control drops the unknown copy.
func TestAnErrorTextLeavesADeliveryWaitingForItsSource(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)
	plant(t, database, "projects", map[string]any{"key": "SEEDC"})
	placeSession(t, database, "placed-first", "SEEDB")
	placeSession(t, database, "another", "SEEDC")
	placeSession(t, database, "reader", "SEEDA")

	at := 0
	run := func(delivery failedDelivery, session, author string, inserted bool) (keys string, waited bool) {
		t.Helper()
		at++
		in := strings.NewReplacer("{first}", fmt.Sprintf("d1000000-0000-4000-8000-%012d", at), "{id}", fmt.Sprintf("d2000000-0000-4000-8000-%012d", at),
			"{session}", session, "{author}", author)
		statements := slices.Concat(delivery.source, []string{delivery.pending, delivery.fail})
		if inserted {
			statements = slices.Concat(delivery.source, []string{delivery.inserted})
		}
		for _, statement := range statements {
			contentExec(t, database, in.Replace(statement))
		}
		if err := database.Pool.QueryRow(t.Context(), "select ("+RowSecurityClasses.unfilledRow(delivery.table, "t")+") and array_position(t.copied_project_keys, null) is not null from "+
			delivery.table+" t where "+in.Replace(delivery.where)).Scan(&waited); err != nil {
			t.Fatal(err)
		}
		placeSession(t, database, session, "SEEDB")
		for _, statement := range append(slices.Clone(delivery.restamp), "update "+delivery.table+" t set state = state where "+delivery.where) {
			contentExec(t, database, in.Replace(statement))
		}
		return storedKeys(t, database, delivery.table, in.Replace(delivery.where)), waited
	}
	authors := []string{carolWrites, strings.ReplaceAll(agentWrites, "{session}", "another")}
	for _, delivery := range failedDeliveries {
		for side, author := range authors {
			for _, inserted := range []bool{false, true} {
				want, _ := run(delivery, "placed-first", author, inserted)
				if !strings.Contains(want, "SEEDB") || strings.Contains(want, "SEEDC") != (side == 1) {
					t.Fatalf("the delivery of %s holds %q beside an agent of SEEDB with a text by %s", delivery.name, want, author)
				}
				session := fmt.Sprintf("late-%s-%d-%t", delivery.name, side, inserted)
				if held, waited := run(delivery, session, author, inserted); !waited || held != want {
					t.Errorf("the failed delivery of %s, inserted as failed: %t, by %s waits for its source: %t, and ends with %q, want %q", delivery.name, inserted, author, waited, held, want)
				}
			}
		}
	}

	for _, delivery := range failedDeliveries {
		stamp, err := RowSecurityClasses.stampSQL(delivery.table)
		if err != nil {
			t.Fatal(err)
		}
		const keeps, drops = "where project is distinct from '')", "where project <> '')"
		if strings.Count(stamp, keeps) != 1 {
			t.Fatalf("the stamp of %s keeps an unknown copy at %d places, want one", delivery.table, strings.Count(stamp, keeps))
		}
		changeRow(t, database, strings.Replace(stamp, keeps, drops, 1))
		for _, inserted := range []bool{false, true} {
			if held, waited := run(delivery, fmt.Sprintf("control-%s-%t", delivery.name, inserted), carolWrites, inserted); waited {
				t.Errorf("control: the delivery of %s, inserted as failed: %t, keeps its unknown copy and ends with %q", delivery.name, inserted, held)
			}
		}
	}
}

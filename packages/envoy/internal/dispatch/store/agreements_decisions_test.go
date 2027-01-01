//go:build testhooks

package store

import (
	"context"
	_ "embed"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const agreementsDecisionsVersion = agreementsVersion + 2

//go:embed testdata/agreements_acts.sql
var agreementActs string

//go:embed testdata/agreements_faults.sql
var agreementFaults string

func openAgreementActs(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	execScript(t, t.Context(), database, "load the acts of both builds", agreementActs+agreementFaults)
	return database
}

func wantNoAgreementFault(t *testing.T, database *Store, when, except string) {
	t.Helper()
	if faults := readText(t, database, `select coalesce(string_agg(fault || ': ' || at, '; '), '') from agreement_faults where at !~ '`+except+`'`); faults != "" {
		t.Errorf("%s: %s", when, faults)
	}
}

func agreementPlaces(t *testing.T, database *Store, block string) string {
	t.Helper()
	return readText(t, database, `select concat_ws(' | ',
		coalesce((select kept_by || ' ' || coalesce(nullif(text_sha256, ''), 'no words') from decision_keeps where block_id = '`+block+`'), 'no old row'),
		coalesce((select string_agg(login, ' ' order by login) from (select distinct on (to_id) to_id as login, asserted from graph_tuples
			where kind = 'kept_by' and from_id like '%#`+block+`' order by to_id, seq desc) link where asserted), 'no link'),
		coalesce((select case when asserted then to_id end from graph_tuples where kind = 'kept_text_sum' and from_id like '%#`+block+`' order by seq desc limit 1), 'no value'))`)
}

func TestAnOlderBuildsAgreementWithADecisionBecomesARow(t *testing.T) {
	t.Parallel()
	database := openAgreementActs(t)
	for _, block := range []string{"d1", "h1"} {
		moments := map[string]string{}
		for _, act := range []struct {
			name, person, agent, want string
			moves                     bool
		}{
			{"a person", "p1", "null", "", true},
			{"an agent with a token", "p2", "'token-a'", "token-a", true},
			{"an agent with a session", "p3", "'session-a'", "session-a", true},
			{"an agent after the person", "p1", "'session-a'", "", false},
			{"another agent after an agent", "p3", "'token-b'", "token-b", false},
			{"the person after an agent", "p2", "null", "", true},
		} {
			contentExec(t, database, fmt.Sprintf(`select older_agrees(1, '%s', '%s', 'A', %s)`, block, act.person, act.agent))
			held := `select %s from agreements where login = '` + act.person + `' and block_id = '` + block + `'`
			if maker := readText(t, database, fmt.Sprintf(held, `coalesce(token_id, session, '')`)); maker != act.want {
				t.Errorf("%s on %s: the agreement names the agent %q, want %q", act.name, block, maker, act.want)
			}
			moment := readText(t, database, fmt.Sprintf(held, `agreed_at::text`))
			if moved := moment != moments[act.person]; moved != act.moves {
				t.Errorf("%s on %s: the agreement goes from %q to %q, want a new time: %t", act.name, block, moments[act.person], moment, act.moves)
			}
			moments[act.person] = moment
			wantNoAgreementFault(t, database, act.name+" on "+block, "^$")
		}
	}
}

type agreementStep struct{ act, block, places string }

func followAgreementSteps(t *testing.T, database *Store, what string, steps []agreementStep) {
	t.Helper()
	for index, step := range steps {
		contentExec(t, database, "select "+step.act)
		when := fmt.Sprintf("%s, step %d, %s", what, index+1, step.act)
		if places := agreementPlaces(t, database, step.block); places != step.places {
			t.Errorf("%s leaves the old places as %q, want %q", when, places, step.places)
		}
		wantNoAgreementFault(t, database, when, "^$")
	}
}

func TestTheOldPlacesFollowTheWordsLastAgreedWith(t *testing.T) {
	t.Parallel()
	database := openAgreementActs(t)
	const nobody = "no old row | no link | no value"
	followAgreementSteps(t, database, "each take-back", []agreementStep{
		{`older_agrees(1, 'd1', 'p1', 'A', null)`, "d1", "p1 A | p1 | A"},
		{`older_agrees(1, 'd1', 'p2', 'A', 'session-a')`, "d1", "p2 A | p2 | A"},
		{`newer_agrees(1, 'd1', 'p3', 'A', null)`, "d1", "p3 A | p3 | A"},
		{`takes_back(1, 'd1', 'p3', null)`, "d1", "p2 A | p2 | A"},
		{`takes_back(1, 'd1', 'p1', 'session-b')`, "d1", "p2 A | p2 | A"},
		{`takes_back(1, 'd1', 'p2', null)`, "d1", "p1 A | p1 | A"},
		{`takes_back(1, 'd1', 'p1', null)`, "d1", nobody},
	})
	followAgreementSteps(t, database, "words that come back", []agreementStep{
		{`older_agrees(1, 'd2', 'p1', 'A', null)`, "d2", "p1 A | p1 | A"},
		{`older_agrees(1, 'd2', 'p1', 'B', null)`, "d2", "p1 B | p1 | B"},
		{`older_agrees(1, 'd2', 'p1', 'A', null)`, "d2", "p1 A | p1 | A"},
		{`newer_agrees(1, 'd2', 'p1', 'B', null)`, "d2", "p1 B | p1 | B"},
		{`newer_agrees(1, 'd2', 'p1', 'A', null)`, "d2", "p1 A | p1 | A"},
		{`newer_agrees(1, 'd2', 'p2', 'A', null)`, "d2", "p2 A | p2 | A"},
		{`older_agrees(1, 'd2', 'p1', 'A', null)`, "d2", "p2 A | p2 | A"},
	})
	followAgreementSteps(t, database, "a take-back of other words", []agreementStep{
		{`older_agrees(1, 'd3', 'p1', 'A', null)`, "d3", "p1 A | p1 | A"},
		{`newer_agrees(1, 'd3', 'p2', 'A', null)`, "d3", "p2 A | p2 | A"},
		{`newer_agrees(1, 'd3', 'p3', 'B', null)`, "d3", "p3 B | p3 | B"},
		{`takes_back(1, 'd3', 'p2', null)`, "d3", "p3 B | p3 | B"},
	})
	builds := []string{"older", "newer"}
	for _, agent := range builds {
		for _, other := range builds {
			for _, person := range builds {
				followAgreementSteps(t, database, "an agent on the "+agent+", another person on the "+other+" and the person on the "+person, []agreementStep{
					{agent + `_agrees(1, 'd4', 'p1', 'A', 'session-a')`, "d4", "p1 A | p1 | A"},
					{other + `_agrees(1, 'd4', 'p2', 'A', null)`, "d4", "p2 A | p2 | A"},
					{person + `_agrees(1, 'd4', 'p1', 'A', null)`, "d4", "p1 A | p1 | A"},
					{agent + `_agrees(1, 'd4', 'p1', 'A', 'session-b')`, "d4", "p1 A | p1 | A"},
					{`takes_back(1, 'd4', 'p1', null)`, "d4", "p2 A | p2 | A"},
					{`takes_back(1, 'd4', 'p2', null)`, "d4", nobody},
				})
			}
		}
	}
	followAgreementSteps(t, database, "an agreement without words", []agreementStep{
		{`older_restores(1, 'd5', 'p4', '2026-12-01')`, "d5", "p4 no words | p4 | no value"},
		{`newer_agrees(1, 'd5', 'p1', 'A', null)`, "d5", "p1 A | p1 | A"},
		{`newer_agrees(1, 'd6', 'p1', 'A', null)`, "d6", "p1 A | p1 | A"},
		{`older_restores(1, 'd6', 'p4', '2026-12-01')`, "d6", "p1 A | p1 | A"},
	})
	followAgreementSteps(t, database, "two texts taken back at once", []agreementStep{
		{`newer_agrees(1, 'd7', 'p1', 'A', null)`, "d7", "p1 A | p1 | A"},
		{`newer_agrees(1, 'd7', 'p1', 'B', null)`, "d7", "p1 B | p1 | B"},
		{`takes_back(1, 'd7', 'p1', null)`, "d7", nobody},
	})
	followAgreementSteps(t, database, "one agent after another", []agreementStep{
		{`newer_agrees(1, 'd9', 'p1', 'A', 'session-a')`, "d9", "p1 A | p1 | A"},
		{`newer_agrees(1, 'd9', 'p1', 'A', 'token-b')`, "d9", "p1 A | p1 | A"},
		{`newer_agrees(1, 'd9', 'p1', 'A', null)`, "d9", "p1 A | p1 | A"},
	})
	followAgreementSteps(t, database, "a heading", []agreementStep{
		{`older_agrees(2, 'h1', 'p1', 'A', null)`, "h1", "p1 A | no link | no value"},
		{`newer_agrees(2, 'h1', 'p2', 'A', 'session-a')`, "h1", "p2 A | no link | no value"},
		{`takes_back(2, 'h1', 'p1', null)`, "h1", "p2 A | no link | no value"},
	})
	if nodes := countRowSecurityRows(t, database, "graph_nodes", "kind = 'person' and id = 'p9'"); nodes != 0 {
		t.Fatalf("p9 has %d nodes before they agree", nodes)
	}
	followAgreementSteps(t, database, "a person without a node", []agreementStep{{`newer_agrees(2, 'd8', 'p9', 'A', 'token-a')`, "d8", "p9 A | p9 | A"}})
	contentWant(t, database, `select concat_ws(' ', supertag, visibility, state, attributes, made_by, source_event, made_at = (select agreed_at from agreements where login = 'p9'))
		from graph_nodes where kind = 'person' and id = 'p9'`, `person project live {} {"id": "p9", "act": {"token_id": "token-a"}, "kind": "user"} 0 t`)

	changeRow(t, database, `delete from events where issue_key = 'PP-2'; delete from artifacts where issue_key = 'PP-2'; delete from wanted where artifact_id not in (select id from artifacts)`)
	wantNoAgreementFault(t, database, "a deleted document", "^$")
	for _, table := range []string{"agreements", "decision_keeps"} {
		if rows := countRowSecurityRows(t, database, table, "artifact_id not in (select id from artifacts where issue_key = 'PP-1')"); rows != 0 {
			t.Errorf("the deleted document leaves %d rows of %s", rows, table)
		}
	}
}

func TestTwoBuildsAgreeAtOnce(t *testing.T) {
	t.Parallel()
	const connections, rounds, actsOfARound = 8, 8, 50
	for name, acts := range map[string][]string{"both builds": {"older", "newer", "back"}, "the newer alone": {"newer", "back"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := openAgreementActs(t)
			seed := uint64(time.Now().UnixNano())
			t.Logf("the acts come from the seed %d", seed)
			random := rand.New(rand.NewPCG(seed, 0))
			clients := make([]*pgx.Conn, connections)
			for index := range clients {
				client, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig)
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close(context.WithoutCancel(t.Context()))
				clients[index] = client
			}
			several := 0
			for round := range rounds {
				queue := make(chan string, actsOfARound)
				for range actsOfARound {
					block := []string{"d1", "d2", "h1", "h2"}[random.IntN(4)]
					person, words, agent := 1+random.IntN(4), []string{"A", "B", "C"}[random.IntN(3)], []string{"null", "'session-a'", "'token-a'"}[random.IntN(3)]
					if act := acts[random.IntN(len(acts))]; act == "back" {
						queue <- fmt.Sprintf(`select takes_back(1, '%s', 'p%d', %s)`, block, person, agent)
					} else {
						queue <- fmt.Sprintf(`select %s_agrees(1, '%s', 'p%d', '%s', %s)`, act, block, person, words, agent)
					}
				}
				close(queue)
				var group errgroup.Group
				for _, client := range clients {
					group.Go(func() error {
						for act := range queue {
							if _, err := client.Exec(t.Context(), act); err != nil {
								return fmt.Errorf("%s: %w", act, err)
							}
						}
						return nil
					})
				}
				if err := group.Wait(); err != nil {
					t.Fatalf("round %d of the seed %d: %v", round+1, seed, err)
				}
				wantNoAgreementFault(t, database, fmt.Sprintf("after round %d of the seed %d", round+1, seed), "^$")
				several += countRowSecurityRows(t, database, "decision_keeps", "(select count(distinct login) from agreements g where g.block_id = t.block_id) > 1")
			}
			if several == 0 {
				t.Errorf("no decision had two people at the end of a round of the seed %d, so the acts show nothing", seed)
			}
		})
	}
}

func migrateAgreementsSaying(t *testing.T, database *Store) []string {
	t.Helper()
	config := database.Pool.Config().ConnConfig.Copy()
	var warned []string
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		if notice.Severity == "WARNING" {
			warned = append(warned, notice.Message)
		}
	}
	runner, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer runner.Close(context.WithoutCancel(t.Context()))
	for _, migration := range shippedMigrations(t) {
		if migration.Version < agreementsVersion || migration.Version > agreementsDecisionsVersion {
			continue
		}
		if err := pgx.BeginFunc(t.Context(), runner, func(tx pgx.Tx) error {
			for _, statement := range pgmigrate.Statements(migration.SQL) {
				if _, err := tx.Exec(t.Context(), statement); err != nil {
					return fmt.Errorf("%.80s: %w", statement, err)
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("%s: %v", migration.Name, err)
		}
	}
	return warned
}

func openStoredAgreements(t *testing.T, acts ...string) *Store {
	t.Helper()
	database := openMigratedTestStore(t, agreementsVersion-1)
	execScript(t, t.Context(), database, "load the acts of the older build", agreementActs)
	for _, act := range acts {
		contentExec(t, database, act)
	}
	return database
}

const bothLinksStand = `delete from graph_tuples where kind = 'kept_by' and not asserted`

func TestTheMigrationCarriesEachStoredAgreement(t *testing.T) {
	t.Parallel()
	database := openStoredAgreements(t,
		`select older_agrees(1, 'd1', 'p1', 'A', null)`,
		`select older_agrees(1, 'd2', 'p1', 'A', 'session-a')`,
		`select older_agrees(2, 'h1', 'p3', 'A', 'token-a')`,
		`select older_agrees(1, 'd5', 'p1', 'A', null)`,
		`select older_agrees(1, 'd5', 'p2', 'A', 'session-a')`,
		`select older_agrees(1, 'd6', 'p1', 'A', 'session-a')`,
		`select older_agrees(1, 'd6', 'p2', 'B', null, 2)`,
		bothLinksStand,
		`select older_restores(1, 'd3', 'p4', '2026-12-01')`,
		`insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by) select id, 'd4', 'A', 1, 'p5' from artifacts where issue_key = 'PP-1'`,
	)
	const places = `select jsonb_agg(to_jsonb(k) - 'project_key' - 'owner' - 'parties' order by artifact_id, block_id)::text || (select string_agg(distinct on_text, ' ') from (
		select from_id || to_id as on_text from graph_tuples where kind = 'kept_text_sum' and asserted) value) from decision_keeps k`
	before := readText(t, database, places)
	moments := readText(t, database, `select string_agg(concat_ws(' ', actor ->> 'id', payload ->> 'block_id', payload ->> 'changed_version', created_at), ', ' order by created_at) from events where type = 'decision.kept'`)
	warned := migrateAgreementsSaying(t, database)
	execScript(t, t.Context(), database, "load the faults", agreementFaults)

	if after := readText(t, database, places); after != before {
		t.Errorf("the migration changes the old rows or the values from\n%s\nto\n%s", before, after)
	}
	if after := readText(t, database, `select string_agg(concat_ws(' ', login, block_id, changed_version, agreed_at), ', ' order by agreed_at) from agreements where block_id <> 'd3'`); after != moments {
		t.Errorf("the agreements have the people and times\n%s\nwant those of the events\n%s", after, moments)
	}
	contentWant(t, database, `select concat_ws(' ', login, changed_version, agreed_at = '2026-12-01') from agreements where block_id = 'd3'`, "p4 3 t")
	contentWant(t, database, `select count(*)::text from agreements where project_key is distinct from 'PP' or owner is not null`, "0")
	wantNoAgreementFault(t, database, "after the migration", "d4")
	if !slices.ContainsFunc(warned, func(message string) bool {
		return strings.Contains(message, "/d4: no link and no event says who agreed")
	}) {
		t.Errorf("the database warns %q, want the old row that says not who agreed", warned)
	}
	if rows := countRowSecurityRows(t, database, "agreements", "block_id = 'd4'"); rows != 0 {
		t.Errorf("a row that says not who agreed becomes %d agreements", rows)
	}
}

const linksLeaveOutTheirWriter = `
	alter table graph_tuples alter column who drop not null;
	create function leave_out_writer() returns trigger language plpgsql as $$ begin
		if new.source_event <> 0 then new.who := null; end if;
		return new;
	end $$;
	create trigger leave_out_writer before insert on graph_tuples for each row execute function leave_out_writer();
	create function take_own_time() returns trigger language plpgsql as $$ begin
		new.created_at := new.created_at + interval '1 millisecond';
		return new;
	end $$;
	create trigger take_own_time before insert on events for each row execute function take_own_time();`

func TestALinkWithoutAWriterTakesTheOneOfItsEvent(t *testing.T) {
	t.Parallel()
	const makers = `select coalesce(string_agg(concat_ws(' ', login, token_id, session), ', ' order by login), 'nobody') from agreements where block_id = 'd1'`
	const standing = `select count(*)::text from graph_tuples where kind = 'kept_by' and to_id = 'p2' and asserted`
	acts := []string{`select older_agrees(1, 'd1', 'p1', 'A', 'token-a')`, `select older_agrees(1, 'd1', 'p2', 'A', 'session-b')`}
	t.Run("on a write beside this release", func(t *testing.T) {
		t.Parallel()
		database := openAgreementActs(t)
		execScript(t, t.Context(), database, "leave the writer out", linksLeaveOutTheirWriter)
		for _, act := range acts {
			contentExec(t, database, act)
		}
		contentWant(t, database, makers, "p1 token-a, p2 session-b")
		contentWant(t, database, standing, "1")
		wantNoAgreementFault(t, database, "after both writes", "^$")
	})
	t.Run("in the migration", func(t *testing.T) {
		t.Parallel()
		database := openStoredAgreements(t)
		execScript(t, t.Context(), database, "leave the writer out", linksLeaveOutTheirWriter)
		for _, act := range append(slices.Clone(acts), bothLinksStand) {
			contentExec(t, database, act)
		}
		migrateAgreementsSaying(t, database)
		execScript(t, t.Context(), database, "load the faults", agreementFaults)
		contentWant(t, database, makers, "p1 token-a, p2 session-b")
		contentWant(t, database, standing, "1")
		wantNoAgreementFault(t, database, "after the migration", "^$")
	})
}

func TestTheMigrationCountsTheAgreementsLostBefore(t *testing.T) {
	t.Parallel()
	replaced := []string{
		`select older_agrees(1, 'd1', 'p1', 'A', null)`, `select older_agrees(1, 'd1', 'p2', 'A', null)`,
		`select older_agrees(1, 'd2', 'p1', 'A', null)`, `select older_agrees(1, 'd2', 'p1', 'A', 'session-a')`,
	}
	for _, test := range []struct {
		name string
		acts []string
		lost int
	}{
		{"two people, and a person and then their agent", replaced, 2},
		{"the same where both links stand", append(slices.Clone(replaced), bothLinksStand), 1},
		{"one person with the same words at two versions", []string{`select older_agrees(1, 'd1', 'p1', 'A', null)`, `select older_agrees(1, 'd1', 'p1', 'A', null, 2)`}, 0},
		{"no event", []string{`select older_restores(1, 'd1', 'p4', '2026-12-01')`}, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			warned := migrateAgreementsSaying(t, openStoredAgreements(t, test.acts...))
			if want := fmt.Sprintf("agreements with a decision that an older build lost before: %d", test.lost); !slices.Contains(warned, want) {
				t.Errorf("the migration warns %q, want %q", warned, want)
			}
		})
	}
}

func triggersThatPassOverAnAgreement(t *testing.T) map[string][]string {
	t.Helper()
	database := openAgreementActs(t)
	tx, _ := beginTitlesWrite(t, database, "agreements of both builds")
	for _, statement := range []string{
		`select older_agrees(1, 'd1', 'p1', 'A', null)`, `select older_agrees(1, 'd1', 'p1', 'A', 'session-a')`, `select newer_agrees(1, 'd1', 'p2', 'B', null)`,
		`set constraints all immediate`, `select set_config('dispatch.agreements_states', 'on', true)`,
	} {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var idle []string
	for relation, rows := range map[string]string{
		"decision_keeps": `select * from decision_keeps`,
		"graph_nodes":    `select * from graph_nodes where kind = 'person'`,
		"graph_tuples":   `select * from graph_tuples where source_event = 0`,
	} {
		found, err := tx.Query(t.Context(), `select tgname, pg_get_triggerdef(oid) from pg_trigger
			where not tgisinternal and tgdeferrable and tgrelid = $1::regclass and tgtype & 20 <> 0`, relation)
		if err != nil {
			t.Fatalf("read the commit-time triggers of %s: %v", relation, err)
		}
		triggers, err := pgx.CollectRows(found, pgx.RowToStructByPos[struct{ Name, Definition string }])
		if err != nil {
			t.Fatalf("read the commit-time triggers of %s: %v", relation, err)
		}
		for _, trigger := range triggers {
			condition := triggerCondition.FindStringSubmatch(trigger.Definition)
			if condition == nil {
				continue
			}
			var written, started int
			if err := tx.QueryRow(t.Context(), `select count(*), count(*) filter (where `+condition[1]+`) from (`+rows+`) "new"`).Scan(&written, &started); err != nil {
				t.Fatalf("ask the condition of %s of what an agreement writes: %v", trigger.Name, err)
			}
			if written == 0 {
				t.Fatalf("an agreement writes no row of %s, so the condition of %s says nothing", relation, trigger.Name)
			}
			if started == 0 {
				idle = append(idle, relation+"."+trigger.Name)
			}
		}
	}
	return map[string][]string{"agreements.agreements_state_old_decision_written": idle, "agreements.agreements_state_old_decision_removed": idle}
}

func TestTheOldPlacesFollowAnOlderBuildBeforeACommitLocksAPerson(t *testing.T) {
	t.Parallel()
	database := openAgreementActs(t)
	seedPersonNodeOwners(t, database)
	contentExec(t, database, `select older_agrees(1, 'd1', 'alice', 'A', null)`)
	execScript(t, t.Context(), database, "note what the commit does", `
		create table planted_order (place bigint generated always as identity, act text not null);
		create function planted_note() returns trigger language plpgsql as $$ begin insert into planted_order (act) values (tg_argv[0]); return null; end $$;
		create trigger planted_agreement after insert on graph_tuples for each row when (new.kind = 'kept_by' and new.source_event = 0) execute function planted_note('link');
		create trigger planted_person after insert or update on person_nodes for each row execute function planted_note('person')`)
	save, _ := beginTies(t, database, "a save that ties a comment and then agrees", []any{"comment", nodeOnIssue, "authored_by", "alice", true})
	if _, err := save.Exec(t.Context(), `select older_agrees(1, 'd1', 'alice', 'A', 'session-a')`); err != nil {
		t.Fatalf("agree on the older build for the person: %v", err)
	}
	if err := save.Commit(t.Context()); err != nil {
		t.Fatalf("commit the save: %v", err)
	}
	wantNoAgreementFault(t, database, "after the save", "^$")
	if acts := readText(t, database, `select string_agg(distinct act, ' ' order by act) from planted_order`); acts != "link person" {
		t.Fatalf("the commit did %q, want it to set the link again and to lock the person", acts)
	}
	if last := readText(t, database, `select act from planted_order order by place desc limit 1`); last != "person" {
		t.Error("the commit sets the old places after it has locked the person, so a save that holds them and waits for the person would deadlock with it")
	}
}

func TestOnlyFourFunctionsNameTheOldTable(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	contentWant(t, database, `select string_agg(proname, ' ' order by proname) from pg_proc where pronamespace = 'public'::regnamespace and prosrc ~ 'decision_keeps'`,
		"agreements_state_old_decision artifacts_row_security_propagate decision_keeps_make_agreement decision_keeps_row_security_stamp")
	contentWant(t, database, `select count(*)::text from pg_proc where pronamespace = 'public'::regnamespace and prosrc ~ 'answer_agreements'`, "0")
	contentWant(t, database, `select count(*)::text from pg_views where schemaname = 'public' and definition ~ 'decision_keeps|answer_agreements'`, "0")
	contentWant(t, database, `select count(*)::text from pg_policies where tablename <> 'decision_keeps' and concat(qual, with_check) ~ 'decision_keeps|answer_agreements'`, "0")
}

func TestADocumentGoesInTheTransactionOfAnAgreement(t *testing.T) {
	t.Parallel()
	for _, build := range []string{"older", "newer"} {
		t.Run(build, func(t *testing.T) {
			t.Parallel()
			database := openAgreementActs(t)
			if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
				for _, statement := range []string{
					`select ` + build + `_agrees(2, 'd1', 'p1', 'A', null)`, `delete from events where issue_key = 'PP-2'`,
					`delete from graph_tuples where from_kind = 'block'`, `delete from artifacts where issue_key = 'PP-2'`,
				} {
					if _, err := tx.Exec(t.Context(), statement); err != nil {
						return fmt.Errorf("%s: %w", statement, err)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			contentWant(t, database, `select concat_ws(' ', (select count(*) from agreements), (select count(*) from decision_keeps), (select count(*) from graph_tuples where from_kind = 'block'))`, "0 0 0")
		})
	}
}

func TestAKeyWriteAndATakeBackDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const keyWrite = `update artifacts set name = name where issue_key = 'PP-1'`
	for name, act := range map[string]string{
		"an agreement": `select newer_agrees(1, 'd1', 'p3', 'A', null)`,
		"a take-back":  `select takes_back(1, 'd1', 'p1', null)`,
	} {
		for _, order := range [][2]string{{keyWrite, act}, {act, keyWrite}} {
			t.Run(name+" beside a key write, first "+strings.Fields(order[0])[0], func(t *testing.T) {
				t.Parallel()
				database := openAgreementActs(t)
				contentExec(t, database, `select newer_agrees(1, 'd1', 'p1', 'A', null), newer_agrees(1, 'd1', 'p2', 'A', null)`)
				beginKeyFills(t, database)
				contentExec(t, database, `insert into key_fills (table_name, started_at) select unnest(array['agreements', 'decision_keeps']), now() on conflict (table_name) do nothing`)
				for _, table := range []string{"artifacts", "agreements", "decision_keeps"} {
					forgetKeys(t, database, table, "true")
				}
				ctx := t.Context()
				begin := func() pgx.Tx {
					t.Helper()
					conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = conn.Close(context.WithoutCancel(ctx)) })
					tx, err := conn.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					return tx
				}
				first, second := begin(), begin()
				if _, err := first.Exec(ctx, order[0]); err != nil {
					t.Fatal(err)
				}
				ended := startRowSecurityStatement(t, ctx, second, order[1])
				answer, early := awaitBlockedBy(t, database, first.Conn().PgConn().PID(), second.Conn().PgConn().PID(), ended)
				if err := first.Commit(ctx); err != nil {
					t.Fatalf("%s: %v", order[0], err)
				}
				if !early {
					answer = testwait.Receive(t, "the second write to end after the first committed", ended)
				}
				if answer == nil {
					answer = second.Commit(ctx)
				}
				if answer != nil {
					t.Fatalf("%s: %v", order[1], answer)
				}
				wantNoAgreementFault(t, database, "after both", "^$")
				contentWant(t, database, `select count(*)::text from agreements where project_key is distinct from 'PP'`, "0")
			})
		}
	}
}

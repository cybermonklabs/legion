//go:build testhooks

package store

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestContentRowSecurityMigrationMatchesRegistry compares each generated migration with what the registry renders.
func TestContentRowSecurityMigrationMatchesRegistry(t *testing.T) {
	rendered := map[string]bool{}
	matchRequestRules(t, rendered)
	posts, err := RowSecurityDirectPostMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range posts {
		path := "migrations/" + migration.Name + ".up.sql"
		rendered[path] = true
		matchContentMigration(t, path, migration.Up)
	}
	requireNoOtherContentFile(t, rendered)
	for name, render := range map[string]func() (string, error){
		"20270101140020_direct_post_stamps":           RowSecurityDirectPostStampsSQL,
		"20270101140050_direct_post_lookups":          RowSecurityDirectPostLookupsSQL,
		"20270101160000_going_rows_closed":            RowSecurityClosedRowsSQL,
		replyPreviewKeysMigration:                     RowSecurityReplyPreviewsSQL,
		"20270102002800_comment_act_tables":           RowSecurityCommentActTablesSQL,
		RowSecurityClasses[threadFollows].Leaving:     func() (string, error) { return RowSecurityLeavingSQL(RowSecurityClasses[threadFollows].Leaving) },
		RowSecurityClasses["user_agent_read"].Leaving: func() (string, error) { return RowSecurityLeavingSQL(RowSecurityClasses["user_agent_read"].Leaving) },
		RowSecurityClasses[askSnoozes].Leaving:        func() (string, error) { return RowSecurityLeavingSQL(RowSecurityClasses[askSnoozes].Leaving) },
		dismissedConversationsLeave:                   func() (string, error) { return RowSecurityLeavingSQL(dismissedConversationsLeave) },
	} {
		sql, err := render()
		if err != nil {
			t.Fatal(err)
		}
		matchContentMigration(t, "migrations/"+name+".up.sql", sql)
	}
	leaving, err := leavingMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range leaving {
		matchContentMigration(t, "migrations/"+migration.Name+".up.sql", migration.Up)
	}
	for _, stage := range []struct {
		name string
		up   func() (string, error)
		down func() (string, error)
	}{
		{"20261231001709_document_blocks_left_to_fill", RowSecurityLeftToFillSQL, RowSecurityLeftToFillDownSQL},
		{"20261231060000_one_plan", RowSecurityOnePlanSQL, RowSecurityOnePlanDownSQL},
		{"20261231093547_role_failed_event_keys", RowSecurityRoleFailedSQL, RowSecurityRoleFailedDownSQL},
		{"20261231231143_primary_key_stamp_read", RowSecurityPrimaryKeyReadSQL, RowSecurityPrimaryKeyReadDownSQL},
		{"20270101090000_messages_reach_unseen_agents", RowSecurityUnseenReadersSQL, RowSecurityUnseenReadersDownSQL},
		{checkInEventsMigration, RowSecurityCheckInEventsSQL, RowSecurityCheckInEventsDownSQL},
		{"20270101125500_insert_pass", RowSecurityInsertPassSQL, RowSecurityInsertPassDownSQL},
		{milestoneEventsMigration, RowSecurityMilestoneEventsSQL, RowSecurityMilestoneEventsDownSQL},
		{claimPlanEventsMigration, rowSecurityClaimPlanEventsSQL, rowSecurityClaimPlanEventsDownSQL},
		{claimStepEventsMigration, rowSecurityClaimStepEventsSQL, rowSecurityClaimStepEventsDownSQL},
		{RowSecurityClasses["ask_followers"].Leaving, func() (string, error) { return RowSecurityLeavingSQL(RowSecurityClasses["ask_followers"].Leaving) }, RowSecurityFollowersAndFramesReturnSQL},
	} {
		for _, direction := range []string{"up", "down"} {
			render := stage.up
			if direction == "down" {
				render = stage.down
			}
			sql, err := render()
			if err != nil {
				t.Fatal(err)
			}
			matchContentMigration(t, "migrations/"+stage.name+"."+direction+".sql", sql)
		}
	}
	matchCheckInRowSecurity(t)
	matchUserAgentsRowSecurity(t)
}

func matchUserAgentsRowSecurity(t *testing.T) {
	t.Helper()
	const path = "migrations/" + userAgentsMigration + ".up.sql"
	before, rest, started := strings.Cut(heldMigration(t, path), userAgentsRowSecurityStart)
	_, after, ended := strings.Cut(rest, userAgentsRowSecurityEnd)
	if !started || !ended {
		t.Fatalf("%s lacks a line that starts or ends its generated part", path)
	}
	protection, err := userAgentsRowSecuritySQL()
	if err != nil {
		t.Fatal(err)
	}
	matchContentMigration(t, path, before+userAgentsRowSecurityStart+protection+userAgentsRowSecurityEnd+after)
}

func matchCheckInRowSecurity(t *testing.T) {
	t.Helper()
	const path = "migrations/" + checkInTableMigration + ".up.sql"
	written, _, found := strings.Cut(heldMigration(t, path), checkInRowSecurityStart)
	if !found {
		t.Fatalf("%s has no start of its generated project protection", path)
	}
	protection, err := checkInRowSecuritySQL()
	if err != nil {
		t.Fatal(err)
	}
	matchContentMigration(t, path, written+checkInRowSecurityStart+protection+checkInKeyFillDone)
}

func requireNoOtherContentFile(t *testing.T, rendered map[string]bool) {
	t.Helper()
	var files fs.FS = migrationFiles
	if *updateContentRowSecurity {
		files = os.DirFS(".")
	}
	var held []string
	for _, step := range []string{contentPolicies.Step, directPostColumns.Step, directPostPolicies.Step} {
		found, err := fs.Glob(files, "migrations/*_"+step+"*.up.sql")
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, found...)
	}
	for _, path := range held {
		if rendered[path] {
			continue
		}
		if !*updateContentRowSecurity {
			t.Errorf("%s has no renderer. A migration that main holds stays: keep its renderer. Only a file that no release has can be removed, with -tags testhooks -run '^%s$' -update-content-row-security", path, t.Name())
		} else if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

const stampFileParts = 4

// TestTheReleaseBeforeWritesAfterEachFileOfTheStampsPart1 to Part4: its servers write while the files are applied, and they
// name no key. A new row and a changed older one get the project of their issue. The guards of a comment wait for the
// copy of the older messages, which the release before makes, so the test records that copy as done. The parts divide the
// files, since each landing adds some and a test has 60 s.
func TestTheReleaseBeforeWritesAfterEachFileOfTheStampsPart1(t *testing.T) {
	writeAfterEachFileOfTheStamps(t, 0)
}

func TestTheReleaseBeforeWritesAfterEachFileOfTheStampsPart2(t *testing.T) {
	writeAfterEachFileOfTheStamps(t, 1)
}

func TestTheReleaseBeforeWritesAfterEachFileOfTheStampsPart3(t *testing.T) {
	writeAfterEachFileOfTheStamps(t, 2)
}

func TestTheReleaseBeforeWritesAfterEachFileOfTheStampsPart4(t *testing.T) {
	writeAfterEachFileOfTheStamps(t, 3)
}

func writeAfterEachFileOfTheStamps(t *testing.T, part int) {
	t.Helper()
	const first, want = 20261229080204, "SEEDA SEEDB"
	last := migrationBefore(t, first)
	database := openMigratedTestStore(t, last)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedContentProjects(t, database)
	write := func(body string) {
		changeRow(t, database, `insert into messages (issue_key, author, body) values ('KEYCASE-1', '{"kind":"user","id":"carol"}', $1)`, body)
		changeRow(t, database, `insert into comments (issue_key, author, body) values ('KEYCASE-2', '{"kind":"user","id":"dave"}', $1)`, body)
	}
	keys := func(body string) string {
		t.Helper()
		var held string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(m.project_key, 'none') || ' ' || coalesce(c.project_key, 'none')
			from messages m join comments c on c.body = m.body and c.id <> m.id where m.body = $1`, body).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	write("older")
	files := slices.DeleteFunc(slices.Clone(shippedMigrations(t)), func(file pgmigrate.Migration) bool { return file.Version < first })
	from, to := part*len(files)/stampFileParts, (part+1)*len(files)/stampFileParts
	copied := func(through int) {
		if last < itemsFactsCorrected && through >= itemsFactsCorrected {
			before := migrationBefore(t, itemsFactsCorrected)
			migrateAbove(t, database, last, before)
			last = before
			changeRow(t, database, `update moved_posts_copy set done = true`)
		}
	}
	if from > 0 {
		copied(files[from-1].Version)
		migrateAbove(t, database, last, files[from-1].Version)
		last = files[from-1].Version
	}
	for _, migration := range files[from:to] {
		copied(migration.Version)
		migrateAbove(t, database, last, migration.Version)
		last = migration.Version
		write(migration.Name)
		changeRow(t, database, `update messages set edited_at = now() where body = 'older'`)
		changeRow(t, database, `update comments set edited_at = now() where body = 'older'`)
		for _, body := range []string{migration.Name, "older"} {
			if held := keys(body); held != want {
				t.Errorf("after %s the message and the comment %q hold %s, want %s", migration.Name, body, held, want)
			}
		}
	}
}

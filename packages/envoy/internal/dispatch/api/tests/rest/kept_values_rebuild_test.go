//go:build testhooks

package rest_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func fillRebuildKeptValues(t *testing.T, database *store.Store) {
	t.Helper()
	for _, fill := range []struct {
		cursor string
		run    func(context.Context) (int64, error)
	}{
		{"agent_activity_fill", database.FillAgentProjection},
		{"user_agent_unread_fill", database.FillUserAgentUnread},
	} {
		if _, err := fill.run(testwait.Context(t)); err != nil {
			t.Fatalf("run the release fill for %s: %v", fill.cursor, err)
		}
		apitest.RequireFillCursorEmpty(t, database, fill.cursor)
	}
}

func prepareKeptValuesRebuild(t *testing.T, runner apitest.FrozenRunner) {
	t.Helper()
	const readme, heading = "../../../store/README.md", "### Rebuild after writes that skipped triggers"
	text, err := os.ReadFile(readme)
	if err != nil {
		t.Fatalf("read the store's rebuild statements: %v", err)
	}
	_, section, found := strings.Cut(string(text), "\n"+heading+"\n")
	if !found {
		t.Fatalf("%s has no section %q", readme, heading)
	}
	section, _, _ = strings.Cut(section, "\n#")
	_, block, opened := strings.Cut(section, "\n```sql\n")
	statements, _, closed := strings.Cut(block, "\n```\n")
	if !opened || !closed {
		t.Fatalf("%s's section %q has no closed sql block", readme, heading)
	}
	if strings.TrimSpace(statements) == "" {
		t.Fatalf("%s's section %q has an empty sql block", readme, heading)
	}
	for statement := range strings.SplitSeq(statements, ";") {
		if strings.TrimSpace(statement) != "" {
			apitest.ExecAll(t, runner, "prepare the kept-value rebuild", statement)
		}
	}
}

func TestTheReleaseFillsRebuildKeptValuesAfterSkippedTriggers(t *testing.T) {
	t.Parallel()
	const goneLogin = "rebuild-gone"
	for _, tc := range []struct {
		name            string
		replica         bool
		emptyRoster     bool
		advancedCursors bool
	}{
		{name: "disabled-triggers/stored-roster"},
		{name: "disabled-triggers/empty-roster", emptyRoster: true, advancedCursors: true},
		{name: "replica-writes/stored-roster", replica: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCounterRig(t)
			database := rig.Database
			issue := apitest.CreateInteractionIssue(t, rig.Handler, "TEST", "Rebuild the kept list values", "The spec.\n")
			ask := apitest.InsertAskAs(t, database.Pool, issue.Key, "ses-rebuild-activity")
			event := apitest.AppendEventAs(t, database.Pool, issue.Key, "", "ses-rebuild-activity")
			goneEvent := apitest.AppendEventAs(t, database.Pool, issue.Key, "", "ses-rebuild-gone")
			goneRoot := uuid.NewString()
			at := rig.Now(t)
			apitest.ExecNamed(t, database.Pool, "insert a direct message whose unread row will become stale", apitest.FrozenInsertMessage,
				goneRoot, nil, []byte(`{"kind":"user","id":"`+goneLogin+`"}`), "Will be removed.", "session:"+apitest.CounterSession, nil, nil, nil, nil, at)
			goneReply := apitest.InsertReplyAs(t, database.Pool, model.Message{ID: goneRoot}, at)

			fillRebuildKeptValues(t, database)
			apitest.RequireActivityKept(t, database, "before skipping triggers")
			testserver.RequireUnreadKept(t, database, "before skipping triggers")
			roster := apitest.ReadStoredRoster(t, database)
			if !roster.Present || !roster.Answered {
				t.Fatalf("the fixture has no answered source roster: %+v", roster)
			}
			apitest.RequireRosterKept(t, database, roster, "before skipping triggers")
			beforeActivity, beforeUnread := apitest.LiveActivity(t, database), testserver.LiveUnread(t, database)
			apitest.ExecAll(t, database.Pool, "record the receipts of an earlier migrate",
				`insert into public.release_pass_receipts (pass, build, completed_at)
				 select pass, 'rebuild', now() from unnest(array['agent-projection-fill', 'user-agent-unread-fill', 'decisions-phase-1']) as earlier (pass)`)

			if !tc.replica {
				apitest.ExecAll(t, database.Pool, "disable the source triggers",
					`alter table public.events disable trigger agent_activity_event_moved_owed, disable trigger agent_activity_event_moved_settled, disable trigger agent_activity_event_deleted_owed, disable trigger agent_activity_event_deleted_settled`,
					`alter table public.asks disable trigger agent_activity_ask_changed_owed, disable trigger agent_activity_ask_changed_settled`,
					`alter table public.messages disable trigger user_agent_unread_message_updated_owed, disable trigger user_agent_unread_message_updated_settled, disable trigger user_agent_unread_message_deleted_owed, disable trigger user_agent_unread_message_deleted_settled`,
					`alter table public.route_roster disable trigger agent_roster_kept, disable trigger agent_roster_cleared`)
			}
			write := apitest.BeginRowTx(t, database)
			if tc.replica {
				apitest.ExecAll(t, write, "switch to replica replication role", `set local session_replication_role = replica`)
			}
			apitest.SettleAsk(t, write, ask, apitest.WithdrawnBinds(t))
			apitest.ExecNamed(t, write, "move the session's activity time", `update public.events set created_at = created_at - interval '1 day' where id = $1`, event)
			apitest.ExecNamed(t, write, "delete a session's only activity source", `delete from public.events where id = $1`, goneEvent)
			if tc.replica {
				apitest.ExecNamed(t, write, "move a person's only direct root onto an issue", `update public.messages set issue_key = $2 where id = $1::uuid`, goneRoot, issue.Key)
			} else {
				apitest.ExecNamed(t, write, "delete a person's direct reply", `delete from public.messages where id = $1::uuid`, goneReply)
				apitest.ExecNamed(t, write, "delete a person's only direct root", `delete from public.messages where id = $1::uuid`, goneRoot)
			}
			apitest.ExecNamed(t, write, "move the other person's direct thread", `update public.messages set target = 'session:ses-rebuild-other' where id = $1::uuid`, rig.BobRoot.ID)
			if tc.emptyRoster {
				apitest.ExecAll(t, write, "delete the source roster without clearing its kept rows", `delete from public.route_roster`)
			} else {
				apitest.ExecAll(t, write, "change the source roster without changing its sent_at",
					`update public.route_roster set sessions = jsonb_set(sessions, '{0,title}', '"Rebuilt title"'::jsonb)`)
			}
			apitest.CommitTx(t, write, "source changes with skipped triggers")
			if !tc.replica {
				apitest.ExecAll(t, database.Pool, "restore the source triggers",
					`alter table public.events enable trigger agent_activity_event_moved_owed, enable trigger agent_activity_event_moved_settled, enable trigger agent_activity_event_deleted_owed, enable trigger agent_activity_event_deleted_settled`,
					`alter table public.asks enable trigger agent_activity_ask_changed_owed, enable trigger agent_activity_ask_changed_settled`,
					`alter table public.messages enable trigger user_agent_unread_message_updated_owed, enable trigger user_agent_unread_message_updated_settled, enable trigger user_agent_unread_message_deleted_owed, enable trigger user_agent_unread_message_deleted_settled`,
					`alter table public.route_roster enable trigger agent_roster_kept, enable trigger agent_roster_cleared`)
			}

			apitest.RequireMoved(t, beforeActivity, apitest.LiveActivity(t, database), apitest.SameActivity, []string{"ses-rebuild-activity", "ses-rebuild-gone"})
			apitest.RequireMoved(t, beforeUnread, testserver.LiveUnread(t, database), apitest.SameCount,
				apitest.MovedPairs(goneLogin, apitest.CounterSession, "bob", apitest.CounterSession, "bob", "ses-rebuild-other"))
			var staleActivity, staleUnread bool
			if err := database.Pool.QueryRow(testwait.Context(t), `select
				exists(select 1 from public.agent_activity where session_id = 'ses-rebuild-gone'),
				exists(select 1 from public.user_agent_unread where login = $1 and session_id = $2)`,
				goneLogin, apitest.CounterSession).Scan(&staleActivity, &staleUnread); err != nil {
				t.Fatalf("read the values left behind by the skipped triggers: %v", err)
			}
			if !staleActivity || !staleUnread {
				t.Fatalf("the skipped triggers left stale activity=%t unread=%t, want both true", staleActivity, staleUnread)
			}
			apitest.RequireRosterKept(t, database, roster, "source changes with the roster triggers skipped")
			if !tc.emptyRoster {
				source := apitest.ReadStoredRoster(t, database)
				if !source.SentAt.Equal(roster.SentAt) || string(source.Sessions) == string(roster.Sessions) {
					t.Fatal("the source roster must change its sessions but retain the kept state's sent_at")
				}
			}

			if tc.advancedCursors {
				apitest.ExecAll(t, database.Pool, "leave each fill's cursor at its last kept key",
					`insert into public.agent_activity_fill (session_id) select session_id from public.agent_activity order by session_id desc limit 1`,
					`insert into public.user_agent_unread_fill (login, session_id) select login, session_id from public.user_agent_unread order by login desc, session_id desc limit 1`)
			}
			prepareKeptValuesRebuild(t, database.Pool)
			var receipts []string
			if err := database.Pool.QueryRow(testwait.Context(t), `select array_agg(pass) from public.release_pass_receipts where build = 'rebuild'`).Scan(&receipts); err != nil {
				t.Fatalf("read the receipts the rebuild left: %v", err)
			}
			if !slices.Equal(receipts, []string{"decisions-phase-1"}) {
				t.Errorf("the rebuild left the receipts %v, want only the one of the pass it does not run again, decisions-phase-1", receipts)
			}

			fillRebuildKeptValues(t, database)
			t.Run("activity", func(t *testing.T) { apitest.RequireActivityKept(t, database, "the release rebuild") })
			t.Run("unread", func(t *testing.T) { testserver.RequireUnreadKept(t, database, "the release rebuild") })
			t.Run("roster", func(t *testing.T) {
				if tc.emptyRoster {
					apitest.RequireRosterEmpty(t, database, "the release rebuild without a source roster")
				} else {
					apitest.RequireRosterKept(t, database, apitest.ReadStoredRoster(t, database), "the release rebuild at the unchanged sent_at")
				}
			})
		})
	}
}

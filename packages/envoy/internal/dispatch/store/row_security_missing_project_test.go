//go:build testhooks

package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// TestMissingHeldProjectStaysOutsideProjectAcrossPublicAndPrivateCreation: the controls are a writer who claims a missing
// project for one that exists, and a comparison that leaves the stored origin out.
func TestMissingHeldProjectStaysOutsideProjectAcrossPublicAndPrivateCreation(t *testing.T) {
	t.Parallel()
	for _, visibility := range []string{"public", "private"} {
		t.Run("later_"+visibility+"_project", func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			ctx := context.Background()
			plant(t, database, "projects", map[string]any{"key": "ALPHA"})
			changeRow(t, database, `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
				values ('broker-alpha', 'ALPHA', true, '{}')`)
			beginKeyFills(t, database)

			turnRowSecurityOnForTest(t, database)
			request, err := openRequestPoolAtItsShare(ctx, database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(request.Close)

			unplacedID := uuid.NewString()
			brokerID := uuid.NewString()
			spoofID := uuid.NewString()

			writerCtx := WithViewer(ctx, Viewer{Sees: []string{"ALPHA"}, Person: "carol", HeldTo: "BRK", Open: true})
			if _, err := request.Exec(writerCtx, `insert into comments (id, direct_session_id, author, body) values ($1, 'conversation', '{"kind":"user","id":"carol"}', 'before BRK existed')`, unplacedID); err != nil {
				t.Fatalf("insert unplaced post under nonexistent held project: %v", err)
			}
			if _, err := request.Exec(writerCtx, `insert into comments (id, direct_session_id, author, body) values ($1, 'conversation', '{"kind":"session","id":"broker-alpha"}', 'broker session fallback')`, brokerID); err != nil {
				t.Fatalf("insert broker-session post under nonexistent held project: %v", err)
			}

			alphaWriterCtx := WithViewer(ctx, Viewer{Sees: []string{"ALPHA"}, Person: "carol", HeldTo: "ALPHA", Open: true})
			if _, err := request.Exec(alphaWriterCtx, `insert into comments (id, direct_session_id, author, body, writer_origin) values ($1, 'conversation', '{"kind":"user","id":"carol"}', 'spoof attempt', 'missing-project')`, spoofID); err != nil {
				t.Fatalf("insert spoofing control: %v", err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from comments t where id = $1`, spoofID),
				`{"project_key":"ALPHA","owner":null,"parties":null,"writer_project":"ALPHA","writer_recorded":true,"writer_decides":true,"writer_origin":"credential"}`)

			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from comments t where id = $1`, unplacedID),
				`{"project_key":null,"owner":"person:carol","parties":["person:carol"],"writer_project":"BRK","writer_recorded":true,"writer_decides":true,"writer_origin":"missing-project"}`)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from comments t where id = $1`, brokerID),
				`{"project_key":"ALPHA","owner":null,"parties":null,"writer_project":"BRK","writer_recorded":true,"writer_decides":true,"writer_origin":"missing-project"}`)

			changeRow(t, database, fmt.Sprintf(`insert into projects (key, name, default_assignee, visibility) values ('BRK', 'Broker', 'alice@example.com', '%s')`, visibility))

			requireRowSecurityExpectedKeys(t, database, []string{"comments"})

			expectedSQL, err := RowSecurityExpectedKeys(RowSecurityClasses, "comments")
			if err != nil {
				t.Fatal(err)
			}
			withoutOriginSQL := strings.Replace(expectedSQL, ", t.writer_origin)", ", null::text)", 1)
			if withoutOriginSQL == expectedSQL {
				t.Fatal("control failed to strip t.writer_origin from RowSecurityExpectedKeys")
			}
			for _, tc := range []struct {
				name, id, wantStored, wantControl string
			}{
				{"no-project row", unplacedID, "", "BRK"},
				{"broker-session fallback row", brokerID, "ALPHA", "BRK"},
			} {
				var stored, computed string
				if err := database.Pool.QueryRow(ctx, `select coalesce(t.project_key, ''), coalesce(k.key_project_key, '')
					from public.comments t cross join lateral (`+withoutOriginSQL+`) k where t.id = $1::uuid`, tc.id).Scan(&stored, &computed); err != nil {
					t.Fatalf("control query for %s: %v", tc.name, err)
				}
				if stored != tc.wantStored || computed != tc.wantControl {
					t.Fatalf("control for %s: stored=%q computed=%q, want %q vs %q", tc.name, stored, computed, tc.wantStored, tc.wantControl)
				}
			}

			if err := database.fillKeys(ctx, discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
				t.Fatalf("FillKeys after BRK creation: %v", err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from comments t where id = $1`, unplacedID),
				`{"project_key":null,"owner":"person:carol","parties":["person:carol"],"writer_project":"BRK","writer_recorded":true,"writer_decides":true,"writer_origin":"missing-project"}`)
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from comments t where id = $1`, brokerID),
				`{"project_key":"ALPHA","owner":null,"parties":null,"writer_project":"BRK","writer_recorded":true,"writer_decides":true,"writer_origin":"missing-project"}`)

			readCount := func(viewer Viewer, id string) int {
				t.Helper()
				var n int
				if err := request.QueryRow(WithViewer(ctx, viewer), `select count(*) from comments where id = $1`, id).Scan(&n); err != nil {
					t.Fatalf("read post %s as %+v: %v", id, viewer, err)
				}
				return n
			}
			outsiderFull := Viewer{Sees: []string{"ALPHA"}, Person: "dave", Open: true}
			limitedNonParty := Viewer{Sees: []string{"ALPHA"}, Person: "dave", Open: false}
			limitedParty := Viewer{Sees: []string{"ALPHA"}, Person: "carol", Open: false}
			if got := readCount(outsiderFull, unplacedID); got != 1 {
				t.Fatalf("full member outsider read count = %d, want 1", got)
			}
			if got := readCount(limitedParty, unplacedID); got != 1 {
				t.Fatalf("limited party read count = %d, want 1", got)
			}
			if got := readCount(limitedNonParty, unplacedID); got != 0 {
				t.Fatalf("limited non-party read count = %d, want 0", got)
			}

			afterBRKCtx := WithViewer(ctx, Viewer{Sees: []string{"ALPHA", "BRK"}, Person: "carol", HeldTo: "BRK", Open: true})
			if _, err := request.Exec(afterBRKCtx, `update comments set body = 'after BRK existed', edited_at = now() where id = $1`, unplacedID); err != nil {
				t.Fatalf("replacing update after BRK creation: %v", err)
			}
			requireRowSecurityFields(t, database.Pool.QueryRow(ctx, `select to_jsonb(t) from comments t where id = $1`, unplacedID),
				`{"project_key":"BRK","owner":null,"parties":null,"writer_project":"BRK","writer_recorded":true,"writer_decides":true,"writer_origin":"credential"}`)
			requireRowSecurityExpectedKeys(t, database, []string{"comments"})

			if visibility == "private" {
				if got := readCount(outsiderFull, unplacedID); got != 0 {
					t.Fatalf("outsider full member still read row after replacing write into private BRK: count=%d, want 0", got)
				}
				if got := readCount(Viewer{Sees: []string{"ALPHA", "BRK"}, Person: "carol", Open: true}, unplacedID); got != 1 {
					t.Fatalf("authorized BRK member read count = %d, want 1", got)
				}
			} else {
				if got := readCount(Viewer{Sees: []string{"ALPHA", "BRK"}, Person: "dave", Open: true}, unplacedID); got != 1 {
					t.Fatalf("full member read count on public BRK = %d, want 1", got)
				}
			}
		})
	}
}

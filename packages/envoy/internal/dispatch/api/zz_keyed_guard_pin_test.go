package api

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Scratch-only: each statement the keyed-guard change names in package api is held, byte for byte
// and with its arguments in order, to the statement main (b8d5819464c5) sent for the same inputs.
// The old builders below are main's code, copied, returning the statement instead of sending it;
// askV2ByID is held to askV2Rows, which main's askV2ByID called and this tree keeps.

var errKeyedPinStop = errors.New("pin: stop")

type keyedPinRecorder struct {
	sql  []string
	args [][]any
}

func (r *keyedPinRecorder) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.sql, r.args = append(r.sql, sql), append(r.args, args)
	return nil, errKeyedPinStop
}

func (r *keyedPinRecorder) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	r.sql, r.args = append(r.sql, sql), append(r.args, args)
	return keyedPinRow{}
}

func (r *keyedPinRecorder) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults { return nil }

type keyedPinRow struct{}

func (keyedPinRow) Scan(...any) error { return errKeyedPinStop }

func keyedPinDiff(r *keyedPinRecorder, wantSQL string, wantArgs []any) string {
	if len(r.sql) != 1 {
		return fmt.Sprintf("sent %d statements, want 1", len(r.sql))
	}
	if r.sql[0] != wantSQL {
		return fmt.Sprintf("sends\n%q\nwant main's\n%q", r.sql[0], wantSQL)
	}
	if !reflect.DeepEqual(r.args[0], wantArgs) {
		return fmt.Sprintf("binds %#v, want main's %#v", r.args[0], wantArgs)
	}
	return ""
}

func keyedPinCompare(t *testing.T, name string, r *keyedPinRecorder, wantSQL string, wantArgs []any) {
	t.Helper()
	if diff := keyedPinDiff(r, wantSQL, wantArgs); diff != "" {
		t.Errorf("%s: %s", name, diff)
	}
}

const keyedPinID = "1f0c6a52-6a59-4c3e-9b7e-2d3c4b5a6f70"

func oldLoadDocumentReferences(target artifactTarget) (string, []any) {
	query := `
		select ` + docs.ArtifactColumns + `
		from artifacts` + docs.ArtifactDeletionJoin + ` where issue_key = $1 and kind = 'doc' and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id) order by created_at, id`
	value := target.Project
	if target.IssueKey != nil {
		value = *target.IssueKey
	} else {
		query = `
			select ` + docs.ArtifactColumns + `
			from artifacts` + docs.ArtifactDeletionJoin + ` where project_key = $1 and issue_key is null and kind = 'doc' and not exists (select 1 from artifact_retirements r where r.artifact_id = artifacts.id) order by created_at, id`
	}
	return query, []any{value}
}

func oldOwnerLookup(target artifactTarget, ownerQuery, agentQuery string) (query, owner string) {
	if target.Session != "" {
		return agentQuery, target.Session
	}
	return ownerQuery, target.refPrefix()
}

func oldLoadMessage(issueKey, id string) (string, []any) {
	query := `
		select ` + messageColumns + `
		from messages where id = $1`
	args := []any{id}
	if issueKey != "" {
		query += " and issue_key = $2"
		args = append(args, issueKey)
	}
	return query, args
}

// TestPinStatementsKeyedGuardArtifactAndMessageReads: loadDocumentReferences, the two artifact
// owner lookups and loadMessage, for each kind of owner.
func TestPinStatementsKeyedGuardArtifactAndMessageReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := &server{}
	issue := "PIN-1"
	for _, owner := range []struct {
		name   string
		target artifactTarget
	}{
		{"issue", artifactTarget{IssueKey: &issue, Project: "PIN"}},
		{"project", artifactTarget{Project: "PIN"}},
		{"conversation", artifactTarget{Session: "01a27621-0000-7000-8000-000000000001"}},
	} {
		r := &keyedPinRecorder{}
		_, _ = s.loadDocumentReferences(ctx, r, owner.target)
		sql, args := oldLoadDocumentReferences(owner.target)
		keyedPinCompare(t, "loadDocumentReferences "+owner.name, r, sql, args)

		r = &keyedPinRecorder{}
		_, _ = lookupArtifactByNameOrSlug(ctx, r, owner.target, "pin.md")
		query, key := oldOwnerLookup(owner.target, artifactByNameOrSlugSQL, agentArtifactByNameOrSlugSQL)
		keyedPinCompare(t, "lookupArtifactByNameOrSlug "+owner.name, r, query, []any{key, "pin.md"})

		r = &keyedPinRecorder{}
		_, _ = s.nextArtifactSlug(ctx, r, owner.target, "Pin Doc.md")
		query, key = oldOwnerLookup(owner.target, artifactSlugTakenSQL, agentArtifactSlugTakenSQL)
		keyedPinCompare(t, "nextArtifactSlug "+owner.name, r, query, []any{key, model.ArtifactSlug("Pin Doc.md")})
	}
	for _, issueKey := range []string{"", "PIN-1"} {
		r := &keyedPinRecorder{}
		_, _ = s.loadMessage(ctx, r, issueKey, keyedPinID)
		sql, args := oldLoadMessage(issueKey, keyedPinID)
		keyedPinCompare(t, "loadMessage issue="+issueKey, r, sql, args)
	}
}

// TestPinStatementsKeyedGuardAskByID: askV2ByID with no mark and with one, held to the statement
// askV2Rows builds for main's askV2Read of one ask.
func TestPinStatementsKeyedGuardAskByID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := &server{}
	for _, markOf := range []string{"", "pin@example.com"} {
		r := &keyedPinRecorder{}
		_, _ = s.askV2ByID(ctx, r, keyedPinID, markOf)
		old := &keyedPinRecorder{}
		read := askV2Read{order: "a.id", markOf: markOf}
		read.where("a.id = " + read.argument(keyedPinID))
		_, _ = s.askV2Rows(ctx, old, read, nil)
		if len(old.sql) != 1 {
			t.Fatalf("askV2Rows sent %d statements, want 1", len(old.sql))
		}
		keyedPinCompare(t, "askV2ByID mark="+markOf, r, old.sql[0], old.args[0])
	}
}

// TestPinStatementsKeyedGuardControl: the comparison the pins use fails on a statement one byte
// off main's, on one more argument and on no statement, and passes on main's own.
func TestPinStatementsKeyedGuardControl(t *testing.T) {
	t.Parallel()
	r := &keyedPinRecorder{}
	_, _ = (&server{}).loadMessage(context.Background(), r, "", keyedPinID)
	sql, args := oldLoadMessage("", keyedPinID)
	if keyedPinDiff(r, sql, args) != "" {
		t.Errorf("the control's own statement differs: %s", keyedPinDiff(r, sql, args))
	}
	if keyedPinDiff(r, sql+" ", args) == "" {
		t.Error("the comparison passes a statement one byte off main's")
	}
	if keyedPinDiff(r, sql, append(append([]any{}, args...), "extra")) == "" {
		t.Error("the comparison passes one more argument than main's")
	}
	if keyedPinDiff(&keyedPinRecorder{}, sql, args) == "" {
		t.Error("the comparison passes a call that sent no statement")
	}
}

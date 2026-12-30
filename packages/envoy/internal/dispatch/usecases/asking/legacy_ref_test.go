package asking

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const legacyTarget = "dispatch://ACME-1"

// legacyQuestion is a question as the old CLI stored it with a reference: the wording, then a
// paragraph of the reference.
func legacyQuestion(wording, target string) string {
	return wording + "\n\nRef: " + target
}

// requireInferred holds the inference to the footer that ends question.
func requireInferred(t *testing.T, what, question string, ref *model.AskQuestionRef) {
	t.Helper()
	if ref == nil || ref.Target != legacyTarget || ref.FooterAt == nil || question[*ref.FooterAt:] != "\n\nRef: "+legacyTarget {
		t.Fatalf("%s: inferred %+v from %q, want %s with its footer", what, ref, question, legacyTarget)
	}
}

// A footer inside a fenced code block that runs to the end of the question is text, not a
// reference. The same footer in prose is inferred.
func TestALegacyFooterInsideCodeInfersNothing(t *testing.T) {
	t.Parallel()
	prose := legacyQuestion("Which way?\n\nnotes", legacyTarget)
	requireInferred(t, "the footer in prose", prose, legacyRefFooter(prose))

	fenced := legacyQuestion("Which way?\n\n```\nnotes", legacyTarget)
	if ref := legacyRefFooter(fenced); ref != nil {
		t.Fatalf("the footer inside the open fence of %q inferred %+v, want nothing", fenced, ref)
	}
}

// A footer naming a party is a mention of somebody, not an attached record.
func TestALegacyFooterNamingAPartyInfersNothing(t *testing.T) {
	t.Parallel()
	requireInferred(t, "the footer naming a record", legacyQuestion("Which way?", legacyTarget),
		legacyRefFooter(legacyQuestion("Which way?", legacyTarget)))

	const party = "dispatch://person/alice@example.com"
	if ref, ok := text.ParseRef(party, text.Origins{}); !ok || !ref.IsParty() {
		t.Fatalf("%s reads as %+v (%t), want a party reference", party, ref, ok)
	}
	if ref := legacyRefFooter(legacyQuestion("Which way?", party)); ref != nil {
		t.Fatalf("the footer naming %s inferred %+v, want nothing", party, ref)
	}
}

// The legacy footer is inferred only when the ask holds an edge to its target: with no edge, or an
// edge to another record alone, nothing is.
func TestALegacyFooterWhoseTargetTheAskDoesNotHoldInfersNothing(t *testing.T) {
	t.Parallel()
	targetOf := func(address string) refs.Target {
		t.Helper()
		ref, ok := text.ParseRef(address, text.Origins{})
		if !ok {
			t.Fatalf("%s is not a reference", address)
		}
		target, ok := refs.TargetOf(ref)
		if !ok {
			t.Fatalf("%s names no record of the reference graph", address)
		}
		return target
	}
	mentioned, other := targetOf(legacyTarget), targetOf("dispatch://ACME-2")
	ask := asks.Ask{
		ID: "8f14e45f-ceea-467a-9575-a1f2c3d4e5f6", Author: model.Actor{Kind: "session", ID: "session-legacy"},
		Question: legacyQuestion("Which way?", legacyTarget),
	}
	infer := func(held ...refs.Target) *model.AskQuestionRef {
		t.Helper()
		ref, err := (&Asks{}).heldLegacyRef(t.Context(), heldEdges(held), ask)
		if err != nil {
			t.Fatalf("infer the footer of %q with edges %v: %v", ask.Question, held, err)
		}
		return ref
	}

	requireInferred(t, "the ask holding its edge to the target", ask.Question, infer(other, mentioned))
	for _, row := range []struct {
		name string
		held []refs.Target
	}{
		{"no edge", nil},
		{"an edge to another record alone", []refs.Target{other}},
	} {
		if ref := infer(row.held...); ref != nil {
			t.Errorf("the ask holding %s inferred %+v, want nothing", row.name, ref)
		}
	}
}

// heldEdges answers the reference graph's read of an ask's edges with its own targets.
type heldEdges []refs.Target

func (edges heldEdges) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return &edgeRows{targets: edges}, nil
}

func (edges heldEdges) QueryRow(context.Context, string, ...any) pgx.Row {
	return noRow{}
}

type noRow struct{}

func (noRow) Scan(...any) error { return errors.New("the legacy inference reads no single row") }

type edgeRows struct {
	targets []refs.Target
	read    int
}

func (rows *edgeRows) Close()                                       {}
func (rows *edgeRows) Err() error                                   { return nil }
func (rows *edgeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (rows *edgeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (rows *edgeRows) RawValues() [][]byte                          { return nil }
func (rows *edgeRows) Conn() *pgx.Conn                              { return nil }
func (rows *edgeRows) TypeMap() *pgtype.Map                         { return nil }

func (rows *edgeRows) Values() ([]any, error) {
	return nil, errors.New("the reference graph scans its edges")
}

func (rows *edgeRows) Next() bool {
	rows.read++
	return rows.read <= len(rows.targets)
}

func (rows *edgeRows) Scan(dest ...any) error {
	if len(dest) != 2 {
		return errors.New("the edges are scanned as kind and id")
	}
	kind, kindOK := dest[0].(*string)
	id, idOK := dest[1].(*string)
	if !kindOK || !idOK {
		return errors.New("the edges are scanned as kind and id")
	}
	target := rows.targets[rows.read-1]
	*kind, *id = target.Kind, target.ID
	return nil
}

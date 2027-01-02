package stored

import (
	"context"
	"crypto/sha256"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	wellFormed   = "zebra\n\n:::ask{#q-plain urgency=\"high\"}\nquokka?\n:::\n"
	singleQuotes = "zebra\n\n> 1. :::ask{#q-quotes urgency='high'}\n>    quokka?\n>    :::\n"
	noQuotes     = ":::ask{#q-none urgency=high}\nquokka?\n:::\n"
	withLabel    = ":::ask[zebra]{#q-label}\nquokka?\n:::\n"
	loneReturn   = "zebra\r:::ask{#q-return}\rquokka?\r:::\r"
	otherCause   = ":::ask{#q-hidden}\nquokka?\n:::\n"
)

var readOtherwise = strings.NewReplacer("'high'", `"high"`, "=high", `="high"`, "ask[zebra]{", "ask{", "\r\n", "\n", "\r", "\n", "#q-hidden", "#q-shown")

func findingMoreQuestions() doctexttest.Codec {
	editor := dividingOtherwise()
	editor.PlacesFunc = func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
		read := append([]doctext.Piece(nil), pieces...)
		for index := range read {
			read[index].Markdown = readOtherwise.Replace(read[index].Markdown)
		}
		return doctext.Go().Places(ctx, read)
	}
	return editor
}

func seedVersions(t *testing.T, database *store.Store, slug string, texts ...string) {
	t.Helper()
	document := seed(t, database, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('ZOO-1', 'ZOO', $1, $1 || '.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text`, slug)
	ids := make([]string, len(texts))
	for index, markdown := range texts {
		ids[index] = seed(t, database, `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, $2, $3) returning id::text`, document, index+1, markdown)
	}
	for index := range texts[:len(texts)-1] {
		markdown, next := texts[index], texts[index+1]
		sum := sha256.Sum256([]byte(markdown))
		if tag, err := database.Pool.Exec(t.Context(), versions.DemoteStatement,
			ids[index], index+2, string(versions.Encode(next, markdown)), sum[:], len(markdown)); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("store version %d as a difference: %v, %v", index+1, tag, err)
		}
	}
}

func TestEveryTextInWhichOneCopyFindsAnotherQuestionIsCounted(t *testing.T) {
	t.Parallel()
	database, _ := seedTexts(t)
	seedVersions(t, database, "old-quotes", "first\n\n"+singleQuotes, "second\n\n"+singleQuotes, "third\n")
	seedVersions(t, database, "old-return", loneReturn, "zebra\n")
	seedVersions(t, database, "latest-label", wellFormed, wellFormed+"\n"+withLabel)
	seedVersions(t, database, "well-formed", wellFormed, "zebra\r\n\r\n"+wellFormed, "zebra\n")
	for _, body := range []string{wellFormed, noQuotes, otherCause, "zebra `:::ask` quokka\n"} {
		seedItem(t, database, refs.ItemComment, body, false)
	}
	seed(t, database, `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid returning id::text`,
		seedItem(t, database, refs.ItemComment, withLabel, false))
	seedItem(t, database, refs.ItemAsk, wellFormed, false)
	seed(t, database, `insert into asks (issue_key, author, question, options) values ('ZOO-1', '{"kind":"user","id":"alice"}', 'zebra?',
		jsonb_build_array(jsonb_build_object('label', 'zebra', 'description', $1::text))) returning id::text`, singleQuotes)
	seed(t, database, `insert into asks (issue_key, author, question, state, answer) values ('ZOO-1', '{"kind":"user","id":"alice"}', 'zebra?', 'answered',
		jsonb_build_object('selected', '[]'::jsonb, 'text', $1::text)) returning id::text`, loneReturn)

	out, failures := run(t, database, findingMoreQuestions(), Options{SmallTexts: 4}, nil)
	for _, table := range []struct {
		name        string
		found, want QuestionCount
	}{
		{"the versions", out.Asked.Versions, QuestionCount{Rows: 14, Read: 7, Different: 4, Forms: map[string]int{unquotedForm: 2, openingForm: 1, returnForm: 1}}},
		{"the comments", out.Asked.Comments, QuestionCount{Rows: 9, Read: 5, Different: 3, Forms: map[string]int{unquotedForm: 1, openingForm: 1, unknownForm: 1}}},
		{"the questions", out.Asked.Questions, QuestionCount{Rows: 4, Read: 3, Different: 2, Forms: map[string]int{unquotedForm: 1, returnForm: 1}}},
	} {
		if !maps.Equal(table.found.Forms, table.want.Forms) || table.found.Rows != table.want.Rows || table.found.Read != table.want.Read ||
			table.found.Different != table.want.Different || table.found.WithoutAnswer != 0 {
			t.Errorf("%s: %+v, want %+v", table.name, table.found, table.want)
		}
	}
	if want := []string{"the documents", "the questions"}; !slices.EqualFunc(failures, want, strings.HasPrefix) {
		t.Errorf("questions that only one copy finds: the failures %q, want %q", failures, want)
	}

	if out, failures := run(t, database, dividingOtherwise(), Options{SmallTexts: 4}, nil); len(failures) > 0 || out.Asked.Versions.Read != 7 {
		t.Errorf("two copies that find the same questions: the failures %q and %+v, want none, and the same versions read", failures, out.Asked.Versions)
	}
	silent := dividingOtherwise()
	silent.PlacesFunc = func(context.Context, []doctext.Piece) ([]doctext.Places, error) { return nil, errors.New("zebra") }
	if out, failures := run(t, database, silent, Options{SmallTexts: 4}, nil); out.Asked.Comments.WithoutAnswer != 5 || len(failures) != 3 {
		t.Errorf("an editor that names no question: the failures %q and %+v, want five comments without an answer", failures, out.Asked.Comments)
	}
}

func TestTheLoginMustSeeEachRowOfTheTablesThatTheReportReads(t *testing.T) {
	t.Parallel()
	database, _ := seedTexts(t)
	compareAs := func(role string) (out printed, err error) {
		out.Small = map[string]SmallTexts{}
		_, err = Comparison{
			Documents: compare.Documents{Pmdoc: doctext.Go(), Editor: dividingOtherwise(), Listed: compare.Spellings},
			Clock:     clock.Real(), Options: Options{SmallTexts: 4}, Print: out.print,
		}.Run(t.Context(), func(ctx context.Context) (pgx.Tx, error) {
			tx, err := database.Pool.Begin(ctx)
			if err == nil {
				_, err = tx.Exec(ctx, "set local role "+role)
			}
			return tx, err
		})
		return out, err
	}

	role := "reads_named_tables_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	for _, statement := range []string{
		"create role " + role + " nologin bypassrls",
		"grant usage on schema public to " + role,
		"grant select on " + strings.Join(readTables, ", ") + " to " + role,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	t.Cleanup(func() {
		for _, statement := range []string{"drop owned by " + role, "drop role " + role} {
			if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
	if out, err := compareAs(role); err != nil || out.Documents.Texts != 2 || out.Small[comments].Compared != 3 {
		t.Errorf("a role that reads only the tables that the report asks about: %v, %+v and %+v, want the whole report", err, out.Documents, out.Small)
	}
	for _, table := range readTables {
		var held, passes bool
		if err := database.Pool.QueryRow(t.Context(), `select relrowsecurity, relforcerowsecurity from pg_class where oid = ('public.' || $1)::regclass`, table).Scan(&held, &passes); err != nil || !held || passes {
			t.Errorf("%s: row security on %t, forced on its owner %t, %v; want policies that its owner passes", table, held, passes, err)
		}
	}
	out, err := compareAs("dispatch_reader")
	if err == nil || !strings.Contains(err.Error(), strings.Join(readTables, ", ")+" hold the role dispatch_reader") || out.Lines.Len() > 0 {
		t.Errorf("a role that sees some rows: %v and %q, want a refusal that names the tables and the role, and no count", err, out.Lines.String())
	}
}

package stored

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/pagedread"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const tableUnderWords = "zebra quokka\n| a | b |\n| - | - |\n| 48151 | 2 |\n"

func seed(t *testing.T, database *store.Store, statement string, args ...any) (id string) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), statement, args...).Scan(&id); err != nil {
		t.Fatalf("seed %q: %v", statement, err)
	}
	return id
}

func seedItem(t *testing.T, database *store.Store, kind refs.ItemKind, words string, indexed bool) string {
	t.Helper()
	statement := `insert into comments (issue_key, author, body) values ('ZOO-1', '{"kind":"user","id":"alice"}', $1) returning id::text`
	if kind == refs.ItemAsk {
		statement = `insert into asks (issue_key, author, question) values ('ZOO-1', '{"kind":"user","id":"alice"}', $1) returning id::text`
	}
	id := seed(t, database, statement, words)
	if indexed {
		if done, err := refs.IndexOwedItemBlocks(t.Context(), database.Pool.Begin, nil, refs.OwedItemBlock{Kind: kind, ID: id}, text.Origins{}); err != nil || !done {
			t.Fatalf("index the blocks of a %s: %t, %v", kind, done, err)
		}
	}
	return id
}

func seedTexts(t *testing.T) (database *store.Store, ids []string) {
	t.Helper()
	database = storetest.Open(t)
	seed(t, database, `insert into projects (key, name, default_assignee) values ('ZOO', 'Zoo', 'alice') returning key`)
	seed(t, database, `insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('ZOO-1', 'ZOO', 1, 'zebra', 'todo', '{"kind":"user","id":"alice"}', 'U') returning key`)
	document := seed(t, database, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('ZOO-1', 'ZOO', 'quokka', 'quokka.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text`)
	large := strings.Repeat("zebra ", compare.LargeParagraph/6) + "quokka\n"
	for number, markdown := range []string{"zebra [old]\n", "zebra [approved]\n\n" + large, "zebra [between]\n", "# zebra\n\nquokka 48151\n\n" + large} {
		seed(t, database, `insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, $2, $3) returning number::text`, document, number+1, markdown)
	}
	seed(t, database, `insert into artifact_reviews (artifact_id, version, state, actor) values ($1::uuid, 2, 'approved', '{"kind":"user","id":"alice"}') returning id::text`, document)
	ids = append(ids, document,
		seedItem(t, database, refs.ItemComment, tableUnderWords, true),
		seedItem(t, database, refs.ItemComment, "a 😀**zebra** quokka\n", true),
		seedItem(t, database, refs.ItemComment, "zebra\n\n<div>quokka</div>\n", true),
		seedItem(t, database, refs.ItemAsk, "zebra or quokka?", true),
		seedItem(t, database, refs.ItemComment, "old\n\n"+tableUnderWords, false),
	)
	return database, ids
}

func dividingOtherwise() doctexttest.Codec {
	return doctexttest.Codec{WriterNumber: doctext.EditorWriter, ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
		readings, err := doctext.Go().Read(ctx, pieces)
		for index := range readings {
			reading := &readings[index]
			table := slices.IndexFunc(reading.Blocks, func(block *pmdoc.Node) bool { return block.Type == "table" })
			if table > 0 && pieces[index].Source == doctext.Stored {
				reading.Blocks = slices.Delete(slices.Clone(reading.Blocks), table, table+1)
				reading.Starts = slices.Delete(slices.Clone(reading.Starts), table, table+1)
			}
		}
		return readings, err
	}}
}

type printed struct {
	Lines     strings.Builder
	Documents compare.Report
	Texts     DocumentTexts
	Small     map[string]SmallTexts
	Asked     QuestionForms
	Reads     pagedread.Reads
	Position  Position
}

func (p *printed) print(part string, found any) error {
	line, err := json.Marshal(map[string]any{"part": part, "found": found})
	p.Lines.Write(line)
	switch found := found.(type) {
	case *compare.Report:
		p.Documents = *found
	case DocumentTexts:
		p.Texts = found
	case *SmallTexts:
		p.Small[part] = *found
	case *QuestionForms:
		p.Asked = *found
	case pagedread.Reads:
		p.Reads = found
	case Position:
		p.Position = found
	}
	return err
}

func run(t *testing.T, database *store.Store, editor doctext.Codec, options Options, list listing) (printed, []string) {
	t.Helper()
	out := printed{Small: map[string]SmallTexts{}}
	failures, err := Comparison{
		Documents: compare.Documents{Pmdoc: doctext.Go(), Editor: editor, Listed: compare.Spellings},
		Clock:     clock.Real(), Options: options, Print: out.print, list: list,
	}.Run(t.Context(), database.Pool.Snapshot)
	if err != nil {
		t.Fatalf("compare: %v", err)
	}
	return out, failures
}

func TestTheReportOfADatabaseHasCountsAndNeitherTextNorID(t *testing.T) {
	t.Parallel()
	database, ids := seedTexts(t)
	picture := seed(t, database, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('ZOO-1', 'ZOO', 'marmot', 'marmot.png', 'file', '{"kind":"user","id":"alice"}') returning id::text`)
	seed(t, database, `insert into artifact_versions (artifact_id, number, content, mime, size) values ($1::uuid, 1, 'zebra', 'image/png', 5) returning number::text`, picture)
	ids = append(ids, picture)
	out, failures := run(t, database, dividingOtherwise(), Options{Seed: 7, SmallTexts: 4}, nil)
	if len(failures) > 0 {
		t.Errorf("both copies list the same blocks, and the run failed: %q", failures)
	}
	if out.Documents.Texts != 2 || out.Documents.Written != 2 {
		t.Errorf("the documents: %+v, want the latest and the approved version", out.Documents)
	}
	if want := (DocumentTexts{Documents: 2, StoredWhole: 1, FilesWithoutMarkdown: 1, OlderVersionsLeftOut: 2}); out.Texts != want {
		t.Errorf("the newest texts: %+v, want %+v", out.Texts, want)
	}
	if large := out.Documents.LargeParagraphs; large[0] != (compare.SizedParagraphs{From: compare.LargeParagraph, Paragraphs: 1, Known: 1}) {
		t.Errorf("the large paragraphs: %+v, want the one of the latest version, written as it stands", large)
	}
	comments := out.Small[comments]
	if comments.Sampled != 4 || comments.Compared != 3 || comments.Unusable != 1 || comments.Different != 0 || comments.UnusableDividedOtherwise != 1 {
		t.Errorf("the comments: %+v, want three compared, and one unusable that the copies divide otherwise", comments)
	}
	if comments.EmojiBesideMarks != (compare.FormCount{Texts: 1}) {
		t.Errorf("the comments: %+v, want one with an emoji beside a mark", comments)
	}
	if asks := out.Small[questions]; asks.Sampled != 1 || asks.Compared != 1 {
		t.Errorf("the questions: %+v, want one compared", asks)
	}
	for _, word := range slices.Concat(ids, []string{"zebra", "quokka", "48151", "ZOO", "alice"}) {
		if strings.Contains(out.Lines.String(), word) {
			t.Errorf("the report holds %q: %s", word, out.Lines.String())
		}
	}
}

func TestAnotherListOfBlocksFailsTheRun(t *testing.T) {
	t.Parallel()
	database, _ := seedTexts(t)
	divided := func(ctx context.Context, q store.Queryer, texts *doctext.Texts, kind refs.ItemKind, ids []string) ([]refs.ItemBlockList, error) {
		lists, err := refs.ListItemBlocks(ctx, q, kind, ids)
		for index := range lists {
			if kind == refs.ItemAsk || !lists[index].Indexed {
				continue
			}
			var body string
			if err := q.QueryRow(ctx, `select body from comments where id = $1::uuid`, lists[index].ItemID).Scan(&body); err != nil {
				return nil, err
			}
			blocks, err := itemblocks.Split(ctx, texts, body)
			if err != nil {
				return nil, err
			}
			lists[index].Blocks = nil
			for at, block := range blocks {
				lists[index].Blocks = append(lists[index].Blocks, refs.ListedBlock{ID: fmt.Sprint(at), Type: block.Type, Hash: block.Hash, From: block.From, To: block.To})
			}
		}
		return lists, err
	}
	out, failures := run(t, database, dividingOtherwise(), Options{SmallTexts: 4}, divided)
	if out.Small[comments].Different != 1 || len(failures) != 1 || !strings.HasPrefix(failures[0], comments) {
		t.Errorf("a fresh division in place of the stored hashes: %+v and the failures %q, want one different comment that fails the run", out.Small[comments], failures)
	}
}

func TestAnEndThatOnlyOneCopyGivesFailsTheRun(t *testing.T) {
	t.Parallel()
	const quote = "> zebra\n>"
	database, _ := seedTexts(t)
	seedVersions(t, database, "quoted", quote+"\n\nquokka\n")
	editor := dividingOtherwise()
	divide := editor.ReadFunc
	editor.ReadFunc = func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
		readings, err := divide(ctx, pieces)
		for index := range readings {
			if strings.HasPrefix(pieces[index].Markdown, quote) {
				readings[index].Source[0].To = len(quote) + len("\n")
			}
		}
		return readings, err
	}
	out, failures := run(t, database, editor, Options{SmallTexts: 4}, nil)
	if want := []string{"the documents: a stored text"}; !slices.EqualFunc(failures, want, strings.HasPrefix) || len(out.Documents.Faults) > 0 {
		t.Errorf("a quote that only the editor ends behind its last line break: the failures %q and %+v, want the failures %q and no fault", failures, out.Documents, want)
	}
}

func TestAnIssueOfAProjectInFrontMatterIsCounted(t *testing.T) {
	t.Parallel()
	database, _ := seedTexts(t)
	seedVersions(t, database, "matter", "---\na: `ZOO-1` `CORE-1`\n---\n\nquokka\n")
	editor := dividingOtherwise()
	editor.PlacesFunc = func(_ context.Context, pieces []doctext.Piece) ([]doctext.Places, error) {
		return make([]doctext.Places, len(pieces)), nil
	}
	out, _ := run(t, database, editor, Options{SmallTexts: 4}, nil)
	if want := map[string]int{
		"an issue of an existing project in a code span in front matter": 1,
		"words like a reference in a code span in front matter":          1,
	}; !maps.Equal(out.Documents.CodeForms, want) {
		t.Errorf("the forms of code: %v, want %v", out.Documents.CodeForms, want)
	}
}

func TestARunThatComparedTooLittleFails(t *testing.T) {
	t.Parallel()
	database, _ := seedTexts(t)
	failing := func(err error) doctext.Codec {
		return doctexttest.Codec{ReadFunc: func(context.Context, []doctext.Piece) ([]doctext.Reading, error) { return nil, err }}
	}
	untyped := doctexttest.Codec{WriterNumber: doctext.EditorWriter, ReadFunc: func(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
		pieces = slices.Clone(pieces)
		for index := range pieces {
			pieces[index].Markdown = strings.ReplaceAll(pieces[index].Markdown, ":::ask", "text")
		}
		return doctext.Go().Read(ctx, pieces)
	}}
	for _, row := range []struct {
		name   string
		editor doctext.Codec
		prefix []string
	}{
		{"more small texts than the database has", dividingOtherwise(), []string{"the small texts"}},
		{"one copy in the place of both", doctext.Go(), []string{"the control", "the small texts"}},
		{"an editor that knows no typed block", untyped, []string{"the control", "the small texts"}},
		{"an editor without an answer", failing(errors.New("zebra")), []string{"the control", "the documents", "comments", "the small texts"}},
		{"an editor at its limit", failing(doctext.ErrLimit), []string{"the control", "the documents", "the small texts", "the limits"}},
	} {
		if _, failures := run(t, database, row.editor, Options{SmallTexts: 6}, nil); !slices.EqualFunc(failures, row.prefix, strings.HasPrefix) {
			t.Errorf("%s: %q, want the failures %q", row.name, failures, row.prefix)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `update comment_block_state set owed_at = $1`, time.Now()); err != nil {
		t.Fatal(err)
	}
	out, failures := run(t, database, dividingOtherwise(), Options{SmallTexts: 1}, nil)
	if len(failures) != 1 || !strings.HasPrefix(failures[0], "the small texts") || out.Small[comments].Compared != 0 {
		t.Errorf("no comment with usable blocks: %q and %+v", failures, out.Small[comments])
	}
}

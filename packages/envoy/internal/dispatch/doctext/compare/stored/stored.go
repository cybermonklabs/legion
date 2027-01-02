// Package stored compares both copies of the code that reads and writes Markdown on the texts that a
// database holds. What it reports holds counts, kinds, times and sizes, and no text and no id.
package stored

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/pagedread"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Options is how much a comparison reads. Seed decides the order of the texts. SmallTexts is how many
// comments and questions must be compared. Limit is the most documents, and the most comments and
// questions together, that it reads, and 0 is each one. After is where an earlier run with the same Seed
// stopped. After each transaction it reads nothing for Rest times as long as the transaction took.
type Options struct {
	Seed       int64
	SmallTexts int
	Limit      int
	After      Position
	Rest       int
}

const (
	documentsPart  = "documents"
	smallTextsPart = "small-texts"
)

// Position is how far a run came: through the texts of Part up to Place, in the order of its Seed. It
// names no text. The zero Position is the start.
type Position struct {
	Part  string
	Place int64
}

// MarshalText writes the position as UnmarshalText reads it, and the start as an empty text.
func (p Position) MarshalText() ([]byte, error) {
	if p.Part == "" {
		return nil, nil
	}
	return []byte(p.Part + ":" + strconv.FormatInt(p.Place, 10)), nil
}

// UnmarshalText refuses a text that no Position writes.
func (p *Position) UnmarshalText(written []byte) error {
	part, number, _ := strings.Cut(string(written), ":")
	place, err := strconv.ParseInt(number, 10, 64)
	if err != nil || part != documentsPart && part != smallTextsPart {
		return fmt.Errorf("a position is %s:<number> or %s:<number>", documentsPart, smallTextsPart)
	}
	*p = Position{Part: part, Place: place}
	return nil
}

// SmallTexts is what was found for one kind of small text. Sampled is Compared and Unusable together: a
// text is unusable where its stored blocks are missing or are those of an older text, so that no
// server can list them.
type SmallTexts struct {
	Sampled                  int               `json:"sampled"`
	Compared                 int               `json:"compared"`
	Unusable                 int               `json:"unusable"`
	Different                int               `json:"different"`
	UnusableDividedOtherwise int               `json:"unusableDividedOtherwise"`
	RefusedByBoth            map[string]int    `json:"refusedByBoth"`
	EmojiBesideMarks         compare.FormCount `json:"emojiBesideMarks"`
	compare.Unanswered
}

// Comparison compares Documents.Pmdoc and Documents.Editor on the texts of a database. Print takes the
// parts of the report: what was found so far at least each minute, with the Position that it holds up to
// after it, and each part once more when it is complete.
type Comparison struct {
	Documents compare.Documents
	Clock     clock.Clock
	Options   Options
	Print     func(part string, found any) error

	list listing
	size sizes
}

type listing func(ctx context.Context, q store.Queryer, texts *doctext.Texts, kind refs.ItemKind, ids []string) ([]refs.ItemBlockList, error)

func listStored(ctx context.Context, q store.Queryer, _ *doctext.Texts, kind refs.ItemKind, ids []string) ([]refs.ItemBlockList, error) {
	return refs.ListItemBlocks(ctx, q, kind, ids)
}

type sizes struct{ documents, versions, small, pace int }

var pageSizes = sizes{documents: 50, versions: 20, small: 200}

const printedEvery = time.Minute

type reading struct {
	Comparison
	pages     *pagedread.Reader
	pmdoc     *doctext.Texts
	editor    *doctext.Texts
	documents *compare.Report
	texts     DocumentTexts
	asked     *QuestionForms
	small     map[string]*SmallTexts
	printed   time.Time
}

// Run compares the documents and then the small texts, and counts the questions that only one copy
// finds. It answers why the comparison failed, and no reason where it read everything and both copies
// gave the same. begin opens a read-only transaction. Run opens one for each page, ends it before a copy
// reads the page, and rests. A page that a replica cancels is read again. Its error is one of the
// database, of Print or of ctx, or says that the pages take more than three times as long as the first
// ones, or that a row policy holds the login: rows would be missing without an error.
func (c Comparison) Run(ctx context.Context, begin func(context.Context) (pgx.Tx, error)) (failures []string, err error) {
	r := &reading{
		Comparison: c, pmdoc: doctext.NewTexts(c.Documents.Pmdoc), editor: doctext.NewTexts(c.Documents.Editor),
		asked: newQuestionForms(), small: map[string]*SmallTexts{}, printed: c.Clock.Now(),
	}
	if r.list == nil {
		r.list = listStored
	}
	if r.size == (sizes{}) {
		r.size = pageSizes
	}
	r.pages = &pagedread.Reader{Begin: begin, Clock: c.Clock, Rest: c.Options.Rest, FirstPages: r.size.pace}
	for _, kind := range smallKinds {
		r.small[kind] = &SmallTexts{RefusedByBoth: map[string]int{}}
	}
	if err := r.pages.Page(ctx, "login", r.refuseLimitedLogin); err != nil {
		return nil, err
	}
	if err := r.pages.Page(ctx, "projects", r.readProjects); err != nil {
		return nil, err
	}
	r.documents = compare.NewReport(r.Documents, c.Clock)
	seen, err := r.control(ctx)
	if err != nil || seen != (control{true, true, true}) {
		failures = append(failures, "the control: the copies are one, one of them does not know a typed block or gave no answer, or a planted difference is not seen")
	}
	if err := r.Print("control", seen); err != nil {
		return nil, err
	}
	if r.Options.After.Part != smallTextsPart {
		if err := r.readDocuments(ctx); err != nil {
			return nil, err
		}
		if !r.documents.Passed() {
			failures = append(failures, "the documents: a fault, a call without an answer, or no document")
		}
		if len(r.documents.PlaceForms) > 0 {
			failures = append(failures, "the documents: a stored text has a form in which the server's Go code gives a block another end (placeForms), so somebody must decide whether that is repaired or stands in the spec")
		}
	}
	if err := r.readSmallTexts(ctx); err != nil {
		return nil, err
	}
	compared, limited := 0, r.documents.PastLimit+r.asked.pastLimit()
	for _, kind := range smallKinds {
		found := r.small[kind]
		compared += found.Compared
		limited += found.PastLimit
		if found.Different > 0 || found.WithoutAnswer > 0 {
			failures = append(failures, kind+": another list of blocks, or a call without an answer")
		}
	}
	if compared < r.Options.SmallTexts || r.small[comments].Compared == 0 {
		failures = append(failures, fmt.Sprintf("the small texts: %d could be compared, and %d must be, with a comment among them", compared, r.Options.SmallTexts))
	}
	if limited > 0 {
		failures = append(failures, fmt.Sprintf("the limits: %d calls on stored texts passed the limits of time and memory of the editor's code", limited))
	}
	if !r.asked.passed() {
		failures = append(failures, "the questions: a text in which one copy finds other questions, or a call without an answer")
	}
	if r.Options.Limit > 0 || r.Options.After != (Position{}) {
		failures = append(failures, "the run: it read a part of the texts, because of a limit or an earlier run's position")
	}
	return failures, r.pages.Page(ctx, "login", r.refuseLimitedLogin)
}

func (r *reading) cameTo(position Position, complete bool) error {
	now := r.Clock.Now()
	if !complete && now.Sub(r.printed) < printedEvery {
		return nil
	}
	r.printed = now
	parts := []string{documentsPart}
	if position.Part == smallTextsPart {
		parts = smallKinds
	}
	for _, part := range parts {
		var found any = r.small[part]
		if part == documentsPart {
			found = r.documents
		}
		if err := r.Print(part, found); err != nil {
			return err
		}
	}
	if position.Part == documentsPart {
		if err := r.Print("the newest text of each document", r.texts); err != nil {
			return err
		}
	}
	if err := r.Print("questions that one copy finds", r.asked); err != nil {
		return err
	}
	if err := r.Print("reads", r.pages.Reads); err != nil {
		return err
	}
	return r.Print("position", position)
}

var readTables = []string{
	"projects", "artifact_versions", "artifact_version_forms", "artifact_reviews",
	"comments", "comment_blocks", "comment_block_state", "asks", "ask_blocks", "ask_block_state", "document_blocks",
}

func (r *reading) refuseLimitedLogin(ctx context.Context, tx pgx.Tx) error {
	var role string
	var held []string
	if err := tx.QueryRow(ctx, `
		select current_user::text, coalesce(array_agg(name) filter (where pg_catalog.row_security_active('public.' || name)), '{}')
		from unnest($1::text[]) name
	`, readTables).Scan(&role, &held); err != nil {
		return fmt.Errorf("ask whether a row policy holds the login: %w", err)
	}
	if len(held) > 0 {
		return fmt.Errorf("the row policies of %s hold the role %s, so the report could miss texts without an error: connect as the role that owns the tables or as one with BYPASSRLS", strings.Join(held, ", "), role)
	}
	return nil
}

func (r *reading) readProjects(ctx context.Context, tx pgx.Tx) error {
	rows, err := tx.Query(ctx, `select key from projects`)
	if err != nil {
		return fmt.Errorf("list the projects: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list the projects: %w", err)
	}
	r.Documents.Projects = make(map[string]bool, len(keys))
	for _, key := range keys {
		r.Documents.Projects[key] = true
	}
	return nil
}

const controlText = "CORE-1\n\n:::ask{#q1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich?\n:::\n"

type control struct {
	TwoCopies   bool `json:"twoCopies"`
	ReadAlike   bool `json:"readAlike"`
	PlantedSeen bool `json:"plantedSeen"`
}

func (r *reading) control(ctx context.Context) (found control, err error) {
	found.TwoCopies = r.Documents.Pmdoc.Writer() != r.Documents.Editor.Writer()
	server, err := itemblocks.Split(ctx, r.pmdoc, controlText)
	if err != nil {
		return found, err
	}
	editor, err := itemblocks.Split(ctx, r.editor, controlText)
	if err != nil {
		return found, err
	}
	whole, err := r.Documents.Compare(ctx, controlText)
	if err != nil {
		return found, err
	}
	found.ReadAlike = slices.Equal(server, editor) && len(server) == 2 && server[1].Type == "ask" && whole.Written && len(whole.Faults) == 0
	more := r.Documents
	more.Editor = planting{more.Editor}
	if editor, err = itemblocks.Split(ctx, doctext.NewTexts(more.Editor), controlText); err != nil {
		return found, err
	}
	whole, err = more.Compare(ctx, controlText)
	found.PlantedSeen = !slices.Equal(server, editor) && len(whole.Faults) > 0
	return found, err
}

type planting struct{ doctext.Codec }

func (p planting) Read(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
	pieces = slices.Clone(pieces)
	for index := range pieces {
		pieces[index].Markdown += "\nplanted\n"
	}
	return p.Codec.Read(ctx, pieces)
}

type item struct {
	Kind  string
	ID    string
	Place int64
	Drawn bool
}

func (r *reading) listInOrder(ctx context.Context, part, statement string) (items []item, last Position, err error) {
	if err := r.pages.Page(ctx, "list", func(ctx context.Context, tx pgx.Tx) (err error) {
		items, err = queryRows(ctx, tx, pgx.RowToStructByPos[item], statement, r.Options.Seed)
		return err
	}); err != nil {
		return nil, last, fmt.Errorf("list the %s: %w", part, err)
	}
	last = Position{Part: part, Place: math.MinInt64}
	if r.Options.After.Part == part {
		last = r.Options.After
		items = slices.DeleteFunc(items, func(item item) bool { return item.Place <= last.Place })
	}
	if r.Options.Limit > 0 {
		items = items[:min(len(items), r.Options.Limit)]
	}
	return items, last, nil
}

func queryRows[T any](ctx context.Context, tx pgx.Tx, row pgx.RowToFunc[T], statement string, args ...any) ([]T, error) {
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, row)
}

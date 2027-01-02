// Package stored compares both copies of the code that reads and writes Markdown on the texts that a
// database holds. What it reports holds counts, kinds, times and sizes, and no text and no id.
package stored

import (
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// Options is how much a comparison reads. Seed decides the order of the documents and which small texts
// it takes. Documents is the most versions that it reads, and 0 is each one. SmallTexts is how many
// comments and questions it must compare.
type Options struct {
	Seed       int64
	Documents  int
	SmallTexts int
}

// Seen is how many rows the login saw.
type Seen struct {
	Versions  int `json:"versions"`
	Comments  int `json:"comments"`
	Questions int `json:"questions"`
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
	WithoutAnswer            int               `json:"withoutAnswer"`
	EmojiBesideMarks         compare.FormCount `json:"emojiBesideMarks"`
}

// Comparison compares documents.Pmdoc and documents.Editor on what a transaction sees. Print takes each
// part of the report once it is complete.
type Comparison struct {
	Documents compare.Documents
	Clock     clock.Clock
	Options   Options
	Print     func(part string, found any) error

	list listing
}

// listing gives the blocks that a server lists of items, where it reads Markdown with texts.
type listing func(ctx context.Context, q store.Queryer, texts *doctext.Texts, kind refs.ItemKind, ids []string) ([]refs.ItemBlockList, error)

func listStored(ctx context.Context, q store.Queryer, _ *doctext.Texts, kind refs.ItemKind, ids []string) ([]refs.ItemBlockList, error) {
	return refs.ListItemBlocks(ctx, q, kind, ids)
}

// Run compares the documents and then the small texts. It answers why the comparison failed, and no
// reason where both copies gave the same. Its error is one of the database or of Print.
func (c Comparison) Run(ctx context.Context, tx pgx.Tx) (failures []string, err error) {
	if c.list == nil {
		c.list = listStored
	}
	var seen Seen
	if err := tx.QueryRow(ctx, `
		select (select count(*) from artifact_versions), (select count(*) from comments), (select count(*) from asks)
	`).Scan(&seen.Versions, &seen.Comments, &seen.Questions); err != nil {
		return nil, fmt.Errorf("count the rows that the login sees: %w", err)
	}
	if err := c.Print("seen", seen); err != nil {
		return nil, err
	}
	differs, err := c.controlDiffers(ctx)
	if err != nil || !differs {
		failures = append(failures, "the control: both copies divide a table under a paragraph alike, or one gave no answer")
	}
	if err := c.Print("control", map[string]bool{"different": differs}); err != nil {
		return nil, err
	}
	documents, err := c.compareDocuments(ctx, tx)
	if err != nil {
		return nil, err
	}
	if !documents.Passed() {
		failures = append(failures, "the documents: a fault, a call without an answer, or no document")
	}
	if err := c.Print("documents", documents); err != nil {
		return nil, err
	}
	small, err := c.compareSmallTexts(ctx, tx)
	if err != nil {
		return nil, err
	}
	compared := 0
	for _, kind := range smallKinds {
		found := small[kind]
		compared += found.Compared
		if found.Different > 0 || found.WithoutAnswer > 0 {
			failures = append(failures, kind+": another list of blocks, or a call without an answer")
		}
		if err := c.Print(kind, found); err != nil {
			return nil, err
		}
	}
	if compared < c.Options.SmallTexts || small[comments].Compared == 0 {
		failures = append(failures, fmt.Sprintf("the small texts: %d could be compared, and %d must be, with a comment among them", compared, c.Options.SmallTexts))
	}
	return failures, nil
}

const controlText = "words\n| a | b |\n| - | - |\n| 1 | 2 |\n"

func (c Comparison) controlDiffers(ctx context.Context) (bool, error) {
	server, err := itemblocks.Split(ctx, doctext.NewTexts(c.Documents.Pmdoc), controlText)
	if err != nil {
		return false, err
	}
	editor, err := itemblocks.Split(ctx, doctext.NewTexts(c.Documents.Editor), controlText)
	return !slices.Equal(server, editor), err
}

var latestAndApproved = `
	select v.artifact_id::text, v.number from artifact_versions v
	where ` + versions.IsDocument("v") + ` and (
		not exists (select from artifact_versions later where later.artifact_id = v.artifact_id and later.number > v.number)
		or exists (select from artifact_reviews r where r.artifact_id = v.artifact_id and r.version = v.number and r.state = 'approved')
	)
	order by hashtextextended(v.artifact_id::text, $1), v.artifact_id, v.number limit $2`

func (c Comparison) compareDocuments(ctx context.Context, tx pgx.Tx) (*compare.Report, error) {
	type version struct {
		Document string
		Number   int
	}
	limit := c.Options.Documents
	if limit == 0 {
		limit = math.MaxInt32
	}
	rows, err := tx.Query(ctx, latestAndApproved, c.Options.Seed, limit)
	if err != nil {
		return nil, fmt.Errorf("list the latest and the approved versions: %w", err)
	}
	listed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[version])
	if err != nil {
		return nil, fmt.Errorf("list the latest and the approved versions: %w", err)
	}
	report := compare.NewReport(c.Documents, c.Clock)
	for _, version := range listed {
		var markdown string
		if err := tx.QueryRow(ctx, `select `+versions.TextOf("v")+` from artifact_versions v where v.artifact_id = $1::uuid and v.number = $2`,
			version.Document, version.Number).Scan(&markdown); err != nil {
			return nil, fmt.Errorf("read one version: %w", err)
		}
		report.Add(ctx, markdown)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return report, nil
}

const (
	comments       = "comments"
	formerMessages = "former messages"
	questions      = "questions"
	portion        = 200
)

var smallKinds = []string{comments, formerMessages, questions}

type item struct {
	Kind  string
	ID    string
	Place int64
}

const drawnItems = `
	select kind, id::text, place from (
		select kind, id, hashtextextended(id::text, $1) as place from (
			select case when moved then '` + formerMessages + `' else '` + comments + `' end as kind, id from comments where deleted_at is null and body <> ''
			union all select '` + questions + `', id from asks
		) text
	) drawn
	where (place, id) > ($2, $3::uuid) order by place, id limit $4`

func (c Comparison) compareSmallTexts(ctx context.Context, tx pgx.Tx) (map[string]*SmallTexts, error) {
	found := map[string]*SmallTexts{}
	for _, kind := range smallKinds {
		found[kind] = &SmallTexts{RefusedByBoth: map[string]int{}}
	}
	last, missing := item{ID: "00000000-0000-0000-0000-000000000000", Place: math.MinInt64}, c.Options.SmallTexts
	for missing > 0 {
		rows, err := tx.Query(ctx, drawnItems, c.Options.Seed, last.Place, last.ID, missing)
		if err != nil {
			return nil, fmt.Errorf("draw small texts: %w", err)
		}
		drawn, err := pgx.CollectRows(rows, pgx.RowToStructByPos[item])
		if err != nil {
			return nil, fmt.Errorf("draw small texts: %w", err)
		}
		if len(drawn) == 0 {
			return found, nil
		}
		last, missing = drawn[len(drawn)-1], 0
		for some := range slices.Chunk(drawn, portion) {
			for _, kind := range smallKinds {
				var ids []string
				for _, item := range some {
					if item.Kind == kind {
						ids = append(ids, item.ID)
					}
				}
				if len(ids) == 0 {
					continue
				}
				unusable := found[kind].Unusable
				if err := c.compareItems(ctx, tx, kind, ids, found[kind]); err != nil {
					return nil, err
				}
				missing += found[kind].Unusable - unusable
			}
		}
	}
	return found, nil
}

func (c Comparison) compareItems(ctx context.Context, tx pgx.Tx, kind string, ids []string, found *SmallTexts) error {
	itemKind := refs.ItemComment
	if kind == questions {
		itemKind = refs.ItemAsk
	}
	pmdoc, editor := doctext.NewTexts(c.Documents.Pmdoc), doctext.NewTexts(c.Documents.Editor)
	server, err := c.list(ctx, tx, pmdoc, itemKind, ids)
	if err != nil {
		return err
	}
	other, err := c.list(ctx, tx, editor, itemKind, ids)
	if err != nil {
		return err
	}
	bodies := map[string]string{}
	if itemKind == refs.ItemComment {
		if bodies, err = bodiesOf(ctx, tx, ids); err != nil {
			return err
		}
	}
	for index, list := range server {
		found.Sampled++
		usable := list.Indexed && other[index].Indexed
		if usable {
			found.Compared++
			if !slices.Equal(list.Blocks, other[index].Blocks) {
				found.Different++
			}
		} else {
			found.Unusable++
		}
		if body := bodies[list.ItemID]; body != "" {
			if err := c.readSmallText(ctx, pmdoc, editor, body, usable, found); err != nil {
				found.WithoutAnswer++
			}
		}
	}
	return ctx.Err()
}

func (c Comparison) readSmallText(ctx context.Context, pmdoc, editor *doctext.Texts, body string, usable bool, found *SmallTexts) error {
	piece := []doctext.Piece{{Markdown: body, Source: doctext.Stored, Place: doctext.Whole}}
	read, err := c.Documents.Pmdoc.Read(ctx, piece)
	if err != nil {
		return err
	}
	other, err := c.Documents.Editor.Read(ctx, piece)
	if err != nil {
		return err
	}
	if read[0].Refused != nil && other[0].Refused != nil {
		found.RefusedByBoth[compare.RefusalKind(read[0].Refused)]++
	}
	blocks, err := itemblocks.Split(ctx, pmdoc, body)
	if err != nil {
		return err
	}
	otherBlocks, err := itemblocks.Split(ctx, editor, body)
	if err != nil {
		return err
	}
	otherwise := !slices.Equal(blocks, otherBlocks)
	if !usable && otherwise {
		found.UnusableDividedOtherwise++
	}
	if slices.ContainsFunc(read[0].Blocks, compare.EmojiBesideAMark) {
		found.EmojiBesideMarks.Texts++
		if otherwise {
			found.EmojiBesideMarks.Different++
		}
	}
	return nil
}

func bodiesOf(ctx context.Context, tx pgx.Tx, ids []string) (map[string]string, error) {
	rows, err := tx.Query(ctx, `select id::text, body from comments where id = any($1::uuid[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("read %d comments: %w", len(ids), err)
	}
	bodies := map[string]string{}
	var id, body string
	if _, err := pgx.ForEachRow(rows, []any{&id, &body}, func() error { bodies[id] = body; return nil }); err != nil {
		return nil, fmt.Errorf("read %d comments: %w", len(ids), err)
	}
	return bodies, nil
}

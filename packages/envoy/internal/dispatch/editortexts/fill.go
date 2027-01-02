package editortexts

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/blockcut"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pagedread"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// Fill reads the newest version of each document with a long text, and keeps which of those texts Codec
// writes as they stand. It changes no document and makes no version. Pages reads the documents, and
// Begin opens the transaction that keeps the sums of one. Limit, where it is not 0, is how many documents
// Run reads at most.
type Fill struct {
	Codec doctext.Codec
	Pages *pagedread.Reader
	Begin func(context.Context) (pgx.Tx, error)
	Limit int
}

// Filled is what a Fill did: how many documents it looked at, how many of them have a long text, how
// many long texts Codec writes as they stand, and how many documents it kept those of. Refused documents
// are those that Codec does not read, or writes as another document. After is the last document that it
// finished.
type Filled struct {
	Documents int    `json:"documents"`
	Long      int    `json:"long"`
	Texts     int    `json:"texts"`
	Kept      int    `json:"kept"`
	Refused   int    `json:"refused"`
	After     string `json:"after"`
}

const fillPage = 20

var newestTexts = `
	select a.id::text, newest.text
	from artifacts a
	left join lateral (
		select case when octet_length(read.text) >= $3 then read.text end as text
		from (select v.* from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v
		cross join lateral (select ` + versions.TextOf("v") + ` as text) read
		where ` + versions.IsDocument("v") + ` and ` + versions.DocumentSizeOf("v") + ` >= $3
	) newest on true
	where a.id > $1::uuid
	order by a.id limit $2`

const keepStandingStatement = `
	insert into document_editor_texts as kept (artifact_id, written)
	select id, $2::bytea[] from artifacts where id = $1
	on conflict (artifact_id) do update
	set written = array(select distinct sum from unnest(kept.written || excluded.written) known (sum) order by sum)`

type newest struct {
	id   string
	text *string
}

// Run goes on after the document after, which is the nil UUID at the start, and calls done after each
// page. Its error is one of the database, of Codec or of done, or pagedread.ErrSlower.
func (f Fill) Run(ctx context.Context, after string, done func(Filled) error) error {
	filled := Filled{After: after}
	for f.Limit == 0 || filled.Documents < f.Limit {
		size := fillPage
		if f.Limit > 0 {
			size = min(size, f.Limit-filled.Documents)
		}
		page, paused := f.page(ctx, filled.After, size)
		if paused != nil && !errors.Is(paused, pagedread.ErrSlower) {
			return fmt.Errorf("read the documents after %s: %w", filled.After, paused)
		}
		for _, document := range page {
			if err := f.keep(ctx, document, &filled); err != nil {
				return fmt.Errorf("keep the long texts of document %s: %w", document.id, err)
			}
		}
		if err := done(filled); err != nil || paused != nil {
			return cmp.Or(err, paused)
		}
		if len(page) < size {
			return nil
		}
	}
	return nil
}

func (f Fill) page(ctx context.Context, after string, size int) (page []newest, err error) {
	err = f.Pages.Page(ctx, "newest texts", func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, newestTexts, after, size, blockcut.Large)
		if err != nil {
			return err
		}
		page, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (found newest, err error) {
			return found, row.Scan(&found.id, &found.text)
		})
		return err
	})
	return page, err
}

func (f Fill) keep(ctx context.Context, document newest, filled *Filled) error {
	filled.Documents++
	filled.After = document.id
	if document.text == nil || !slices.ContainsFunc(strings.Split(*document.text, "\n\n"), func(part string) bool { return len(part) >= blockcut.Large }) {
		return nil
	}
	filled.Long++
	readings, err := f.Codec.Read(ctx, []doctext.Piece{{Markdown: *document.text, Source: doctext.Stored, Place: doctext.Whole, WriteBack: true}})
	if err != nil {
		return err
	}
	if reading := readings[0]; reading.Refused != nil || reading.Written == nil || !reading.Written.Same {
		filled.Refused++
		return nil
	}
	sums := blockcut.Standing(*document.text, readings[0])
	if len(sums) == 0 {
		return nil
	}
	filled.Texts += len(sums)
	filled.Kept++
	tx, err := f.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, keepStandingStatement, document.id, sums); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

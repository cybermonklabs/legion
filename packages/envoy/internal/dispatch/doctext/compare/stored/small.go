package stored

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/compare"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	comments       = "comments"
	formerMessages = "former messages"
	questions      = "questions"
)

var smallKinds = []string{comments, formerMessages, questions}

const everySmallText = `
	select kind, id::text, hashtextextended(id::text, $1) as place, drawn from (
		select case when moved then '` + formerMessages + `' else '` + comments + `' end as kind, id, deleted_at is null and body <> '' as drawn from comments
		union all select '` + questions + `', id, true from asks
	) text order by place, id`

const commentTexts = `
	select id::text, octet_length(body), case when id = any($2::uuid[]) or strpos(body, ':::ask') > 0 then body else '' end
	from comments where id = any($1::uuid[])`

const questionTexts = `
	select written.text from asks cross join lateral (
		select question as text
		union all select part #>> '{}' from jsonb_path_query(options, 'strict $.**') part where jsonb_typeof(part) = 'string'
		union all select part #>> '{}' from jsonb_path_query(answer, 'strict $.**') part where jsonb_typeof(part) = 'string'
	) written where asks.id = any($1::uuid[]) and strpos(written.text, ':::ask') > 0`

type listed struct {
	kind           string
	server, editor []refs.ItemBlockList
}

func (r *reading) readSmallTexts(ctx context.Context) error {
	items, last, err := r.listInOrder(ctx, smallTextsPart, everySmallText)
	if err != nil {
		return err
	}
	missing := r.Options.SmallTexts
	for some := range slices.Chunk(items, r.size.small) {
		var commented, asked, drawn []string
		byKind := map[string][]string{}
		for _, item := range some {
			if item.Kind == questions {
				asked = append(asked, item.ID)
			} else {
				commented = append(commented, item.ID)
			}
			if item.Drawn && missing > 0 {
				drawn = append(drawn, item.ID)
				byKind[item.Kind] = append(byKind[item.Kind], item.ID)
			}
		}
		var bodies map[string]string
		var written []string
		var lists []listed
		var byteCount int
		if err := r.pages.Page(ctx, "small", func(ctx context.Context, tx pgx.Tx) error {
			bodies, lists, byteCount = map[string]string{}, nil, 0
			rows, err := tx.Query(ctx, commentTexts, commented, drawn)
			if err != nil {
				return err
			}
			var id, body string
			var size int
			if _, err := pgx.ForEachRow(rows, []any{&id, &size, &body}, func() error {
				bodies[id] = body
				byteCount += size
				return nil
			}); err != nil {
				return err
			}
			if written, err = queryRows(ctx, tx, pgx.RowTo[string], questionTexts, asked); err != nil {
				return err
			}
			for _, kind := range smallKinds {
				if len(byKind[kind]) == 0 {
					continue
				}
				list, err := r.listBoth(ctx, tx, kind, byKind[kind])
				if err != nil {
					return err
				}
				lists = append(lists, list)
			}
			return nil
		}); err != nil {
			return fmt.Errorf("read %d comments and questions: %w", len(some), err)
		}
		r.pages.Reads.Rows += len(some)
		r.pages.Reads.Bytes += byteCount
		r.asked.Comments.Rows += len(commented)
		r.asked.Questions.Rows += len(asked)
		for _, body := range bodies {
			r.askWhereAsked(ctx, body, &r.asked.Comments)
		}
		for _, markdown := range written {
			r.askWhereAsked(ctx, markdown, &r.asked.Questions)
		}
		for _, list := range lists {
			missing -= r.compareLists(ctx, list, bodies)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		last.Place = some[len(some)-1].Place
		if err := r.cameTo(last, false); err != nil {
			return err
		}
	}
	return r.cameTo(last, true)
}

func (r *reading) listBoth(ctx context.Context, tx pgx.Tx, kind string, ids []string) (list listed, err error) {
	itemKind := refs.ItemComment
	if kind == questions {
		itemKind = refs.ItemAsk
	}
	list.kind = kind
	if list.server, err = r.list(ctx, tx, r.pmdoc, itemKind, ids); err != nil {
		return list, err
	}
	list.editor, err = r.list(ctx, tx, r.editor, itemKind, ids)
	return list, err
}

func (r *reading) compareLists(ctx context.Context, list listed, bodies map[string]string) (compared int) {
	found := r.small[list.kind]
	for index, server := range list.server {
		editor := list.editor[index]
		found.Sampled++
		usable := server.Indexed && editor.Indexed
		if usable {
			compared++
			if !slices.Equal(server.Blocks, editor.Blocks) {
				found.Different++
			}
		} else {
			found.Unusable++
		}
		if body := bodies[server.ItemID]; body != "" {
			if err := r.readSmallText(ctx, body, usable, found); err != nil {
				found.Unanswered.Add(err)
			}
		}
	}
	found.Compared += compared
	return compared
}

func (r *reading) readSmallText(ctx context.Context, body string, usable bool, found *SmallTexts) error {
	piece := []doctext.Piece{{Markdown: body, Source: doctext.Stored, Place: doctext.Whole}}
	read, err := r.Documents.Pmdoc.Read(ctx, piece)
	if err != nil {
		return err
	}
	other, err := r.Documents.Editor.Read(ctx, piece)
	if err != nil {
		return err
	}
	if read[0].Refused != nil && other[0].Refused != nil {
		found.RefusedByBoth[compare.RefusalKind(read[0].Refused)]++
	}
	blocks, err := itemblocks.Split(ctx, r.pmdoc, body)
	if err != nil {
		return err
	}
	otherBlocks, err := itemblocks.Split(ctx, r.editor, body)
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

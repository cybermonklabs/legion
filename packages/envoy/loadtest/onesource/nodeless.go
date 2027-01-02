package onesource

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
)

const guardOfComments = "comments_follow_graph"

func nodeless(ctx context.Context, db *pgx.Conn, kind Word, ids []string) (faults []Difference, owed int, err error) {
	if kind == aComment && len(ids) > 0 {
		columns, err := columnsOf(ctx, db, "public."+tableOf[kind])
		if err != nil {
			return nil, 0, err
		}
		if slices.Contains(columns, "moved") {
			waiting, err := column(ctx, db, `select id::text from public.comments where moved and id = any($1::uuid[]) and not exists (
				select from pg_trigger t join pg_proc p on p.oid = t.tgfoid where t.tgrelid = 'public.comments'::regclass and position('`+guardOfComments+`' in p.prosrc) > 0)`, ids)
			if err != nil {
				return nil, 0, Fail("the comments that a worker still owes a node", err)
			}
			ids, owed = lacking(ids, waiting), len(waiting)
		}
	}
	for _, id := range ids {
		faults = append(faults, Difference{kind, id, []string{factNode}})
	}
	return faults, owed, nil
}

package partition

import (
	"context"

	"github.com/jackc/pgx/v5"
)

const meaningVectorsPartitionAttachLockKey int64 = 0x4d56454350415254

func attachMeaningVectorPartitionInTx(ctx context.Context, tx pgx.Tx, key, table string) error {
	if _, err := tx.Exec(ctx, `set local lock_timeout='500ms'`); err != nil {
		return err
	}
	var locked bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, meaningVectorsPartitionAttachLockKey).Scan(&locked); err != nil {
		return err
	}
	if !locked {
		return nil
	}
	var attached bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from pg_inherits h join pg_class c on c.oid=h.inhrelid
		join pg_namespace n on n.oid=c.relnamespace where h.inhparent='public.meaning_vectors'::regclass
		and n.nspname='public' and c.relname=$1)`, table).Scan(&attached); err != nil {
		return err
	}
	if attached {
		return nil
	}
	if _, err := tx.Exec(ctx, `lock table public.meaning_vectors_default in access exclusive mode`); err != nil {
		return err
	}
	var literal string
	if err := tx.QueryRow(ctx, `select quote_literal($1::text)`, key).Scan(&literal); err != nil {
		return err
	}
	child := pgx.Identifier{"public", table}.Sanitize()
	constraint := pgx.Identifier{table + "_project_check"}.Sanitize()
	if _, err := tx.Exec(ctx, `create table `+child+` (like public.meaning_vectors including all)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `alter table `+child+` add constraint `+constraint+` check (project_key = `+literal+`)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `with moved as (delete from public.meaning_vectors_default where project_key=$1
		returning project_key, kind, id, owner_id, author_kind, model, embedding),
		copied as (insert into `+child+` (project_key, kind, id, owner_id, author_kind, model, embedding)
		  select * from moved returning kind, id)
		insert into public.meaning_vectors_owner_repairs (kind, owner_id)
		select distinct kind, case when kind = 'issue' then id else split_part(id, '#', 1) end from copied`, key); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `alter table public.meaning_vectors attach partition `+child+` for values in (`+literal+`)`)
	return err
}

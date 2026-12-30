package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var copyDeltaSearchSQL = `
create or replace function pg_temp.loadtest_delta_search(ids uuid[]) returns void
language plpgsql as $f$
declare
	v uuid;
begin
	foreach v in array ids loop
		begin
			update public.artifact_versions t set ` + versions.SetSearch(`search_vector('', search_document_text(`+versions.TextOf("t")+`))`) + `
			 where t.id = v;
		exception when data_corrupted or character_not_in_repertoire then
			null;
		end;
	end loop;
end
$f$`

func rebuildDeltaSearch(ctx context.Context, tx pgx.Tx, where string, args ...any) error {
	if _, err := tx.Exec(ctx, copyDeltaSearchSQL); err != nil {
		return fmt.Errorf("make the rebuild of the delta versions' search vectors: %w", err)
	}
	if _, err := tx.Exec(ctx, `select pg_temp.loadtest_delta_search(array(select t.id from public.artifact_versions t
		where `+versions.IsDocument("t")+` and not `+versions.IsWhole("t")+` and (`+where+`)))`, args...); err != nil {
		return fmt.Errorf("rebuild the delta versions' search vectors: %w", err)
	}
	return nil
}

func rebuildPrivateDeltaSearch(ctx context.Context, pool *store.Pool, privateProjects []string) error {
	where, err := scrubWhereClause(copyRules["artifact_versions"])
	if err != nil {
		return err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := rebuildDeltaSearch(ctx, tx, where, privateProjects); err != nil {
		return fmt.Errorf("private documents: %w", err)
	}
	return tx.Commit(ctx)
}

const copyUnreadableVersionsNamed = 20

var copyUnreadableVersionsSQL = `
create function pg_temp.loadtest_unreadable_versions(m integer)
returns table (source_version text, replica integer, replica_artifact text, replica_number integer, failure text)
language plpgsql as $f$
declare
	v record;
	refusal text;
begin
	for v in
		select s.id as source_id, r.n as replica_n, a.id as replica_id, a.artifact_id, a.number
		from loadtest_copy.src_artifact_versions s
		cross join generate_series(1, m - 1) r(n)
		join public.artifact_versions a on a.id = md5(s.id::text || ':' || r.n)::uuid
		where ` + versions.IsDocument("a") + ` and not ` + versions.IsWhole("a") + `
		order by a.artifact_id, a.number
	loop
		begin
			perform ` + versions.TextOf("a") + ` from public.artifact_versions a where a.id = v.replica_id;
		exception when others then
			refusal := sqlerrm;
			begin
				perform ` + versions.TextOf("o") + ` from public.artifact_versions o where o.id = v.source_id;
				source_version := v.source_id::text;
				replica := v.replica_n;
				replica_artifact := v.artifact_id::text;
				replica_number := v.number;
				failure := refusal;
				return next;
			exception when others then
				null;
			end;
		end;
	end loop;
end
$f$`

// copyVersionFailureSQL makes the function version_failure of schema: the SQLSTATE with which the
// server refuses to read a version as corrupt, and null for one it reads. Every other failure stops
// the statement that asks, since a disk or a lock that fails says nothing of the version.
func copyVersionFailureSQL(schema string) string {
	return `
create or replace function ` + schema + `.version_failure(p_id uuid) returns text
language plpgsql stable as $f$
begin
	perform ` + versions.TextOf("v") + ` from public.artifact_versions v where v.id = p_id;
	return null;
exception when data_corrupted or character_not_in_repertoire then
	return sqlstate;
end
$f$`
}

// copyReadable is true for the version alias where the server reads it, by schema's version_failure.
func copyReadable(schema, alias string) string {
	return "(" + versions.IsWhole(alias) + " or " + schema + ".version_failure(" + alias + ".id) is null)"
}

// copyReadableText is the text of the version alias, and null where the server refuses it as corrupt.
func copyReadableText(schema, alias string) string {
	return "case when " + copyReadable(schema, alias) + " then " + versions.TextOf(alias) + " end"
}

// countUnreadableVersions counts what the scrub hides: a private version it clears is refused for
// the one reason that is left, whatever the source's was.
func countUnreadableVersions(ctx context.Context, pool *store.Pool, explicitPrivate []string) (*copyUnreadableVersions, error) {
	privateProjects, err := resolvePrivateProjects(ctx, pool, explicitPrivate)
	if err != nil {
		return nil, err
	}
	where, err := scrubWhereClause(copyRules["artifact_versions"])
	if err != nil {
		return nil, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, copyVersionFailureSQL("pg_temp")); err != nil {
		return nil, fmt.Errorf("make the read of the unreadable versions: %w", err)
	}
	rows, err := tx.Query(ctx, `with read as materialized (
			select `+where+` as private, pg_temp.version_failure(t.id) as failure from public.artifact_versions t
			where `+versions.IsDocument("t")+` and not `+versions.IsWhole("t")+`)
		select private, failure, count(*) from read where failure is not null group by 1, 2`, privateProjects)
	if err != nil {
		return nil, fmt.Errorf("count the unreadable versions: %w", err)
	}
	counts := &copyUnreadableVersions{Private: map[string]int64{}, Public: map[string]int64{}}
	var private bool
	var failure string
	var count int64
	if _, err := pgx.ForEachRow(rows, []any{&private, &failure, &count}, func() error {
		if private {
			counts.Private[failure] = count
		} else {
			counts.Public[failure] = count
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("count the unreadable versions: %w", err)
	}
	return counts, nil
}

func checkReplicaDeltaVersions(ctx context.Context, pool *store.Pool, multiple int) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, copyUnreadableVersionsSQL); err != nil {
		return fmt.Errorf("make the read of the replicas' delta versions: %w", err)
	}
	rows, err := tx.Query(ctx, `select source_version, replica, replica_artifact, replica_number, failure, count(*) over ()
		from pg_temp.loadtest_unreadable_versions($1) limit $2`, multiple, copyUnreadableVersionsNamed)
	if err != nil {
		return fmt.Errorf("read the replicas' delta versions: %w", err)
	}
	var named []string
	var total int
	var source, artifact, failure string
	var replica, number int
	if _, err := pgx.ForEachRow(rows, []any{&source, &replica, &artifact, &number, &failure, &total}, func() error {
		named = append(named, fmt.Sprintf("version %d of document %s, replica %d of version %s (%s)", number, artifact, replica, source, failure))
		return nil
	}); err != nil {
		return fmt.Errorf("read the replicas' delta versions: %w", err)
	}
	if total == 0 {
		return nil
	}
	versionsWord, more := "versions", ""
	if total == 1 {
		versionsWord = "version"
	}
	if total > len(named) {
		more = fmt.Sprintf("; and %d more", total-len(named))
	}
	return fmt.Errorf("the server's read refuses %d replica delta %s whose source it reads, as the multiply rewrote a reference in a text the replica's delta is built from: %s%s",
		total, versionsWord, strings.Join(named, "; "), more)
}

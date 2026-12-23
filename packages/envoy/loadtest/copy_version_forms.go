package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func rehashPrivateVersionForms(ctx context.Context, pool *store.Pool, privateProjects []string, seedBase uint64) error {
	where, err := scrubWhereClause(copyRules["artifact_versions"])
	if err != nil {
		return err
	}
	rows, err := pool.Query(ctx, `select t.artifact_id::text from (select id as artifact_id from artifacts) t where `+where+` order by t.artifact_id`, privateProjects)
	if err != nil {
		return fmt.Errorf("list the private documents: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list the private documents: %w", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var inserts uint64
	scrub := func(insert string) string {
		inserts++
		return replacePrivateString(insert, hashScrubSeed(seedBase, "delta versions", "insert", inserts))
	}
	if err := versions.MapInserts(ctx, tx, documents, scrub); err != nil {
		return fmt.Errorf("replace the inserts of the private documents' delta versions: %w", err)
	}
	return tx.Commit(ctx)
}

// copyDeltaSearchSQL makes the function that sets the search vector of each delta version it is
// handed from the text that version's chain builds, as artifact_versions_search sets a whole
// version's: that trigger answers a null vector for the null markdown of each delta row the copy
// writes, the private scrub's update and each replica's insert. A chain the server's read refuses
// keeps the vector it holds, as it keeps its corrupt text.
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

// rebuildPrivateDeltaSearch rebuilds the search vector of every delta version of the private
// projects' documents, once the id rule has written the last of their text, so no vector holds a
// word the scrub replaced.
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

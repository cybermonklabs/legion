package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// rehashPrivateVersionForms replaces each string a delta version of a private document inserts
// with made-up text of the same byte length and lines (replacePrivateString), and records the
// SHA-256 of the text each delta then builds from the versions it applies to, whose text the
// private-text scrub replaced before it (versions.MapInserts). Each step of a chain still builds
// its recorded text_length, and a read of a delta version (artifact_version_text) refuses a step
// whose bytes do not hash to its text_sha256. A delta whose chain to a whole version is broken, or
// that builds no text of its recorded length, keeps the hash it has, so the copy reads it as
// corrupt, as the server reads it in the source.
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

// copyUnreadableVersionsNamed is how many replica versions a refusal of checkReplicaDeltaVersions
// names; it counts the rest.
const copyUnreadableVersionsNamed = 20

// copyUnreadableVersionsSQL makes the function that answers each delta version of a replica r
// (1 to m - 1) whose id the multiply gave as md5(source id || ':' || r), a document version not
// whole (versions.IsDocument, versions.IsWhole), that the server's read (versions.TextOf) refuses
// while it reads the source version, with the refusal's message.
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

// checkReplicaDeltaVersions refuses the copy when the server's read of a delta version of a
// replica fails while its read of the source version succeeds. A replica's delta holds its
// source's copies and inserts, but the multiply rewrites each reference in the text of the
// replica's version the delta applies to (remapTexts) and in its inserts (loadtest_copy.idsj), so
// a reference whose replica has a key of another length leaves the delta building other bytes. A
// delta the server cannot read in the source keeps that corruption in its replicas, as production
// has it, and is not named. It finds the replicas by the source rows the maps step recorded, so it
// runs before the rebuild drops them.
func checkReplicaDeltaVersions(ctx context.Context, pool *store.Pool, multiple int) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	// The rollback drops the function, which is all the transaction writes.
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

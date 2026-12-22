package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// rehashPrivateVersionForms records, in the form row of each delta version of a private document,
// the SHA-256 of the text its delta builds once the private-text scrub has replaced each string
// it inserts and the text of the versions it applies to (artifact_version_forms' TextCols and
// artifact_versions'), each with made-up text of the same byte length. Each step of a chain then
// still builds its recorded text_length, but a read of a delta version (artifact_version_text)
// refuses a step whose bytes do not hash to its text_sha256. A delta whose chain to a whole
// version is broken, or that builds no text of its recorded length, keeps the hash it has, so the
// copy reads it as corrupt, as the server reads it in the source.
func rehashPrivateVersionForms(ctx context.Context, pool *store.Pool, privateProjects []string) error {
	where, err := scrubWhereClause(copyRules["artifact_version_forms"])
	if err != nil {
		return err
	}
	// Every version of a document belongs to the document's project, so each version of a
	// document that holds a private delta row is private too and was scrubbed with it.
	rows, err := pool.Query(ctx, `
		with scrubbed as (
			select distinct v.artifact_id
			from artifact_version_forms t join artifact_versions v on v.id = t.version_id
			where t.text_form = 2 and v.markdown is null and `+where+`
		)
		select v.artifact_id::text, v.number, v.id::text, v.markdown, f.text_form, f.delta_base, f.delta::text, f.text_sha256, f.text_length
		from artifact_versions v
		join scrubbed s on s.artifact_id = v.artifact_id
		left join artifact_version_forms f on f.version_id = v.id
		order by v.artifact_id, v.number desc`, privateProjects)
	if err != nil {
		return fmt.Errorf("read the versions of the private documents that hold a delta version: %w", err)
	}
	defer rows.Close()

	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	batch := &pgx.Batch{}

	var artifact string
	var above int
	// base is the text of the version numbered one above the current row, nil where no text was
	// built for it: the chain from the document's newest whole version is broken there.
	var base *string
	for rows.Next() {
		var (
			doc, versionID  string
			number          int
			markdown, delta *string
			form, deltaBase *int
			length          *int
			sum             []byte
		)
		if err := rows.Scan(&doc, &number, &versionID, &markdown, &form, &deltaBase, &delta, &sum, &length); err != nil {
			return fmt.Errorf("read a version of a private document: %w", err)
		}
		if doc != artifact || number != above-1 {
			base = nil
		}
		artifact, above = doc, number
		switch {
		case markdown != nil:
			base = markdown
		case base == nil || form == nil || *form != 2 || deltaBase == nil || *deltaBase != number+1 || delta == nil || length == nil:
			base = nil
		default:
			text, ok := buildDeltaText(*base, *delta)
			if !ok || len(text) != *length {
				base = nil
				break
			}
			if built := sha256.Sum256([]byte(text)); !bytes.Equal(built[:], sum) {
				batch.Queue(`update artifact_version_forms set text_sha256 = $1 where version_id = $2::uuid`, built[:], versionID)
			}
			base = &text
		}
		if batch.Len() >= copyScrubBatchRows {
			if err := sendCopyBatch(ctx, tx, batch); err != nil {
				return fmt.Errorf("record the SHA-256 of scrubbed delta versions: %w", err)
			}
			batch = &pgx.Batch{}
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the versions of the private documents that hold a delta version: %w", err)
	}
	rows.Close()
	if batch.Len() > 0 {
		if err := sendCopyBatch(ctx, tx, batch); err != nil {
			return fmt.Errorf("record the SHA-256 of scrubbed delta versions: %w", err)
		}
	}
	return tx.Commit(ctx)
}

// buildDeltaText is the text delta builds from base, as artifact_version_text builds it: each
// element of the JSON array is a string it inserts or an [offset, length] range of base's bytes
// it copies. It answers false for a delta that builds no text from base.
func buildDeltaText(base, delta string) (string, bool) {
	var ops []json.RawMessage
	if err := json.Unmarshal([]byte(delta), &ops); err != nil {
		return "", false
	}
	var text strings.Builder
	for _, op := range ops {
		var insert string
		if bytes.HasPrefix(op, []byte(`"`)) && json.Unmarshal(op, &insert) == nil {
			text.WriteString(insert)
			continue
		}
		var span []int
		if json.Unmarshal(op, &span) != nil || len(span) != 2 || span[0] < 0 || span[1] < 0 || span[0] > len(base) || span[1] > len(base)-span[0] {
			return "", false
		}
		text.WriteString(base[span[0] : span[0]+span[1]])
	}
	return text.String(), true
}

// copyUnreadableVersionsNamed is how many replica versions a refusal of checkReplicaDeltaVersions
// names; it counts the rest.
const copyUnreadableVersionsNamed = 20

// copyUnreadableVersionsSQL makes the function that answers each delta version of a replica r
// (1 to m - 1) whose id the multiply gave as md5(source id || ':' || r), that the server's read
// (versions.TextOf) refuses while it reads the source version, with the refusal's message.
var copyUnreadableVersionsSQL = `
create function pg_temp.loadtest_unreadable_versions(m integer)
returns table (source_version text, replica integer, replica_artifact text, replica_number integer, failure text)
language plpgsql as $f$
declare
	v record;
	origin record;
	refusal text;
begin
	for v in
		select s.id as source_id, r.n as replica_n, a.artifact_id, a.number, a.markdown
		from loadtest_copy.src_artifact_versions s
		cross join generate_series(1, m - 1) r(n)
		join public.artifact_versions a on a.id = md5(s.id::text || ':' || r.n)::uuid
		join public.artifact_version_forms f on f.version_id = a.id
		where f.text_form = 2 and a.markdown is null
		order by a.artifact_id, a.number
	loop
		begin
			perform ` + versions.TextOf("v") + `;
		exception when others then
			refusal := sqlerrm;
			select * into origin from public.artifact_versions where id = v.source_id;
			begin
				perform ` + versions.TextOf("origin") + `;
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

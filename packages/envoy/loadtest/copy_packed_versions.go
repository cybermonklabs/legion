package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"runtime"
	"slices"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const (
	copyStepPacked       = "packed versions"
	copyStepDeltas       = "version deltas"
	copyDeltaShardBlocks = 1
	// copyVersionSteps is how many deltas the server's read of a version applies, and it refuses one
	// more (artifact_version_text).
	copyVersionSteps = 15
)

// copyVersionDeltasSQL holds each packed version that a replica stores in another way than its
// source: with another delta, on another base, or whole, with its text in markdown and no form.
const copyVersionDeltasSQL = `create table loadtest_copy.version_deltas (
	r integer, version_id uuid, markdown text, text_form smallint, delta_base integer, delta jsonb, text_sha256 bytea, text_length integer,
	primary key (r, version_id))`

// copyReadsVersionSQL makes the function that says whether the server reads a version: false only
// where it refuses the version as corrupt. Every other failure stops the statement that asks, since a
// disk or a lock that fails says nothing of the version.
var copyReadsVersionSQL = `
create function loadtest_copy.reads_version(p_id uuid) returns boolean
language plpgsql stable as $f$
begin
	perform ` + versions.TextOf("v") + ` from public.artifact_versions v where v.id = p_id;
	return true;
exception when data_corrupted or character_not_in_repertoire then
	return false;
end
$f$`

var copyDeltaColumns = []string{"r", "version_id", "markdown", "text_form", "delta_base", "delta", "text_sha256", "text_length"}

func copyReadable(alias string) string {
	return "(" + versions.IsWhole(alias) + " or loadtest_copy.reads_version(" + alias + ".id))"
}

// copyReadableText is the text of the version alias, and null where the server refuses it as corrupt.
func copyReadableText(alias string) string {
	return "case when " + copyReadable(alias) + " then " + versions.TextOf(alias) + " end"
}

func copyPacked(version, form string) string {
	return version + ".markdown is null and " + form + ".text_form = 2"
}

// writeTexts writes each text that a replica names its own rows in, and then how each replica stores
// the packed versions that such a text reaches.
func (mp *copyMultiplier) writeTexts(ctx context.Context, logger *log.Logger, opts copyOptions, tables []string) error {
	if err := mp.preparePackedVersions(ctx); err != nil {
		return fmt.Errorf("prepare the packed versions: %w", err)
	}
	if err := mp.rewriteTexts(ctx, logger, opts, tables); err != nil {
		return err
	}
	if err := mp.writeDeltas(ctx, logger); err != nil {
		return fmt.Errorf("the replicas' packed versions: %w", err)
	}
	return nil
}

// preparePackedVersions makes the table of the replicas' deltas before any text is written. It cuts
// shards for them only where the source holds a packed version, so that a dump that holds none is
// asked once.
func (mp *copyMultiplier) preparePackedVersions(ctx context.Context) error {
	if mp.rec.Multiple < 2 {
		return nil
	}
	cut, err := mp.progress.done(ctx, copyStepTexts+" shards", "artifact_versions", 0)
	if err != nil {
		return err
	}
	_, err = mp.runStep(ctx, copyStepPacked, "", 0, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, copyVersionDeltasSQL); err != nil {
			return fmt.Errorf("make the table of the replicas' deltas: %w", err)
		}
		if _, err := tx.Exec(ctx, copyReadsVersionSQL); err != nil {
			return fmt.Errorf("make the function that says whether a version reads: %w", err)
		}
		var packed bool
		if err := tx.QueryRow(ctx, `select exists (select from public.artifact_version_forms where text_form = 2)`).Scan(&packed); err != nil || !packed {
			return err
		}
		if cut {
			return errors.New("an older harness began to write this copy's texts and left out those of its packed versions: restore the dump afresh and copy it again")
		}
		return mp.cutShards(ctx, tx, copyStepDeltas, "artifacts", copyDeltaShardBlocks)
	})
	return err
}

// writeDeltas works out how each replica stores the packed versions whose text, or whose base's
// text, it holds in other words than its source.
func (mp *copyMultiplier) writeDeltas(ctx context.Context, logger *log.Logger) error {
	if done, err := mp.progress.done(ctx, copyStepDeltas, "", 0); err != nil || done || mp.rec.Multiple < 2 {
		return err
	}
	shards, err := mp.shards(ctx, copyStepDeltas, "artifacts")
	if err != nil {
		return err
	}
	texts := copyTextsTable("artifact_versions")
	if len(shards) > 0 {
		if _, err := mp.runStep(ctx, copyStepDeltas+" index", "", 0, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "create index on "+texts+" (k)")
			return err
		}); err != nil {
			return err
		}
	}
	began := time.Now()
	var written, bytes atomic.Int64
	if err := inParallel(ctx, min(copyTextWorkers, runtime.GOMAXPROCS(0)), shards, func(ctx context.Context, shard copyShard) error {
		if _, err := mp.runStep(ctx, copyStepDeltas+" shard", shard.table, shard.number+1, func(tx pgx.Tx) error {
			documents, err := copyRewrittenDocuments(ctx, tx, shard)
			if err != nil {
				return err
			}
			var rows [][]any
			for _, document := range documents {
				deltas, encoded, err := mp.replicaDeltas(ctx, tx, document)
				if err != nil {
					return fmt.Errorf("document %s: %w", document, err)
				}
				rows = append(rows, deltas...)
				bytes.Add(encoded)
			}
			written.Add(int64(len(rows)))
			_, err = tx.CopyFrom(ctx, pgx.Identifier{copyScratchSchema, "version_deltas"}, copyDeltaColumns, pgx.CopyFromRows(rows))
			return err
		}); err != nil {
			return fmt.Errorf("work out the deltas of shard %d of the documents: %w", shard.number, err)
		}
		return nil
	}); err != nil {
		return err
	}
	logger.Printf("%s: %d versions of %d bytes in %s, %d shards", copyStepDeltas, written.Load(), bytes.Load(), time.Since(began).Round(time.Millisecond), len(shards))
	_, err = mp.runStep(ctx, copyStepDeltas, "", 0, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "analyze loadtest_copy.version_deltas")
		return err
	})
	return err
}

func copyRewrittenDocuments(ctx context.Context, tx pgx.Tx, shard copyShard) ([]string, error) {
	rows, err := tx.Query(ctx, `select s.id::text from loadtest_copy.src_artifacts s where `+shard.where("s")+`
		and exists (select from public.artifact_versions v join public.artifact_version_forms f on f.version_id = v.id
			where v.artifact_id = s.id and `+copyPacked("v", "f")+`)
		and exists (select from public.artifact_versions v join `+copyTextsTable("artifact_versions")+` rm on rm.k = jsonb_build_array(v.id)::text
			where v.artifact_id = s.id and rm.c0 is not null)`)
	if err != nil {
		return nil, fmt.Errorf("read the documents whose text a replica rewrites: %w", err)
	}
	documents, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the documents whose text a replica rewrites: %w", err)
	}
	return documents, nil
}

// copyStoredVersion is a document version as the source stores it, with the SHA-256 of its text.
type copyStoredVersion struct {
	number int
	id     string
	packed bool
	base   int
	sum    [sha256.Size]byte
}

// copyRepack is how a replica stores a packed version of its source: as a delta on base, or whole.
type copyRepack struct {
	version copyStoredVersion
	base    int
	whole   bool
}

// repackedVersions answers the packed versions of a document that a replica cannot store as its
// source does. The document's versions come newest first, and sums holds the SHA-256 of each text
// that the replica holds in other words. A version keeps its base while the texts of both are its
// source's. The server reads a delta on a version above the next one only as a copy of the whole of
// it, so where the two are no longer equal the version goes on the highest one that it still
// equals, or on the next one; and one that would take the reader a step too many is held whole.
func repackedVersions(stored []copyStoredVersion, sums map[int][sha256.Size]byte) []copyRepack {
	now := make(map[int][sha256.Size]byte, len(stored))
	for _, version := range stored {
		now[version.number] = version.sum
	}
	for number, sum := range sums {
		now[number] = sum
	}
	steps := make(map[int]int, len(stored))
	var out []copyRepack
	for _, version := range stored {
		if !version.packed {
			continue
		}
		base := version.base
		for base > version.number+1 && now[base] != now[version.number] {
			base--
		}
		_, own := sums[version.number]
		_, under := sums[base]
		steps[version.number] = steps[base] + 1
		switch {
		case steps[version.number] > copyVersionSteps:
			steps[version.number] = 0
			out = append(out, copyRepack{version: version, whole: true})
		case own || under || base != version.base:
			out = append(out, copyRepack{version: version, base: base})
		}
	}
	return out
}

// replicaDeltas answers the rows of version_deltas for a document's replicas, and how many bytes of
// text they hold. A version that the server cannot read keeps its source's row, and so stays as
// unreadable.
func (mp *copyMultiplier) replicaDeltas(ctx context.Context, tx pgx.Tx, document string) ([][]any, int64, error) {
	stored, err := readStoredVersions(ctx, tx, document)
	if err != nil {
		return nil, 0, err
	}
	rewritten, err := readRewrittenVersions(ctx, tx, document)
	if err != nil {
		return nil, 0, err
	}
	repacks := make(map[int][]copyRepack, len(rewritten))
	var needed []int
	for r, texts := range rewritten {
		sums := make(map[int][sha256.Size]byte, len(texts))
		for number, text := range texts {
			sums[number] = sha256.Sum256([]byte(text))
		}
		repacks[r] = repackedVersions(stored, sums)
		for _, repack := range repacks[r] {
			needed = append(needed, repack.version.number)
			if !repack.whole {
				needed = append(needed, repack.base)
			}
		}
	}
	slices.Sort(needed)
	source, err := readSourceTexts(ctx, tx, document, slices.Compact(needed))
	if err != nil {
		return nil, 0, err
	}
	var rows [][]any
	var bytes int64
	for r, repacked := range repacks {
		text := func(number int) (string, bool) {
			if text, ok := rewritten[r][number]; ok {
				return text, true
			}
			text, ok := source[number]
			return text, ok
		}
		for _, repack := range repacked {
			own, ok := text(repack.version.number)
			if !ok {
				continue
			}
			bytes += int64(len(own))
			base, ok := text(repack.base)
			if repack.whole || !ok {
				rows = append(rows, []any{r, repack.version.id, own, nil, nil, nil, nil, nil})
				continue
			}
			sum := sha256.Sum256([]byte(own))
			rows = append(rows, []any{r, repack.version.id, nil, int16(2), repack.base, string(versions.Encode(base, own)), sum[:], len(own)})
		}
	}
	return rows, bytes, nil
}

func readStoredVersions(ctx context.Context, tx pgx.Tx, document string) ([]copyStoredVersion, error) {
	rows, err := tx.Query(ctx, `select v.number, v.id::text, v.markdown is null, coalesce(f.delta_base, 0),
			case when v.markdown is null then f.text_sha256 else sha256(convert_to(v.markdown, 'UTF8')) end
		from public.artifact_versions v left join public.artifact_version_forms f on f.version_id = v.id
		where v.artifact_id = $1::uuid and (v.markdown is not null or f.text_form = 2) order by v.number desc`, document)
	if err != nil {
		return nil, fmt.Errorf("read how its versions are stored: %w", err)
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (copyStoredVersion, error) {
		var version copyStoredVersion
		var sum []byte
		err := row.Scan(&version.number, &version.id, &version.packed, &version.base, &sum)
		copy(version.sum[:], sum)
		return version, err
	})
	if err != nil {
		return nil, fmt.Errorf("read how its versions are stored: %w", err)
	}
	return stored, nil
}

// readRewrittenVersions answers the texts that each replica holds in its own words, by replica and
// version number.
func readRewrittenVersions(ctx context.Context, tx pgx.Tx, document string) (map[int]map[int]string, error) {
	rows, err := tx.Query(ctx, `select rm.r, v.number, rm.c0 from public.artifact_versions v join `+copyTextsTable("artifact_versions")+` rm on rm.k = jsonb_build_array(v.id)::text
		where v.artifact_id = $1::uuid and rm.c0 is not null`, document)
	if err != nil {
		return nil, fmt.Errorf("read its replicas' texts: %w", err)
	}
	out := map[int]map[int]string{}
	var r, number int
	var text string
	if _, err := pgx.ForEachRow(rows, []any{&r, &number, &text}, func() error {
		if out[r] == nil {
			out[r] = map[int]string{}
		}
		out[r][number] = text
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read its replicas' texts: %w", err)
	}
	return out, nil
}

func readSourceTexts(ctx context.Context, tx pgx.Tx, document string, numbers []int) (map[int]string, error) {
	rows, err := tx.Query(ctx, `select number, text from (select v.number, `+copyReadableText("v")+` as text from public.artifact_versions v
		where v.artifact_id = $1::uuid and v.number = any($2::integer[]) offset 0) t where text is not null`, document, numbers)
	if err != nil {
		return nil, fmt.Errorf("read its texts: %w", err)
	}
	out := make(map[int]string, len(numbers))
	var number int
	var text string
	if _, err := pgx.ForEachRow(rows, []any{&number, &text}, func() error {
		out[number] = text
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read its texts: %w", err)
	}
	return out, nil
}

// copyPackedColumn is the value a replica takes for a column that says how a version is stored: what
// writeDeltas worked out for it, or its source's. expr is the column's value for a whole version.
func copyPackedColumn(table, column, expr string) string {
	switch {
	case table == "artifact_versions" && column == "markdown":
		return "case when t.markdown is null then vd.markdown else " + expr + " end"
	case table == "artifact_version_forms" && column != "version_id" && slices.Contains(copyDeltaColumns, column):
		return fmt.Sprintf("case when vd.version_id is null then t.%[1]s else vd.%[1]s end", quoteIdent(column))
	}
	return expr
}

func copyPackedJoin(table string) string {
	switch table {
	case "artifact_versions":
		return " left join loadtest_copy.version_deltas vd on vd.r = $1 and vd.version_id = t.id"
	case "artifact_version_forms":
		return " left join loadtest_copy.version_deltas vd on vd.r = $1 and vd.version_id = t.version_id"
	}
	return ""
}

// checkReplicaVersions reads the replicas' packed versions through the server's read, and refuses
// the copy where it cannot read one whose source it reads. A read checks each step it takes, so the
// versions that no other is built from prove all of them; only the documents where one of those does
// not read have every version read.
func (mp *copyMultiplier) checkReplicaVersions(ctx context.Context) error {
	shards, err := mp.shards(ctx, copyStepDeltas, "artifacts")
	if err != nil || len(shards) == 0 {
		return err
	}
	type part struct {
		shard copyShard
		r     int
	}
	var parts []part
	for r := 1; r < mp.rec.Multiple; r++ {
		for _, shard := range shards {
			parts = append(parts, part{shard, r})
		}
	}
	began := time.Now()
	var broken atomic.Int64
	if err := inParallel(ctx, min(copyTextWorkers, runtime.GOMAXPROCS(0)), parts, func(ctx context.Context, p part) error {
		var n int64
		if err := mp.db.Pool.QueryRow(ctx, `with packed as materialized (
				select a.id, a.number, f.delta_base, s.id as document from loadtest_copy.src_artifacts s
				join public.artifact_versions a on a.artifact_id = loadtest_copy.uid(s.id, $1) join public.artifact_version_forms f on f.version_id = a.id
				where `+p.shard.where("s")+` and `+copyPacked("a", "f")+`
			), ends as materialized (
				select p.id, p.document from packed p
				where not exists (select from packed b where b.document = p.document and b.delta_base = p.number)
			), unread as materialized (
				select distinct document from ends where not loadtest_copy.reads_version(id)
			)
			select count(*) from unread u join packed p on p.document = u.document
				join public.artifact_versions v on v.artifact_id = p.document and v.number = p.number
				where case when loadtest_copy.reads_version(p.id) then false else loadtest_copy.reads_version(v.id) end`, p.r).Scan(&n); err != nil {
			return fmt.Errorf("read replica %d's packed versions: %w", p.r, err)
		}
		broken.Add(n)
		return nil
	}); err != nil {
		return err
	}
	newLogger("copy").Printf("%s: read the chains of the replicas' packed versions in %s, %d versions do not read whose source does",
		copyStepSettle, time.Since(began).Round(time.Millisecond), broken.Load())
	if broken.Load() == 0 {
		return nil
	}
	return checkReplicaDeltaVersions(ctx, mp.db.Pool, mp.rec.Multiple)
}

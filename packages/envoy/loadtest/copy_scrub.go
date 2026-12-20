package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// scrubWords is the deterministic prose vocabulary used to replace private text while preserving
// exact byte length, line count, and valid Proof markdown.
var scrubWords = []string{
	"alpha", "bravo", "cedar", "delta", "ember", "flint",
	"grove", "haven", "ivory", "juniper", "kelp", "lumen",
	"maple", "nectar", "olive", "pebble", "quartz", "river",
	"slate", "timber", "umber", "velvet", "willow", "zenith",
}

var (
	scrubDispatchLinkRE = regexp.MustCompile(`dispatch://[^\s"'<>)\],;]*`)
	scrubUUIDRE         = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

// copyScrubBatchRows and copyScrubEmbeddingBatch bound how many rewritten rows the private-text
// scrub and the private-embeddings scrub hold in memory and send in one pgx.Batch, so a table ten
// times production's size never buffers every rewritten value before the first write. Each vector
// update carries a whole embedding, so its chunk is smaller.
const (
	copyScrubBatchRows      = 500
	copyScrubEmbeddingBatch = 100
)

// replacePrivateString deterministically replaces src with made-up prose of the exact same byte
// length, the exact same number of lines ('\n'), and the exact same count of "dispatch://" links.
// No substring of src outside '\n' and the literal "dispatch://" scheme survives.
func replacePrivateString(src string, seed uint64) string {
	if src == "" {
		return ""
	}
	rng := rand.New(rand.NewPCG(seed^0x9e3779b97f4a7c15, seed+0x517cc1b727220a95))
	lines := strings.Split(src, "\n")
	outLines := make([]string, len(lines))
	for i, line := range lines {
		outLines[i] = replacePrivateLine(line, rng)
	}
	return strings.Join(outLines, "\n")
}

func replacePrivateLine(line string, rng *rand.Rand) string {
	if len(line) == 0 {
		return ""
	}
	matches := scrubDispatchLinkRE.FindAllStringIndex(line, -1)
	if len(matches) == 0 {
		return syntheticProseBytes(len(line), rng)
	}
	var b strings.Builder
	b.Grow(len(line))
	pos := 0
	for _, m := range matches {
		if m[0] > pos {
			b.WriteString(syntheticProseBytes(m[0]-pos, rng))
		}
		b.WriteString(syntheticDispatchLink(m[1]-m[0], rng))
		pos = m[1]
	}
	if pos < len(line) {
		b.WriteString(syntheticProseBytes(len(line)-pos, rng))
	}
	return b.String()
}

// syntheticDispatchLink builds a synthetic "dispatch://..." span of exact byte length n (>= 11).
func syntheticDispatchLink(n int, rng *rand.Rand) string {
	const scheme = "dispatch://"
	if n <= len(scheme) {
		return scheme[:n]
	}
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	rem := n - len(scheme)
	var b strings.Builder
	b.Grow(n)
	b.WriteString(scheme)
	// Start with "p" so the path is a clean placeholder token without referencing any real key.
	b.WriteByte('p')
	for i := 1; i < rem; i++ {
		b.WriteByte(alphabet[rng.IntN(len(alphabet))])
	}
	return b.String()
}

// syntheticProseBytes produces lowercase ASCII prose of exact byte length n, containing no
// markdown syntax characters and no "dispatch://" substring.
func syntheticProseBytes(n int, rng *rand.Rand) string {
	if n <= 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(n)
	for b.Len() < n {
		rem := n - b.Len()
		word := scrubWords[rng.IntN(len(scrubWords))]
		if b.Len() > 0 {
			if rem == 1 {
				b.WriteByte('a')
				break
			}
			b.WriteByte(' ')
			rem--
		}
		if len(word) <= rem {
			b.WriteString(word)
		} else {
			b.WriteString(word[:rem])
		}
	}
	return b.String()
}

// replacePrivateJSON walks a JSON value and replaces every non-structural string value with
// synthetic text of the same byte length, line count, and dispatch:// count.
func replacePrivateJSON(raw []byte, seed uint64) ([]byte, error) {
	if len(raw) == 0 {
		return raw, nil
	}
	var val any
	if err := json.Unmarshal(raw, &val); err != nil {
		// Fall back to string replacement wrapped as JSON string if somehow malformed.
		return json.Marshal(replacePrivateString(string(raw), seed))
	}
	seq := seed
	scrubbed := scrubJSONValue(val, &seq)
	return json.Marshal(scrubbed)
}

func scrubJSONValue(v any, seed *uint64) any {
	switch x := v.(type) {
	case string:
		if keepJSONString(x) {
			return x
		}
		*seed++
		return replacePrivateString(x, *seed)
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = scrubJSONValue(elem, seed)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			if s, ok := x[k].(string); ok && scrubStructuralJSONFields[k] {
				out[k] = s
				continue
			}
			out[k] = scrubJSONValue(x[k], seed)
		}
		return out
	default:
		return v
	}
}

// scrubStructuralJSONFields are the JSON fields whose string values name a kind, a state or an
// item rather than holding prose, which readers of the payload (the keyword fill, the outbox)
// identify an event's item and kind by.
var scrubStructuralJSONFields = map[string]bool{
	"kind": true, "type": true, "status": true, "state": true, "phase": true, "role": true,
	"visibility": true, "slug": true, "urgency": true, "verdict": true, "surface": true, "mime": true,
}

// scrubIssueKeyRE is a whole issue key.
var scrubIssueKeyRE = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[0-9]+$`)

// keepJSONString preserves pure structural values (UUIDs, issue keys, RFC3339 timestamps, empty
// strings) that never carry arbitrary user prose or markers.
func keepJSONString(s string) bool {
	if s == "" {
		return true
	}
	if scrubUUIDRE.MatchString(s) || scrubIssueKeyRE.MatchString(s) {
		return true
	}
	if _, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return true
	}
	return false
}

// resolvePrivateProjects returns the sorted union of explicit private project keys and projects
// marked visibility = 'private' in the database.
func resolvePrivateProjects(ctx context.Context, pool *store.Pool, explicit []string) ([]string, error) {
	seen := map[string]bool{}
	for _, k := range explicit {
		k = strings.TrimSpace(k)
		if k != "" {
			seen[k] = true
		}
	}
	rows, err := pool.Query(ctx, `select key from projects where visibility = 'private' order by key`)
	if err != nil {
		return nil, fmt.Errorf("list private projects: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, fmt.Errorf("scan private project key: %w", err)
		}
		seen[key] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	slices.Sort(out)
	return out, nil
}

// scrubPrivateData executes Part B step 3 using copyRules:
//  1. Resolves private projects (projects.visibility = 'private' union -private-projects).
//  2. Replaces every TextCols column of private-project and author-visibility rows with synthetic
//     text of the same byte length, line count, and dispatch:// link count, and the value of each
//     value tuple of a private node (scrubPrivateValueTuples).
//  3. Gives each private project's repository a made-up name in every column that holds it
//     (scrubPrivateRepositories).
//  4. Replaces private/author embeddings rows' vectors with deterministic seeded vectors.
//  5. Deletes Yjs rows (doc_updates, doc_snapshots, doc_checkpoints) for every private/author doc
//     and reseeds doc_updates from its replaced newest markdown via docs.CopySeedUpdate +
//     PgVersioned.AppendUpdateTx, aligning artifact_versions.doc_update_version in the same tx.
//  6. Empties every omit and cache table (including text_trees, search_term_stats, request_keys)
//     so no cached private text survives.
func scrubPrivateData(ctx context.Context, database *store.Store, explicitPrivate []string, seedBase uint64) ([]string, error) {
	privateProjects, err := resolvePrivateProjects(ctx, database.Pool, explicitPrivate)
	if err != nil {
		return nil, err
	}

	colTypes, err := loadColumnTypes(ctx, database.Pool)
	if err != nil {
		return nil, err
	}

	// Scrub artifact_versions before issues so the issues.search trigger sees scrubbed spec markdown
	// and scrubbed titles; scrub graph_nodes last among text tables so visibility = 'author' lookups
	// remain intact throughout.
	tables := orderedScrubTables()
	for _, table := range tables {
		rule := copyRules[table]
		if len(rule.TextCols) == 0 {
			continue
		}
		if err := scrubTableTextCols(ctx, database.Pool, table, rule, colTypes[table], privateProjects, seedBase); err != nil {
			return nil, fmt.Errorf("scrub table %s: %w", table, err)
		}
	}
	if err := scrubPrivateValueTuples(ctx, database.Pool, colTypes, privateProjects, seedBase); err != nil {
		return nil, err
	}
	if err := scrubPrivateRepositories(ctx, database.Pool, privateProjects, seedBase); err != nil {
		return nil, fmt.Errorf("replace private repositories: %w", err)
	}

	// Recompute search_text_versions.search for private/author rows after body and artifact_versions
	// markdown have been replaced, since search_text_versions has no trigger maintaining search.
	if err := recomputePrivateSearchTextVersions(ctx, database.Pool, privateProjects); err != nil {
		return nil, fmt.Errorf("recompute private search_text_versions.search: %w", err)
	}

	// Replace embeddings vectors with fixed-seed deterministic vectors and updated hashes.
	if err := scrubPrivateEmbeddings(ctx, database.Pool, privateProjects, seedBase); err != nil {
		return nil, fmt.Errorf("scrub private embeddings: %w", err)
	}

	// Rebuild Yjs rooms of every private or author-visibility document from its scrubbed markdown.
	if err := reseedPrivateDocuments(ctx, database, privateProjects); err != nil {
		return nil, fmt.Errorf("reseed private document rooms: %w", err)
	}

	// Empty all omit, derived, and cache tables (including text_trees and search projections).
	if err := truncateNonKeptTables(ctx, database.Pool); err != nil {
		return nil, fmt.Errorf("truncate omit/derived/cache tables: %w", err)
	}

	return privateProjects, nil
}

type colTypeInfo struct {
	dataType string
	udtName  string
}

func loadColumnTypes(ctx context.Context, pool *store.Pool) (map[string]map[string]colTypeInfo, error) {
	rows, err := pool.Query(ctx, `
		select table_name, column_name, data_type, udt_name
		from information_schema.columns
		where table_schema = 'public'
	`)
	if err != nil {
		return nil, fmt.Errorf("read information_schema.columns: %w", err)
	}
	defer rows.Close()
	out := map[string]map[string]colTypeInfo{}
	for rows.Next() {
		var tbl, col, dt, udt string
		if err := rows.Scan(&tbl, &col, &dt, &udt); err != nil {
			return nil, err
		}
		if out[tbl] == nil {
			out[tbl] = map[string]colTypeInfo{}
		}
		out[tbl][col] = colTypeInfo{dataType: dt, udtName: udt}
	}
	return out, rows.Err()
}

func orderedScrubTables() []string {
	var first, middle, last []string
	for table, rule := range copyRules {
		if (rule.Table != copyRuleReplicate && rule.Table != copyRuleGlobal) || len(rule.TextCols) == 0 {
			continue
		}
		switch table {
		case "artifact_versions":
			first = append(first, table)
		case "issues", "graph_nodes":
			last = append(last, table)
		default:
			middle = append(middle, table)
		}
	}
	slices.Sort(first)
	slices.Sort(middle)
	slices.Sort(last)
	// Ensure issues runs before graph_nodes if both in last.
	out := make([]string, 0, len(first)+len(middle)+len(last))
	out = append(out, first...)
	out = append(out, middle...)
	for _, t := range last {
		if t == "issues" {
			out = append(out, t)
		}
	}
	for _, t := range last {
		if t != "issues" {
			out = append(out, t)
		}
	}
	return out
}
func scrubWhereClause(rule copyTableRule) (string, error) {
	if strings.TrimSpace(rule.PrivateScrubWhere) != "" {
		return rule.PrivateScrubWhere, nil
	}
	var clauses []string
	if rule.ProjectKeyCol != "" {
		clauses = append(clauses, fmt.Sprintf("t.%s = any($1::text[])", quoteIdent(rule.ProjectKeyCol)))
	}
	if rule.IssueKeyCol != "" {
		col := quoteIdent(rule.IssueKeyCol)
		if rule.ProjectKeyCol == "" {
			clauses = append(clauses, fmt.Sprintf("exists (select 1 from issues i where i.key = t.%s and i.project_key = any($1::text[]))", col))
		}
		clauses = append(clauses, fmt.Sprintf("exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = t.%s and gn.visibility = 'author')", col))
	}
	if len(clauses) == 0 {
		return "", fmt.Errorf("table has TextCols but no PrivateScrubWhere, ProjectKeyCol, or IssueKeyCol")
	}
	return "(" + strings.Join(clauses, " or ") + ")", nil
}
func quoteIdent(name string) string {
	return pgx.Identifier{name}.Sanitize()
}

func scrubTableTextCols(ctx context.Context, pool *store.Pool, table string, rule copyTableRule, types map[string]colTypeInfo, privateProjects []string, seedBase uint64) error {
	where, err := scrubWhereClause(rule)
	if err != nil {
		return err
	}
	if len(rule.PKCols) == 0 {
		return fmt.Errorf("table %s has TextCols but no PKCols", table)
	}

	// Build SELECT: PK columns first, then TextCols.
	selectCols := make([]string, 0, len(rule.PKCols)+len(rule.TextCols))
	for _, pk := range rule.PKCols {
		selectCols = append(selectCols, "t."+quoteIdent(pk))
	}
	for _, col := range rule.TextCols {
		selectCols = append(selectCols, "t."+quoteIdent(col))
	}
	selectSQL := fmt.Sprintf("select %s from %s t where %s order by %s",
		strings.Join(selectCols, ", "),
		quoteIdent(table),
		where,
		strings.Join(selectCols[:len(rule.PKCols)], ", "),
	)

	// Build UPDATE statement: SET col1 = $1, ... WHERE pk1 = $N AND pk2 = $N+1 ...
	setParts := make([]string, len(rule.TextCols))
	for i, col := range rule.TextCols {
		setParts[i] = fmt.Sprintf("%s = $%d", quoteIdent(col), i+1)
	}
	whereParts := make([]string, len(rule.PKCols))
	for i, pk := range rule.PKCols {
		whereParts[i] = fmt.Sprintf("%s = $%d", quoteIdent(pk), len(rule.TextCols)+i+1)
	}
	updateSQL := fmt.Sprintf("update %s set %s where %s",
		quoteIdent(table),
		strings.Join(setParts, ", "),
		strings.Join(whereParts, " and "),
	)

	// Stream the private rows in primary-key order (so each row's scrub seed is a function of its
	// key rather than its physical read position) and write the rewritten texts back in bounded
	// pgx.Batch chunks within one transaction, so a table ten times production's size never holds
	// every rewritten text in memory before the first write.
	rows, err := pool.Query(ctx, selectSQL, privateProjects)
	if err != nil {
		return fmt.Errorf("select private rows (%s): %w", selectSQL, err)
	}
	defer rows.Close()

	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	batch := &pgx.Batch{}
	flush := func() error {
		n := batch.Len()
		if n == 0 {
			return nil
		}
		br := tx.SendBatch(ctx, batch)
		for range n {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return fmt.Errorf("update %s: %w", table, err)
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
		batch = &pgx.Batch{}
		return nil
	}

	rowIdx := uint64(0)
	for rows.Next() {
		rawVals, err := rows.Values()
		if err != nil {
			return fmt.Errorf("read row values: %w", err)
		}
		pkVals := make([]any, len(rule.PKCols))
		copy(pkVals, rawVals[:len(rule.PKCols)])
		newVals := make([]any, len(rule.TextCols))
		for i, col := range rule.TextCols {
			orig := rawVals[len(rule.PKCols)+i]
			scrubbed, err := scrubColumnValue(orig, types[col], hashScrubSeed(seedBase, table, col, rowIdx))
			if err != nil {
				return fmt.Errorf("scrub %s.%s: %w", table, col, err)
			}
			newVals[i] = scrubbed
		}
		batch.Queue(updateSQL, append(newVals, pkVals...)...)
		rowIdx++
		if batch.Len() >= copyScrubBatchRows {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	if err := flush(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func hashScrubSeed(base uint64, table, col string, rowIdx uint64) uint64 {
	h := sha256.New()
	var buf [16]byte
	binary.LittleEndian.PutUint64(buf[0:8], base)
	binary.LittleEndian.PutUint64(buf[8:16], rowIdx)
	h.Write(buf[:])
	h.Write([]byte(table))
	h.Write([]byte{0})
	h.Write([]byte(col))
	sum := h.Sum(nil)
	return binary.LittleEndian.Uint64(sum[:8])
}

func scrubColumnValue(orig any, ct colTypeInfo, seed uint64) (any, error) {
	if orig == nil {
		return nil, nil
	}
	dt := strings.ToLower(ct.dataType)
	udt := strings.ToLower(ct.udtName)

	switch {
	case dt == "array" || strings.HasPrefix(udt, "_"):
		switch arr := orig.(type) {
		case []string:
			out := make([]string, len(arr))
			for i, s := range arr {
				out[i] = replacePrivateString(s, seed+uint64(i)+1)
			}
			return out, nil
		case []any:
			out := make([]string, len(arr))
			for i, elem := range arr {
				if elem == nil {
					continue
				}
				out[i] = replacePrivateString(fmt.Sprint(elem), seed+uint64(i)+1)
			}
			return out, nil
		default:
			return nil, fmt.Errorf("unexpected array Go type %T", orig)
		}
	case dt == "bytea" || udt == "bytea":
		b, ok := orig.([]byte)
		if !ok {
			return nil, fmt.Errorf("unexpected bytea Go type %T", orig)
		}
		return []byte(replacePrivateString(string(b), seed)), nil
	case dt == "json" || dt == "jsonb" || udt == "json" || udt == "jsonb":
		switch v := orig.(type) {
		case []byte:
			scrubbed, err := replacePrivateJSON(v, seed)
			if err != nil {
				return nil, err
			}
			return string(scrubbed), nil
		case string:
			scrubbed, err := replacePrivateJSON([]byte(v), seed)
			if err != nil {
				return nil, err
			}
			return string(scrubbed), nil
		default:
			// pgx hands jsonb over already decoded, so scrub the value directly instead of
			// marshalling it only to parse it again.
			seq := seed
			out, err := json.Marshal(scrubJSONValue(v, &seq))
			if err != nil {
				return nil, err
			}
			return string(out), nil
		}
	default:
		s, ok := orig.(string)
		if !ok {
			s = fmt.Sprint(orig)
		}
		return replacePrivateString(s, seed), nil
	}
}

func scrubPrivateEmbeddings(ctx context.Context, pool *store.Pool, privateProjects []string, seedBase uint64) error {
	rule := copyRules["embeddings"]
	where, err := scrubWhereClause(rule)
	if err != nil {
		return err
	}
	type embRow struct {
		kind         string
		id           string
		hashHex      string
		hasEmbedding bool
	}
	// Order by the primary key so each row's vector seed is a function of its key, not its physical
	// read position, and hash the text_snapshot in the scan loop so the whole snapshot is never held.
	rows, err := pool.Query(ctx, `select t.kind, t.id, t.text_snapshot, (t.embedding is not null) from embeddings t where `+where+` order by t.kind, t.id`, privateProjects)
	if err != nil {
		return fmt.Errorf("select private embeddings: %w", err)
	}
	var list []embRow
	for rows.Next() {
		var kind, id, snapshot string
		var has bool
		if err := rows.Scan(&kind, &id, &snapshot, &has); err != nil {
			rows.Close()
			return err
		}
		sum := sha256.Sum256([]byte(snapshot))
		list = append(list, embRow{kind: kind, id: id, hashHex: hex.EncodeToString(sum[:]), hasEmbedding: has})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(list) == 0 {
		return nil
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	batch := &pgx.Batch{}
	flush := func() error {
		n := batch.Len()
		if n == 0 {
			return nil
		}
		br := tx.SendBatch(ctx, batch)
		for range n {
			if _, err := br.Exec(); err != nil {
				_ = br.Close()
				return fmt.Errorf("update private embedding: %w", err)
			}
		}
		if err := br.Close(); err != nil {
			return err
		}
		batch = &pgx.Batch{}
		return nil
	}

	for i, r := range list {
		vecText := formatPgVector(stubEmbedVectorOf(fmt.Sprintf("copy-private:%d:%s:%s:%d", seedBase, r.kind, r.id, i)))
		if r.hasEmbedding {
			batch.Queue(`update embeddings set content_hash = $3, embedded_hash = $3, embedding = $4::vector where kind = $1 and id = $2`,
				r.kind, r.id, r.hashHex, vecText)
		} else {
			batch.Queue(`update embeddings set content_hash = $3 where kind = $1 and id = $2`,
				r.kind, r.id, r.hashHex)
		}
		if batch.Len() >= copyScrubEmbeddingBatch {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func formatPgVector(vec []float32) string {
	var b strings.Builder
	b.Grow(len(vec)*10 + 2)
	b.WriteByte('[')
	for i, v := range vec {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(v), 'g', 7, 32))
	}
	b.WriteByte(']')
	return b.String()
}

func recomputePrivateSearchTextVersions(ctx context.Context, pool *store.Pool, privateProjects []string) error {
	rule, ok := copyRules["search_text_versions"]
	if !ok {
		return nil
	}
	where, err := scrubWhereClause(rule)
	if err != nil {
		return err
	}
	_, err = pool.Exec(ctx, fmt.Sprintf(`
		update search_text_versions t
		set search = case t.kind
			when 'issue' then issue_search_vector(t.id, t.body,
				(select a.markdown from public.artifact_versions a
				 where a.artifact_id = t.spec_artifact_id and a.number = t.spec_version))
			else search_vector('', search_text(t.body))
		end
		where %s`, where), privateProjects)
	return err
}

// reseedPrivateDocuments deletes doc_updates, doc_snapshots, and doc_checkpoints for every private
// or author-visibility document and seeds a single fresh Yjs update from its replaced newest
// artifact_versions.markdown via docs.CopySeedUpdate + PgVersioned.AppendUpdateTx, updating
// doc_update_version in the same transaction.
func reseedPrivateDocuments(ctx context.Context, database *store.Store, privateProjects []string) error {
	rows, err := database.Pool.Query(ctx, `
		select a.id::text, coalesce(v.markdown, '')
		from artifacts a
		left join issues i on i.key = a.issue_key
		left join lateral (
			select markdown
			from artifact_versions
			where artifact_id = a.id
			order by number desc
			limit 1
		) v on true
		where a.kind = 'doc'
		  and (
			coalesce(a.project_key, i.project_key) = any($1::text[])
			or exists (select 1 from graph_nodes gn where gn.kind = 'artifact' and gn.id = a.ref_key and gn.visibility = 'author')
			or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = a.issue_key and gn.visibility = 'author')
		  )
		order by a.id
	`, privateProjects)
	if err != nil {
		return fmt.Errorf("list private documents to reseed: %w", err)
	}
	type docToSeed struct {
		id       string
		markdown string
	}
	var toSeed []docToSeed
	for rows.Next() {
		var d docToSeed
		if err := rows.Scan(&d.id, &d.markdown); err != nil {
			rows.Close()
			return err
		}
		toSeed = append(toSeed, d)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	if len(toSeed) == 0 {
		return nil
	}

	persist := docs.NewPgVersioned(database)
	for _, d := range toSeed {
		seedUpdate, err := docs.CopySeedUpdate(d.markdown)
		if err != nil {
			return fmt.Errorf("CopySeedUpdate for %s: %w", d.id, err)
		}
		if err := reseedOneDocumentRoom(ctx, database.Pool, persist, d.id, seedUpdate); err != nil {
			return fmt.Errorf("reseed document %s: %w", d.id, err)
		}
	}
	return nil
}

func reseedOneDocumentRoom(ctx context.Context, pool *store.Pool, persist *docs.PgVersioned, artifactID string, seedUpdate []byte) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if err := reseedOneDocumentRoomTx(ctx, tx, persist, artifactID, seedUpdate); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// sendCopyBatch runs every statement queued in b on tx and returns the first error, draining the
// rest so the batch is closed cleanly.
func sendCopyBatch(ctx context.Context, tx pgx.Tx, b *pgx.Batch) error {
	br := tx.SendBatch(ctx, b)
	var err error
	for range b.Len() {
		if _, e := br.Exec(); e != nil && err == nil {
			err = e
		}
	}
	if cerr := br.Close(); cerr != nil && err == nil {
		err = cerr
	}
	return err
}

func reseedOneDocumentRoomTx(ctx context.Context, tx pgx.Tx, persist *docs.PgVersioned, artifactID string, seedUpdate []byte) error {
	deletes := &pgx.Batch{}
	for _, stmt := range []string{
		`delete from doc_updates where artifact_id = $1`,
		`delete from doc_snapshots where artifact_id = $1`,
		`delete from doc_checkpoints where artifact_id = $1`,
		`delete from doc_settlements_pending where artifact_id = $1`,
	} {
		deletes.Queue(stmt, artifactID)
	}
	if err := sendCopyBatch(ctx, tx, deletes); err != nil {
		return err
	}
	ver, err := persist.AppendUpdateTx(ctx, tx, artifactID, seedUpdate, true)
	if err != nil {
		return err
	}
	after := &pgx.Batch{}
	after.Queue(`
		update artifact_versions
		set doc_update_version = $2
		where artifact_id = $1
		  and number = (select max(number) from artifact_versions where artifact_id = $1)
	`, artifactID, int64(ver))
	after.Queue(`delete from doc_settlements_pending where artifact_id = $1`, artifactID)
	return sendCopyBatch(ctx, tx, after)
}

func truncateNonKeptTables(ctx context.Context, pool *store.Pool) error {
	var tables []string
	for table, rule := range copyRules {
		switch rule.Table {
		case copyRuleOmit, copyRuleCache:
			tables = append(tables, quoteIdent(table))
		}
	}
	if len(tables) == 0 {
		return nil
	}
	slices.Sort(tables)
	_, err := pool.Exec(ctx, "truncate table "+strings.Join(tables, ", "))
	return err
}

// scrubPrivateValueTuples replaces to_id of each value tuple (to_kind 'value') whose node is
// private, in every tuple table a rule names the node table of (ValueTuplesOf): such a tuple
// holds an attribute's value itself, which the node's attributes, replaced as TextCols, hold too.
// A node is private where its project is private or its visibility is 'author'; a node table
// with no project_key column names visibility alone. A base attribute's tuple stays
// (graphstore.BaseAttributeValues): it states the node's own visibility, state, project or
// parties, which the node's columns keep as they are, and an as-of read takes them from it.
func scrubPrivateValueTuples(ctx context.Context, pool *store.Pool, types map[string]map[string]colTypeInfo, privateProjects []string, seedBase uint64) error {
	var tables []string
	for table, rule := range copyRules {
		if rule.ValueTuplesOf != "" {
			tables = append(tables, table)
		}
	}
	slices.Sort(tables)
	base := `select a.kind from (values ` + graphstore.BaseAttributeValues() + `) as a(bit, ordinal, kind)`
	for _, table := range tables {
		rule := copyRules[table]
		// Every selection of private rows reads $1, so a node table with no project names it too.
		private := `($1::text[] is not null and n.visibility = 'author')`
		if _, ok := types[rule.ValueTuplesOf]["project_key"]; ok {
			private = `(n.project_key = any($1::text[]) or n.visibility = 'author')`
		}
		values := copyTableRule{
			TextCols: []string{"to_id"},
			PKCols:   rule.PKCols,
			PrivateScrubWhere: fmt.Sprintf(`(t.to_kind = 'value' and t.kind not in (%s) and exists (
				select 1 from %s n where n.kind = t.from_kind and n.id = t.from_id and %s))`, base, quoteIdent(rule.ValueTuplesOf), private),
		}
		if err := scrubTableTextCols(ctx, pool, table, values, types[table], privateProjects, seedBase); err != nil {
			return fmt.Errorf("replace the private values of %s: %w", table, err)
		}
	}
	return nil
}

// privateRepositoriesSQL answers each repository of a private project ($1), lower-cased: one that
// only owners of a private project name - its repositories, specification and architecture
// sources and default repository, and the repository of an issue it owns or whose node is
// author-only and of a pull request attributed to such an issue - with the forks its pull requests
// come from. A repository a public owner names as well stays public.
const privateRepositoriesSQL = `
with private_issues as (
	select i.key from issues i
	where i.project_key = any($1::text[])
	   or exists (select 1 from graph_nodes gn where gn.kind = 'issue' and gn.id = i.key and gn.visibility = 'author')
),
owners(repo, private) as (
	select repo, project = any($1::text[]) from repo_projects
	union all select renamed_to, project = any($1::text[]) from repo_projects where renamed_to is not null
	union all select default_repo, key = any($1::text[]) from projects where default_repo is not null
	union all select repo, project_key = any($1::text[]) from spec_sources
	union all select repo, project_key = any($1::text[]) from architecture_sources
	union all select i.repo, p.key is not null from issues i left join private_issues p on p.key = i.key where i.repo is not null
	union all select h.repo, p.key is not null from pull_request_heads h left join private_issues p on p.key = h.issue_key where h.issue_key is not null
	union all select d.repo, p.key is not null from delivery_pull_requests d left join private_issues p on p.key = d.issue_key where d.issue_key is not null
),
named as (
	select lower(repo) as repo, bool_and(private) as private from owners where repo <> '' group by 1
),
forks as (
	select lower(x.head_repo) as repo from pull_request_texts x join named n on n.repo = lower(x.repo) and n.private where x.head_repo <> ''
	union select lower(d.attribution_head_repo) from delivery_pull_requests d join named n on n.repo = lower(d.repo) and n.private where d.attribution_head_repo <> ''
)
select repo from named where private
union
select f.repo from forks f where not exists (select 1 from named n where n.repo = f.repo and not n.private)
order by 1`

// copyRepoFunctionsSQL are the repository rule's two functions, in the session's own schema: each
// writes, over a value, each private repository's made-up name (pg_temp.loadtest_repo_map): over
// a text that is the repository's name, and over the repository a GitHub URL or remote in a text
// or a JSON value names, and over a JSON string that is the name. A text longer than any name or
// URL is left as it is: it is prose, which TextCols replace, and its length is read without
// reading the value.
const copyRepoFunctionsSQL = `
create function pg_temp.loadtest_repo(v text) returns text language plpgsql stable as $f$
declare
	m record;
	o text := v;
begin
	if v is null or octet_length(v) > 2048 then
		return v;
	end if;
	for m in select old, new, pattern from pg_temp.loadtest_repo_map loop
		if lower(o) = m.old then
			return m.new;
		end if;
		if strpos(lower(o), m.old) > 0 then
			o := regexp_replace(o, '(github\.com[/:](?:repos/)?)' || m.pattern || '(?=$|[/.#?])', '\1' || m.new, 'gi');
		end if;
	end loop;
	return o;
end
$f$;
create function pg_temp.loadtest_repo_json(v jsonb) returns jsonb language plpgsql stable as $f$
declare
	m record;
	o text := v::text;
begin
	if v is null then
		return v;
	end if;
	for m in select old, new, pattern from pg_temp.loadtest_repo_map loop
		if strpos(lower(o), m.old) > 0 then
			o := regexp_replace(o, '"' || m.pattern || '"', '"' || m.new || '"', 'gi');
			o := regexp_replace(o, '(github\.com[/:](?:repos/)?)' || m.pattern || '(?=[/.#?"])', '\1' || m.new, 'gi');
		end if;
	end loop;
	return o::jsonb;
end
$f$;`

// scrubPrivateRepositories is the copy's one rule for every repository of a private project
// (privateRepositoriesSQL). It gives each a made-up name and writes that name, in every table the
// copy keeps, over each value that names the repository (copyRepoFunctionsSQL), in every text,
// text array and JSON column: it reads each column's content rather than a list of repository
// columns, so a repository a rule calls an identifier is replaced as one it calls text is. One
// name in every column keeps the joins and foreign keys between them, and every table that holds
// a private repository is updated in one statement, so a foreign key that does not cascade is
// checked once every table holds the new name.
func scrubPrivateRepositories(ctx context.Context, pool *store.Pool, privateProjects []string, seedBase uint64) error {
	rows, err := pool.Query(ctx, privateRepositoriesSQL, privateProjects)
	if err != nil {
		return fmt.Errorf("read the private repositories: %w", err)
	}
	repos, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the private repositories: %w", err)
	}
	if len(repos) == 0 {
		return nil
	}
	rows, err = pool.Query(ctx, `
		select c.table_name, c.column_name, c.udt_name
		from information_schema.columns c
		join information_schema.tables t on t.table_schema = c.table_schema and t.table_name = c.table_name
		where c.table_schema = 'public' and t.table_type = 'BASE TABLE' and c.is_generated = 'NEVER'
		  and c.udt_name in ('text', 'varchar', '_text', '_varchar', 'json', 'jsonb')
		order by 1, 2`)
	if err != nil {
		return fmt.Errorf("read the text columns: %w", err)
	}
	type column struct{ table, name, udt string }
	byTable := map[string][]column{}
	var c column
	if _, err := pgx.ForEachRow(rows, []any{&c.table, &c.name, &c.udt}, func() error {
		if rule, ok := copyRules[c.table]; ok && (rule.Table == copyRuleReplicate || rule.Table == copyRuleGlobal) {
			byTable[c.table] = append(byTable[c.table], c)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read the text columns: %w", err)
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `create temp table loadtest_repo_map (old text primary key, new text not null, pattern text not null) on commit drop`); err != nil {
		return err
	}
	likes := make([]string, len(repos))
	for i, repo := range repos {
		sum := sha256.Sum256([]byte(strconv.FormatUint(seedBase, 10) + ":" + repo))
		name := "private-" + hex.EncodeToString(sum[:4]) + "/repo-" + hex.EncodeToString(sum[4:9])
		if _, err := tx.Exec(ctx, `insert into pg_temp.loadtest_repo_map (old, new, pattern) values ($1, $2, $3)`, repo, name, regexp.QuoteMeta(repo)); err != nil {
			return err
		}
		likes[i] = "%" + repo + "%"
	}
	if _, err := tx.Exec(ctx, copyRepoFunctionsSQL); err != nil {
		return fmt.Errorf("make the repository rule's functions: %w", err)
	}
	// value is c with each private repository replaced, and the test that a row's c changes.
	value := func(c column) (set, changed string) {
		col := quoteIdent(c.name)
		var held, before, after string
		switch c.udt {
		case "_text", "_varchar":
			set = fmt.Sprintf("array(select pg_temp.loadtest_repo(x) from unnest(%s) with ordinality u(x, o) order by o)::%s[]", col, strings.TrimPrefix(c.udt, "_"))
			held = fmt.Sprintf("exists (select 1 from unnest(%s) x where octet_length(x) <= 2048 and lower(x) like any($1::text[]))", col)
			before, after = col, set
		case "json":
			set = fmt.Sprintf("pg_temp.loadtest_repo_json(%s::jsonb)::json", col)
			held = fmt.Sprintf("lower(%s::text) like any($1::text[])", col)
			before, after = col+"::jsonb", fmt.Sprintf("pg_temp.loadtest_repo_json(%s::jsonb)", col)
		case "jsonb":
			set = fmt.Sprintf("pg_temp.loadtest_repo_json(%s)", col)
			held = fmt.Sprintf("lower(%s::text) like any($1::text[])", col)
			before, after = col, set
		default:
			set = fmt.Sprintf("pg_temp.loadtest_repo(%s)", col)
			held = fmt.Sprintf("octet_length(%s) <= 2048 and lower(%s) like any($1::text[])", col, col)
			before, after = col, set
		}
		return set, fmt.Sprintf("(%s and %s is distinct from %s)", held, after, before)
	}
	var updates []string
	for _, table := range slices.Sorted(maps.Keys(byTable)) {
		cols := byTable[table]
		helds := make([]string, len(cols))
		for i, c := range cols {
			_, helds[i] = value(c)
		}
		holds := make([]bool, len(cols))
		dest := make([]any, len(cols))
		for i := range holds {
			dest[i] = &holds[i]
		}
		probe := make([]string, len(cols))
		for i, held := range helds {
			probe[i] = "coalesce(bool_or(" + held + "), false)"
		}
		if err := tx.QueryRow(ctx, fmt.Sprintf("select %s from %s where %s", strings.Join(probe, ", "), quoteIdent(table), strings.Join(helds, " or ")), likes).Scan(dest...); err != nil {
			return fmt.Errorf("find the private repositories %s holds: %w", table, err)
		}
		var sets, where []string
		for i, c := range cols {
			if holds[i] {
				set, held := value(c)
				sets = append(sets, fmt.Sprintf("%s = %s", quoteIdent(c.name), set))
				where = append(where, held)
			}
		}
		if len(sets) > 0 {
			updates = append(updates, fmt.Sprintf("u%d as (update %s set %s where %s returning 1)", len(updates), quoteIdent(table), strings.Join(sets, ", "), strings.Join(where, " or ")))
		}
	}
	if len(updates) > 0 {
		if _, err := tx.Exec(ctx, "with "+strings.Join(updates, ",\n")+"\nselect 1", likes); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `drop function pg_temp.loadtest_repo(text); drop function pg_temp.loadtest_repo_json(jsonb)`); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

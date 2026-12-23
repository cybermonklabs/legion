package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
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

// replacePrivateJSON walks a JSON value and replaces every string in no structural position
// (scrubJSONValue) with synthetic text of the same byte length, line count, and dispatch:// count.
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
	scrubbed := scrubJSONValue(val, "", &seq)
	return json.Marshal(scrubbed)
}

// scrubJSONValue is v, a JSON value of a private row that stands under field (the key of the
// object holding it; an array's elements stand under the array's, and a whole value under ""),
// with each string replaced but one in a structural position (structuralJSONString).
func scrubJSONValue(v any, field string, seed *uint64) any {
	switch x := v.(type) {
	case string:
		if structuralJSONString(field, x) {
			return x
		}
		*seed++
		return replacePrivateString(x, *seed)
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			out[i] = scrubJSONValue(elem, field, seed)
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
			out[k] = scrubJSONValue(x[k], k, seed)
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

var (
	// scrubIssueKeyRE is a whole issue key.
	scrubIssueKeyRE = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}-[0-9]+$`)
	// scrubDigestRE is a whole SHA-1 or SHA-256 digest in hex, a commit's or a text sum's.
	scrubDigestRE = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	// scrubNumberRE is a whole number written as text.
	scrubNumberRE = regexp.MustCompile(`^-?[0-9]+$`)
)

// Structural positions keep the forms their readers parse; a prose value of the same form must
// still be replaced. The field name supplies that position, not the value's shape alone.
func structuralJSONString(field, s string) bool {
	if s == "" || scrubStructuralJSONFields[field] {
		return true
	}
	switch f := strings.ToLower(field); {
	case f == "at" || strings.HasSuffix(f, "_at"):
		_, err := time.Parse(time.RFC3339Nano, s)
		return err == nil
	case f == "id" || f == "ids" || strings.HasSuffix(f, "_id") || strings.HasSuffix(f, "_ids"):
		return scrubUUIDRE.MatchString(s) || scrubIssueKeyRE.MatchString(s) || scrubNumberRE.MatchString(s)
	case f == "key" || f == "issue" || strings.HasSuffix(f, "_key") || strings.HasSuffix(f, "_keys"):
		return scrubIssueKeyRE.MatchString(s)
	case strings.HasSuffix(f, "sha") || strings.HasSuffix(f, "sha256") || strings.HasSuffix(f, "commit"):
		return scrubDigestRE.MatchString(s)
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
//     text of the same byte length, line count, and dispatch:// link count, records the SHA-256 of
//     the text each replaced delta version builds (rehashPrivateVersionForms), and replaces the
//     prose of each value tuple and each node row of a private node (scrubPrivateValueTuples).
//  3. Gives each private project's repository a made-up name in every column that holds it
//     (scrubPrivateRepositories).
//  4. Replaces each private word of the private rows' id, key and meta-text columns, and renames
//     each private project's key (scrubPrivateIDs); the steps after it name the private projects
//     by their new keys and recompute what they derive from the replaced text over its words.
//  5. Replaces private/author embeddings rows' vectors with deterministic seeded vectors.
//  6. Deletes Yjs rows (doc_updates, doc_snapshots, doc_checkpoints) for every private/author doc
//     and reseeds doc_updates from its replaced newest markdown via docs.CopySeedUpdate +
//     PgVersioned.AppendUpdateTx, aligning artifact_versions.doc_update_version in the same tx.
//  7. Empties every omit and cache table (including text_trees, search_term_stats, request_keys)
//     so no cached private text survives.
//
// It answers the private projects by their source keys and the id rule, whose renameRecord gives
// the copy's record the names the database now holds.
func scrubPrivateData(ctx context.Context, database *store.Store, explicitPrivate []string, seedBase uint64) ([]string, *copyPrivateIDs, error) {
	privateProjects, err := resolvePrivateProjects(ctx, database.Pool, explicitPrivate)
	if err != nil {
		return nil, nil, err
	}

	colTypes, err := loadColumnTypes(ctx, database.Pool)
	if err != nil {
		return nil, nil, err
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
			return nil, nil, fmt.Errorf("scrub table %s: %w", table, err)
		}
	}
	if err := rehashPrivateVersionForms(ctx, database.Pool, privateProjects, seedBase); err != nil {
		return nil, nil, err
	}
	if err := scrubPrivateValueTuples(ctx, database.Pool, colTypes, privateProjects, seedBase); err != nil {
		return nil, nil, err
	}
	repoNames, err := scrubPrivateRepositories(ctx, database, privateProjects, seedBase)
	if err != nil {
		return nil, nil, fmt.Errorf("replace private repositories: %w", err)
	}
	// A cache table's foreign key may name a private project's key (search_term_stats), which the
	// id rule renames and no rule of the cache table follows, so the cache is emptied first.
	if err := truncateNonKeptTables(ctx, database.Pool); err != nil {
		return nil, nil, fmt.Errorf("truncate omit/derived/cache tables: %w", err)
	}
	ids, err := scrubPrivateIDs(ctx, database, privateProjects, repoNames, seedBase)
	if err != nil {
		return nil, nil, fmt.Errorf("replace the private words of id, key and meta-text columns: %w", err)
	}
	renamed := ids.renamedKeys(privateProjects)

	// Recompute search_text_versions.search for private/author rows after body and artifact_versions
	// markdown have been replaced, since search_text_versions has no trigger maintaining search.
	if err := recomputePrivateSearchTextVersions(ctx, database.Pool, renamed); err != nil {
		return nil, nil, fmt.Errorf("recompute private search_text_versions.search: %w", err)
	}

	// Replace embeddings vectors with fixed-seed deterministic vectors and updated hashes.
	if err := scrubPrivateEmbeddings(ctx, database.Pool, renamed, seedBase); err != nil {
		return nil, nil, fmt.Errorf("scrub private embeddings: %w", err)
	}

	// Rebuild Yjs rooms of every private or author-visibility document from its scrubbed markdown.
	if err := reseedPrivateDocuments(ctx, database, renamed); err != nil {
		return nil, nil, fmt.Errorf("reseed private document rooms: %w", err)
	}

	// Empty all omit, derived, and cache tables (including text_trees and search projections).
	if err := truncateNonKeptTables(ctx, database.Pool); err != nil {
		return nil, nil, fmt.Errorf("truncate omit/derived/cache tables: %w", err)
	}

	return privateProjects, ids, nil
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
			out, err := json.Marshal(scrubJSONValue(v, "", &seq))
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
				(select %s from public.artifact_versions a
				 where a.artifact_id = t.spec_artifact_id and a.number = t.spec_version))
			else search_vector('', search_text(t.body))
		end
		where %s`, versions.TextOf("a"), where), privateProjects)
	return err
}

// reseedPrivateDocuments gives every private or author-visibility document a room of one update
// made from its replaced newest markdown (reseedDocuments).
func reseedPrivateDocuments(ctx context.Context, database *store.Store, privateProjects []string) error {
	rows, err := database.Pool.Query(ctx, `
		select a.id::text
		from artifacts a
		left join issues i on i.key = a.issue_key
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
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("list private documents to reseed: %w", err)
	}
	return reseedDocuments(ctx, database, ids)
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

// copyDocumentRoomTables are the tables that hold a document room's Yjs state, keyed by its
// artifact: a reseed deletes them and writes one update from the document's markdown.
var copyDocumentRoomTables = []string{"doc_updates", "doc_snapshots", "doc_checkpoints"}

func reseedOneDocumentRoomTx(ctx context.Context, tx pgx.Tx, persist *docs.PgVersioned, artifactID string, seedUpdate []byte) error {
	deletes := &pgx.Batch{}
	for _, table := range append(slices.Clone(copyDocumentRoomTables), "doc_settlements_pending") {
		deletes.Queue(`delete from `+quoteIdent(table)+` where artifact_id = $1`, artifactID)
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
		switch {
		case table == "backlink_pending":
		case rule.Table == copyRuleOmit, rule.Table == copyRuleCache:
			tables = append(tables, quoteIdent(table))
		}
	}
	slices.Sort(tables)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	// The kept backlink counts' guards refuse a TRUNCATE or a DELETE of their tables but the
	// worker's (migration 20261221015400).
	if _, err := tx.Exec(ctx, `set local dispatch.backlink_counts_worker = 'on'`); err != nil {
		return err
	}
	if len(tables) > 0 {
		if _, err := tx.Exec(ctx, "truncate table "+strings.Join(tables, ", ")); err != nil {
			return err
		}
	}
	// A migration that adds a link kind marks every kept count stale ('everything'), and no
	// writer marks it again, so those markers stay; the worker counts every ask under them.
	if _, err := tx.Exec(ctx, `delete from backlink_pending where kind <> 'everything'`); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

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
//     text of the same byte length, line count, and dispatch:// link count.
//  3. Replaces private/author embeddings rows' vectors with deterministic seeded vectors.
//  4. Deletes Yjs rows (doc_updates, doc_snapshots, doc_checkpoints) for every private/author doc
//     and reseeds doc_updates from its replaced newest markdown via docs.CopySeedUpdate +
//     PgVersioned.AppendUpdateTx, aligning artifact_versions.doc_update_version in the same tx.
//  5. Empties every omit, derived, and cache table (including text_trees, document_search,
//     search_text_versions, request_keys) so no cached or derived private text survives.
func scrubPrivateData(ctx context.Context, database *store.Store, explicitPrivate []string, seedBase uint64) ([]string, error) {
	privateProjects, err := resolvePrivateProjects(ctx, database.Pool, explicitPrivate)
	if err != nil {
		return nil, err
	}
	if privateProjects == nil {
		privateProjects = []string{}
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
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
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
	selectSQL := fmt.Sprintf("select %s from %s t where %s",
		strings.Join(selectCols, ", "),
		quoteIdent(table),
		where,
	)

	type rowUpdate struct {
		pkVals  []any
		newVals []any
	}

	rows, err := pool.Query(ctx, selectSQL, privateProjects)
	if err != nil {
		return fmt.Errorf("select private rows (%s): %w", selectSQL, err)
	}
	var updates []rowUpdate
	rowIdx := uint64(0)
	for rows.Next() {
		rawVals, err := rows.Values()
		if err != nil {
			rows.Close()
			return fmt.Errorf("read row values: %w", err)
		}
		pkVals := make([]any, len(rule.PKCols))
		copy(pkVals, rawVals[:len(rule.PKCols)])

		newVals := make([]any, len(rule.TextCols))
		for i, col := range rule.TextCols {
			orig := rawVals[len(rule.PKCols)+i]
			colSeed := hashScrubSeed(seedBase, table, col, rowIdx)
			ct := types[col]
			scrubbed, err := scrubColumnValue(orig, ct, colSeed)
			if err != nil {
				rows.Close()
				return fmt.Errorf("scrub %s.%s: %w", table, col, err)
			}
			newVals[i] = scrubbed
		}
		updates = append(updates, rowUpdate{pkVals: pkVals, newVals: newVals})
		rowIdx++
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	if len(updates) == 0 {
		return nil
	}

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

	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	for _, u := range updates {
		args := append(slices.Clone(u.newVals), u.pkVals...)
		if _, err := tx.Exec(ctx, updateSQL, args...); err != nil {
			return fmt.Errorf("update %s: %w", table, err)
		}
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
		var raw []byte
		switch v := orig.(type) {
		case []byte:
			raw = v
		case string:
			raw = []byte(v)
		default:
			var err error
			raw, err = json.Marshal(v)
			if err != nil {
				return nil, err
			}
		}
		scrubbed, err := replacePrivateJSON(raw, seed)
		if err != nil {
			return nil, err
		}
		return string(scrubbed), nil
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
		textSnapshot string
		hasEmbedding bool
	}
	rows, err := pool.Query(ctx, `select t.kind, t.id, t.text_snapshot, (t.embedding is not null) from embeddings t where `+where, privateProjects)
	if err != nil {
		return fmt.Errorf("select private embeddings: %w", err)
	}
	var list []embRow
	for rows.Next() {
		var r embRow
		if err := rows.Scan(&r.kind, &r.id, &r.textSnapshot, &r.hasEmbedding); err != nil {
			rows.Close()
			return err
		}
		list = append(list, r)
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

	for i, r := range list {
		sum := sha256.Sum256([]byte(r.textSnapshot))
		hashHex := hex.EncodeToString(sum[:])
		vec := stubEmbedVectorOf(fmt.Sprintf("copy-private:%d:%s:%s:%d", seedBase, r.kind, r.id, i))
		vecText := formatPgVector(vec)
		if r.hasEmbedding {
			if _, err := tx.Exec(ctx, `
				update embeddings
				set content_hash = $3,
				    embedded_hash = $3,
				    embedding = $4::vector
				where kind = $1 and id = $2
			`, r.kind, r.id, hashHex, vecText); err != nil {
				return fmt.Errorf("update private embedding (%s, %s): %w", r.kind, r.id, err)
			}
		} else {
			if _, err := tx.Exec(ctx, `
				update embeddings
				set content_hash = $3
				where kind = $1 and id = $2
			`, r.kind, r.id, hashHex); err != nil {
				return fmt.Errorf("update private embedding hash (%s, %s): %w", r.kind, r.id, err)
			}
		}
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

func reseedOneDocumentRoomTx(ctx context.Context, tx pgx.Tx, persist *docs.PgVersioned, artifactID string, seedUpdate []byte) error {
	for _, stmt := range []string{
		`delete from doc_updates where artifact_id = $1`,
		`delete from doc_snapshots where artifact_id = $1`,
		`delete from doc_checkpoints where artifact_id = $1`,
		`delete from doc_settlements_pending where artifact_id = $1`,
	} {
		if _, err := tx.Exec(ctx, stmt, artifactID); err != nil {
			return err
		}
	}
	ver, err := persist.AppendUpdateTx(ctx, tx, artifactID, seedUpdate, true)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		update artifact_versions
		set doc_update_version = $2
		where artifact_id = $1
		  and number = (select max(number) from artifact_versions where artifact_id = $1)
	`, artifactID, int64(ver)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1`, artifactID); err != nil {
		return err
	}
	return nil
}

func truncateNonKeptTables(ctx context.Context, pool *store.Pool) error {
	var tables []string
	for table, rule := range copyRules {
		switch rule.Table {
		case copyRuleOmit, copyRuleDerived, copyRuleCache:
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

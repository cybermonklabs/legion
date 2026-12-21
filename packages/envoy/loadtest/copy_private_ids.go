package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The id rule (scrubPrivateIDs) is how the copy meets the ruling that no id, key or meta-text
// column of a table with private rows keeps a private project's text. It reads each column whose
// rule names it as holding no prose (every text-capable column of a kept table but its TextCols,
// which the prose rule replaces, and its RepoCols, which the repository rule renames), word by
// word (copyWords), outside its UUIDs and times (copyIDNoWord). It replaces each word that a
// private row of a table that holds private rows (copyIDSchema.holdsPrivateRows) holds in such a
// column and that is no one of these:
//   - a word a row of such a table that is not private holds in such a column: the copy keeps
//     that row as it is, so the word is in the copy already and no private project's text, and
//     keeping it keeps every join between that row and a private one;
//   - a word of the server's own values (copyServerVocabulary), of a check constraint's literals
//     or of an enum's labels: the server compares the column with it, and its code, which is
//     public, holds it;
//   - 'author', the visibility by which a row is private;
//   - a word of a made-up repository name, or a number, or a word of one letter.
// It replaces such a word in every row of every kept table whose such a column holds it, a table
// no project owns among them, as renameWholeNames renames a private key or repository: a commit,
// a login or a group a private row names stands in a table of no owner too (pull_request_window_
// checks, access_groups), whose rows join the private ones by it.
// The replacement is a function of the word alone, the same in every row of every table, so
// every join still matches, and keeps its form: a letter stays a letter of its case, a digit a
// digit, a hex digest hex, and a word of capitals and digits its first letter (a Slack channel's
// C or G). A private project's key is no such word: where no public row names it, it gets a
// made-up key of its form in every row of every kept table, its issues' keys with it, and the
// copy's record names it by that key (copyPrivateIDs.renameRecord).
//
// It runs on every copy of production, whose author-only interaction nodes are private rows.
// Its cost, in reads of the id, key and meta-text values of the kept tables (the columns above):
//   - the distinct values of the private rows, read into the process;
//   - every other row of each table that holds private rows, read inside Postgres for the words
//     it keeps;
//   - every row of every kept table, read inside Postgres for the made-up words some row holds
//     already (avoidHeld): once, and once more for each round in which a made-up word is one some
//     row holds, 8 rounds at most;
//   - every row of each table that holds no private row, read inside Postgres for the rows that
//     hold a replaced word;
//   - the private rows and those rows, read into the process in batches of copyScrubBatchRows, of
//     which it writes the ones it changes, in one statement.
// Let B be the bytes in those columns, P the bytes in private rows and R the bytes in matching
// rows of tables with no private rows. With one collision-check round the scans read at most
// 2B + P + R bytes, at most 3B; with all 8 rounds the bound is 10B. This excludes the separate
// project-key rename and database costs of the ownership predicates, sorting, indexes and
// triggers. Process memory holds the distinct private words and their replacements, plus one
// batch of at most copyScrubBatchRows rewritten rows; PostgreSQL stores staged changed rows.

// copyIDNoWord is a UUID or a time, which the id rule reads no word of: neither holds text, and a
// time a reader parses (an interaction's ends_at, which the census casts to timestamptz) would be
// none once its words were replaced.
var copyIDNoWord = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}|[0-9]{4}-[0-9]{2}-[0-9]{2}[Tt ][0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?(?:[Zz]|[+-][0-9]{2}(?::?[0-9]{2})?)?`)

// copyIDHex is a word the id rule replaces with hex: a hex digest or a commit, at least 7 digits.
var copyIDHex = regexp.MustCompile(`^[0-9a-f]{7,}$`)

// copyIDTable is a kept table as the id rule reads it: its columns that hold no prose, whether it
// holds private rows (copyIDSchema.holdsPrivateRows), and the selections, over row t, of its
// private rows and its public ones, where it holds private rows, and of the rows the rule
// rewrites: its private rows, or, in a table that holds none, each row that holds a word the rule
// replaces. A selection of a table that holds private rows names $1, the private projects.
type copyIDTable struct {
	name                     string
	columns                  []copyRepoColumn
	holds                    bool
	private, public, rewrite string
}

// copyPrivateIDs is one run of the id rule: the words it keeps, the made-up word of each word it
// replaces, and the made-up key of each private project it renames.
type copyPrivateIDs struct {
	seed  uint64
	keep  map[string]bool
	words map[string]string
	keys  map[string]string
	taken map[string]bool
}

// copyForeignKey is one foreign key: table's cols name ref's refs, pair by pair.
type copyForeignKey struct {
	table, ref string
	cols, refs []string
}

// copyIDSchema reads which kept tables hold private rows (holdsPrivateRows) and how their private
// and public rows are selected: the columns that name a row's project (project, project_key, its
// rule's ProjectKeyCol; projects' key) or its issue (issue_key, its rule's IssueKeyCol), the
// foreign keys, the partitions, and the tuple table of each node table (nodeTuples).
type copyIDSchema struct {
	projectCols, issueCols map[string][]string
	fks                    map[string][]copyForeignKey
	parted                 map[string]bool
	nodes                  map[string]string
}

func readCopyIDSchema(ctx context.Context, pool *store.Pool) (*copyIDSchema, error) {
	s := &copyIDSchema{projectCols: map[string][]string{}, issueCols: map[string][]string{}, fks: map[string][]copyForeignKey{}, parted: map[string]bool{}, nodes: nodeTuples()}
	rows, err := pool.Query(ctx, `
		select c.conrelid::regclass::text, c.confrelid::regclass::text,
			array_agg(a.attname::text order by k.ord), array_agg(af.attname::text order by k.ord)
		from pg_constraint c
		cross join lateral unnest(c.conkey, c.confkey) with ordinality as k(col, fcol, ord)
		join pg_attribute a on a.attrelid = c.conrelid and a.attnum = k.col
		join pg_attribute af on af.attrelid = c.confrelid and af.attnum = k.fcol
		where c.contype = 'f' and c.connamespace = 'public'::regnamespace
		group by c.oid, c.conrelid, c.confrelid
		order by 1, 2, 3`)
	if err != nil {
		return nil, fmt.Errorf("read the foreign keys: %w", err)
	}
	var f copyForeignKey
	if _, err := pgx.ForEachRow(rows, []any{&f.table, &f.ref, &f.cols, &f.refs}, func() error {
		s.fks[f.table] = append(s.fks[f.table], f)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the foreign keys: %w", err)
	}
	rows, err = pool.Query(ctx, `select c.relname::text from pg_class c where c.relnamespace = 'public'::regnamespace and c.relispartition`)
	if err != nil {
		return nil, fmt.Errorf("read the partitions: %w", err)
	}
	parts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the partitions: %w", err)
	}
	for _, p := range parts {
		s.parted[p] = true
	}
	rows, err = pool.Query(ctx, `select table_name::text, column_name::text from information_schema.columns
		where table_schema = 'public' and column_name in ('project', 'project_key', 'issue_key') order by 1, 2`)
	if err != nil {
		return nil, fmt.Errorf("read the owner columns: %w", err)
	}
	add := func(cols map[string][]string, table, column string) {
		if column != "" && !s.parted[table] && !slices.Contains(cols[table], column) {
			cols[table] = append(cols[table], column)
		}
	}
	var table, column string
	if _, err := pgx.ForEachRow(rows, []any{&table, &column}, func() error {
		if column == "issue_key" {
			add(s.issueCols, table, column)
		} else {
			add(s.projectCols, table, column)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the owner columns: %w", err)
	}
	for table, rule := range copyRules {
		add(s.projectCols, table, rule.ProjectKeyCol)
		add(s.issueCols, table, rule.IssueKeyCol)
	}
	add(s.projectCols, "projects", "key")
	return s, nil
}

// holdsPrivateRows reports whether table holds private rows, the one definition the id rule and
// TestNoTextOfAPrivateProjectSurvivesTheCopy share: a column names a row's project or issue, it
// is a node table whose private nodes privateNodeWhere selects or the tuple table of one (its
// rule's ValueTuplesOf), or a foreign key names a table that holds private rows.
func (s *copyIDSchema) holdsPrivateRows(table string, seen map[string]bool) bool {
	if len(s.projectCols[table])+len(s.issueCols[table]) > 0 || s.nodes[table] != "" || copyRules[table].ValueTuplesOf != "" {
		return true
	}
	if seen[table] {
		return false
	}
	seen = withTable(seen, table)
	for _, f := range s.fks[table] {
		if f.ref != table && s.holdsPrivateRows(f.ref, seen) {
			return true
		}
	}
	return false
}

// withTable is seen and table, a set of its own.
func withTable(seen map[string]bool, table string) map[string]bool {
	out := map[string]bool{table: true}
	maps.Copy(out, seen)
	return out
}

// copyIDDepth bounds how many foreign keys a selection of a table's rows follows to its owner: a
// table a project owns through foreign keys alone hangs off an owner's row within two.
const copyIDDepth = 2

// private is the selection of table's private rows, over alias with $1 the private projects: one
// of a private project, of an issue of one or of an author-only issue, an author-only node or one
// part of a private issue (privateNodeWhere), a tuple of a private node, one its rule's
// PrivateScrubWhere selects, or one whose foreign key names a private row. Every other row the
// copy keeps as it is, a row of no owner among them.
func (s *copyIDSchema) private(table, alias string, depth int, seen map[string]bool) string {
	seen = withTable(seen, table)
	var privates []string
	if rule := copyRules[table]; depth == 0 && alias == "t" && strings.TrimSpace(rule.PrivateScrubWhere) != "" {
		privates = append(privates, "("+rule.PrivateScrubWhere+")")
	}
	for _, col := range s.projectCols[table] {
		privates = append(privates, alias+"."+quoteIdent(col)+" = any($1::text[])")
	}
	for _, col := range s.issueCols[table] {
		c, i := alias+"."+quoteIdent(col), fmt.Sprintf("i%d", depth)
		privates = append(privates, fmt.Sprintf(`exists (select 1 from issues %[1]s where %[1]s.key = %[2]s and (%[1]s.project_key = any($1::text[])
			or exists (select 1 from graph_nodes gi where gi.kind = 'issue' and gi.id = %[1]s.key and gi.visibility = 'author')))`, i, c))
	}
	if tuples, ok := s.nodes[table]; ok {
		privates = append(privates, fmt.Sprintf("exists (select 1 from %s n where n.kind = %s.kind and n.id = %s.id and %s)",
			quoteIdent(table), alias, alias, privateNodeWhere(tuples, slices.Contains(s.projectCols[table], "project_key"))))
	}
	if nodes := copyRules[table].ValueTuplesOf; nodes != "" && !seen[nodes] && depth < copyIDDepth {
		node := fmt.Sprintf("n%d", depth)
		privates = append(privates, fmt.Sprintf("exists (select 1 from %[1]s %[2]s where %[2]s.kind = %[3]s.from_kind and %[2]s.id = %[3]s.from_id and %[4]s)",
			quoteIdent(nodes), node, alias, s.private(nodes, node, depth+1, seen)))
	}
	if depth < copyIDDepth {
		for i, f := range s.fks[table] {
			if seen[f.ref] || !s.holdsPrivateRows(f.ref, nil) {
				continue
			}
			parent := fmt.Sprintf("p%d_%d", depth, i)
			on := make([]string, len(f.cols))
			for j := range f.cols {
				on[j] = fmt.Sprintf("%s.%s = %s.%s", parent, quoteIdent(f.refs[j]), alias, quoteIdent(f.cols[j]))
			}
			privates = append(privates, fmt.Sprintf("exists (select 1 from %s %s where %s and %s)",
				quoteIdent(f.ref), parent, strings.Join(on, " and "), s.private(f.ref, parent, depth+1, seen)))
		}
	}
	if len(privates) == 0 {
		return "false"
	}
	return "(" + strings.Join(privates, " or ") + ")"
}

// copyIDTables is each kept table with its columns that hold no prose (copyIDTable), partitions
// aside, which their partitioned table's statements reach.
func copyIDTables(s *copyIDSchema, byTable map[string][]copyRepoColumn) []copyIDTable {
	var out []copyIDTable
	for _, table := range slices.Sorted(maps.Keys(byTable)) {
		if s.parted[table] {
			continue
		}
		rule := copyRules[table]
		var cols []copyRepoColumn
		for _, c := range byTable[table] {
			if !slices.Contains(rule.TextCols, c.name) && !slices.Contains(rule.RepoCols, c.name) {
				cols = append(cols, c)
			}
		}
		if len(cols) == 0 {
			continue
		}
		t := copyIDTable{name: table, columns: cols, holds: s.holdsPrivateRows(table, nil)}
		if t.holds {
			t.private = s.private(table, "t", 0, nil)
			t.public = "not coalesce(" + t.private + ", false)"
			t.rewrite = t.private
		} else {
			t.rewrite = "exists (select 1 from regexp_split_to_table(" + t.text() + ", '[^[:alnum:]]+') w(word) join pg_temp.loadtest_id_words p on p.word = w.word)"
		}
		out = append(out, t)
	}
	return out
}

// text is the text of row t's columns, one after another, the id rule reads the words of.
func (t copyIDTable) text() string {
	parts := make([]string, len(t.columns))
	for i, c := range t.columns {
		parts[i] = copyIDText(c, "t")
	}
	return "concat_ws(' ', " + strings.Join(parts, ", ") + ")"
}

// copyIDText is column c of row t as the text the id rule reads its words from.
func copyIDText(c copyRepoColumn, alias string) string {
	col := alias + "." + quoteIdent(c.name)
	if c.typ == "bytea" && !c.array {
		return "encode(" + col + ", 'escape')"
	}
	return col + "::text"
}

// eachWord calls fn with each word of s outside its UUIDs and times (copyIDNoWord).
func eachWord(s string, fn func(word string)) {
	last := 0
	for _, m := range append(copyIDNoWord.FindAllStringIndex(s, -1), []int{len(s), len(s)}) {
		for _, word := range copyWords(s[last:m[0]]) {
			fn(word)
		}
		last = m[1]
	}
}

// keptWord reports whether the id rule keeps word whatever rows hold it: a number, a word of one
// letter, which holds no text, or a word of the server's values or the schema's literals.
func (x *copyPrivateIDs) keptWord(word string) bool {
	if utf8.RuneCountInString(word) < 2 || x.keep[word] {
		return true
	}
	return !strings.ContainsFunc(word, func(r rune) bool { return !unicode.IsDigit(r) })
}

// scrubPrivateIDs runs the id rule (above) over a database whose prose and repositories the copy
// already replaced, with privateProjects the private projects and repoNames the repository rule's
// made-up names. It answers the rule, whose renameRecord gives the copy's record the same names.
func scrubPrivateIDs(ctx context.Context, database *store.Store, privateProjects, repoNames []string, seed uint64) (*copyPrivateIDs, error) {
	pool := database.Pool
	byTable, err := keptTextColumns(ctx, pool)
	if err != nil {
		return nil, err
	}
	schema, err := readCopyIDSchema(ctx, pool)
	if err != nil {
		return nil, err
	}
	tables := copyIDTables(schema, byTable)
	x := &copyPrivateIDs{seed: seed, keep: maps.Clone(copyServerVocabulary), words: map[string]string{}, keys: map[string]string{}, taken: map[string]bool{}}
	x.keep["author"] = true
	for _, name := range repoNames {
		for _, word := range copyWords(name) {
			x.keep[word] = true
		}
	}
	rows, err := pool.Query(ctx, `
		select pg_get_constraintdef(c.oid) from pg_constraint c where c.contype = 'c' and c.connamespace = 'public'::regnamespace
		union all
		select quote_literal(e.enumlabel) from pg_enum e join pg_type ty on ty.oid = e.enumtypid where ty.typnamespace = 'public'::regnamespace`)
	if err != nil {
		return nil, fmt.Errorf("read the schema's literals: %w", err)
	}
	literal := regexp.MustCompile(`'((?:[^']|'')*)'`)
	var def string
	if _, err := pgx.ForEachRow(rows, []any{&def}, func() error {
		for _, m := range literal.FindAllStringSubmatch(def, -1) {
			for _, word := range copyWords(m[1]) {
				x.keep[word] = true
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the schema's literals: %w", err)
	}
	privateKeys := map[string]bool{}
	for _, key := range privateProjects {
		privateKeys[key] = true
	}

	// The words of the private rows, less the ones kept whatever holds them.
	words := map[string]bool{}
	for _, t := range tables {
		if !t.holds {
			continue
		}
		rows, err := pool.Query(ctx, fmt.Sprintf("select distinct %s from %s t where %s", t.text(), quoteIdent(t.name), t.private), privateProjects)
		if err != nil {
			return nil, fmt.Errorf("read the private words of %s: %w", t.name, err)
		}
		var value string
		if _, err := pgx.ForEachRow(rows, []any{&value}, func() error {
			eachWord(value, func(word string) {
				x.taken[strings.ToLower(word)] = true
				if !x.keptWord(word) {
					words[word] = true
				}
			})
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the private words of %s: %w", t.name, err)
		}
	}
	for word := range x.keep {
		x.taken[strings.ToLower(word)] = true
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `create temp table loadtest_id_words (word text primary key) on commit drop`); err != nil {
		return nil, err
	}
	sortedWords := slices.Sorted(maps.Keys(words))
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{"loadtest_id_words"}, []string{"word"}, pgx.CopyFromSlice(len(sortedWords), func(i int) ([]any, error) {
		return []any{sortedWords[i]}, nil
	})); err != nil {
		return nil, fmt.Errorf("write the private words: %w", err)
	}
	// Each word a public row of a table that holds private rows holds stays.
	for _, t := range tables {
		if len(words) == 0 {
			break
		}
		if !t.holds {
			continue
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`delete from pg_temp.loadtest_id_words w using (
			select regexp_split_to_table(%s, '[^[:alnum:]]+') as word from %s t where %s) p where w.word = p.word`,
			t.text(), quoteIdent(t.name), t.public), privateProjects); err != nil {
			return nil, fmt.Errorf("find the public words of %s: %w", t.name, err)
		}
	}
	rows, err = tx.Query(ctx, `select word from pg_temp.loadtest_id_words order by 1`)
	if err != nil {
		return nil, err
	}
	private, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var keyRenames []copyRename
	for _, word := range private {
		if privateKeys[word] {
			x.keys[word] = x.image(word)
			keyRenames = append(keyRenames, copyRename{old: word, new: x.keys[word]})
			continue
		}
		x.words[word] = x.image(word)
	}
	if err := x.avoidHeld(ctx, tx, tables); err != nil {
		return nil, err
	}

	// The private projects' keys first, in every row of every kept table, then the words the rule
	// replaces, in the rows it rewrites, which name the keys by their new keys.
	restore, err := pauseKeptByTriggers(ctx, tx, len(keyRenames) > 0)
	if err != nil {
		return nil, err
	}
	// A trigger left on records the rename under the old key as it fires (a change log such as
	// delivery_rank_issue_revisions writes a row for the key that went away), so once each pass's
	// deferred events fire, a row whose key column still names an old key describes a project or an
	// issue the database no longer holds and is dropped, and the rename runs again over any other
	// place a trigger wrote an old key. A table whose trigger events wait for the commit cannot be
	// altered, so the events fire before the triggers are turned back on.
	var reseed []string
	for range 2 {
		docs, err := renameWholeNames(ctx, tx, byTable, keyRenames, copyKeyNameForm)
		if err != nil {
			return nil, fmt.Errorf("rename the private projects' keys: %w", err)
		}
		reseed = append(reseed, docs...)
		if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
			return nil, err
		}
		if err := dropOldKeyRows(ctx, tx, keyRenames); err != nil {
			return nil, err
		}
	}
	slices.Sort(reseed)
	reseed = slices.Compact(reseed)
	if err := restore(); err != nil {
		return nil, err
	}
	for _, r := range keyRenames {
		var drop string
		if err := tx.QueryRow(ctx, `select format('drop table if exists public.%I', public.meaning_vectors_partition_name($1))`, r.old).Scan(&drop); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, drop); err != nil {
			return nil, fmt.Errorf("drop the meaning vectors partition of %s, whose rows its new key holds: %w", r.old, err)
		}
	}
	if err := x.rewriteRows(ctx, tx, tables, x.renamedKeys(privateProjects)); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return x, reseedDocuments(ctx, database, reseed)
}

// image is word's made-up word (the id rule's form), one no other word takes.
func (x *copyPrivateIDs) image(word string) string {
	upper := !strings.ContainsFunc(word, func(r rune) bool { return !unicode.IsUpper(r) && !unicode.IsDigit(r) }) && unicode.IsUpper([]rune(word)[0])
	hex := copyIDHex.MatchString(word)
	for attempt := uint64(0); ; attempt++ {
		sum := sha256.Sum256(fmt.Appendf(nil, "%d:%d:%s", x.seed, attempt, word))
		rng := rand.New(rand.NewPCG(binary.LittleEndian.Uint64(sum[:8]), binary.LittleEndian.Uint64(sum[8:16])))
		var b strings.Builder
		for i, r := range word {
			switch {
			case i == 0 && upper:
				b.WriteRune(r)
			case hex:
				b.WriteByte("0123456789abcdef"[rng.IntN(16)])
			case unicode.IsDigit(r):
				b.WriteByte(byte('0' + rng.IntN(10)))
			case unicode.IsUpper(r):
				b.WriteByte(byte('A' + rng.IntN(26)))
			default:
				b.WriteByte(byte('a' + rng.IntN(26)))
			}
		}
		image := b.String()
		if !x.taken[strings.ToLower(image)] {
			x.taken[strings.ToLower(image)] = true
			return image
		}
	}
}

// avoidHeld makes a word again, until none does, where its made-up word is a word some row of the
// id rule's columns or a project's key already holds, so no replacement joins a row it did not.
func (x *copyPrivateIDs) avoidHeld(ctx context.Context, tx pgx.Tx, tables []copyIDTable) error {
	for range 8 {
		images := map[string]string{}
		for word, image := range x.words {
			images[image] = word
		}
		for word, image := range x.keys {
			images[image] = word
		}
		if len(images) == 0 {
			return nil
		}
		if _, err := tx.Exec(ctx, `create temp table loadtest_id_images (image text primary key) on commit drop`); err != nil {
			return err
		}
		sorted := slices.Sorted(maps.Keys(images))
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"loadtest_id_images"}, []string{"image"}, pgx.CopyFromSlice(len(sorted), func(i int) ([]any, error) {
			return []any{sorted[i]}, nil
		})); err != nil {
			return err
		}
		held := map[string]bool{}
		sources := []string{"select key as word from projects"}
		for _, t := range tables {
			sources = append(sources, fmt.Sprintf("select regexp_split_to_table(%s, '[^[:alnum:]]+') from %s t", t.text(), quoteIdent(t.name)))
		}
		for _, source := range sources {
			rows, err := tx.Query(ctx, "select i.image from pg_temp.loadtest_id_images i where i.image in ("+source+")")
			if err != nil {
				return err
			}
			found, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return err
			}
			for _, image := range found {
				held[image] = true
			}
		}
		if _, err := tx.Exec(ctx, `drop table pg_temp.loadtest_id_images`); err != nil {
			return err
		}
		if len(held) == 0 {
			return nil
		}
		for image := range held {
			word := images[image]
			if _, ok := x.keys[word]; ok {
				x.keys[word] = x.image(word)
			} else {
				x.words[word] = x.image(word)
			}
		}
	}
	return fmt.Errorf("the id rule found no made-up word that no row holds for some words after 8 rounds")
}

// renamedKeys is keys with each private project's key the rule renames given its new key.
func (x *copyPrivateIDs) renamedKeys(keys []string) []string {
	out := make([]string, len(keys))
	for i, key := range keys {
		out[i] = x.key(key)
	}
	return out
}

// key is a project's key as the copy names it.
func (x *copyPrivateIDs) key(key string) string {
	if renamed, ok := x.keys[key]; ok {
		return renamed
	}
	return key
}

// text is s with each word the rule replaces given its made-up word.
func (x *copyPrivateIDs) text(s string) string {
	if len(x.words) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	replace := func(part string) {
		start := -1
		flush := func(end int) {
			if start < 0 {
				return
			}
			word := part[start:end]
			if image, ok := x.words[word]; ok {
				word = image
			}
			b.WriteString(word)
			start = -1
		}
		for i, r := range part {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				if start < 0 {
					start = i
				}
				continue
			}
			flush(i)
			b.WriteRune(r)
		}
		flush(len(part))
	}
	for _, m := range append(copyIDNoWord.FindAllStringIndex(s, -1), []int{len(s), len(s)}) {
		replace(s[last:m[0]])
		b.WriteString(s[m[0]:m[1]])
		last = m[1]
	}
	return b.String()
}

// json is raw, a JSON value, with the rule applied to each of its strings and object keys, and
// whether that changed any; raw as it is where it changed none.
func (x *copyPrivateIDs) json(raw string) (string, bool, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return "", false, err
	}
	changed := false
	text := func(s string) string {
		out := x.text(s)
		changed = changed || out != s
		return out
	}
	var walk func(v any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case string:
			return text(v)
		case []any:
			for i := range v {
				v[i] = walk(v[i])
			}
			return v
		case map[string]any:
			out := make(map[string]any, len(v))
			for k, e := range v {
				out[text(k)] = walk(e)
			}
			return out
		}
		return v
	}
	value = walk(value)
	if !changed {
		return raw, false, nil
	}
	out, err := json.Marshal(value)
	return string(out), true, err
}

// value is one value of column c (text, a JSON's text, an array's elements as text, or bytea) with
// the rule applied, and whether that changed it.
func (x *copyPrivateIDs) value(c copyRepoColumn, v any) (any, bool, error) {
	one := func(s string) (string, bool, error) {
		if c.typ == "json" || c.typ == "jsonb" {
			return x.json(s)
		}
		out := x.text(s)
		return out, out != s, nil
	}
	switch v := v.(type) {
	case nil:
		return nil, false, nil
	case string:
		return one(v)
	case []byte:
		if !utf8.Valid(v) {
			return v, false, nil
		}
		out := x.text(string(v))
		return []byte(out), out != string(v), nil
	case []any:
		out := make([]*string, len(v))
		changed := false
		for i, e := range v {
			if e == nil {
				continue
			}
			s, ok := e.(string)
			if !ok {
				return nil, false, fmt.Errorf("the id rule reads no array element of type %T", e)
			}
			o, differs, err := one(s)
			if err != nil {
				return nil, false, err
			}
			out[i], changed = &o, changed || differs
		}
		return out, changed, nil
	}
	return nil, false, fmt.Errorf("the id rule reads no value of type %T", v)
}

// rewriteRows writes, in tx, each row of each table the rule rewrites (copyIDTable.rewrite) with
// its columns' words replaced (x.text), every table in one statement, so a foreign key between two
// of them is checked once both hold the new words. A row is read through a cursor and found again
// by its table and its place (tableoid, ctid), which nothing in tx moves between the read and the
// write.
func (x *copyPrivateIDs) rewriteRows(ctx context.Context, tx pgx.Tx, tables []copyIDTable, privateProjects []string) error {
	if len(x.words) == 0 {
		return nil
	}
	var updates []string
	for n, t := range tables {
		temp := fmt.Sprintf("loadtest_id_rows_%d", n)
		defs := []string{"rel oid", "tid text"}
		names := []string{"rel", "tid"}
		selects := []string{"t.tableoid", "t.ctid::text"}
		var sets []string
		for i, c := range t.columns {
			col := fmt.Sprintf("c%d", i)
			typ, read := "text", "t."+quoteIdent(c.name)+"::text"
			switch {
			case c.array:
				typ, read = "text[]", "t."+quoteIdent(c.name)+"::text[]"
			case c.typ == "bytea":
				typ, read = "bytea", "t."+quoteIdent(c.name)
			}
			defs = append(defs, col+" "+typ)
			names = append(names, col)
			selects = append(selects, read)
			target := quoteIdent(c.typ)
			if c.array {
				target += "[]"
			}
			sets = append(sets, fmt.Sprintf("%s = x.%s::%s", quoteIdent(c.name), col, target))
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf("create temp table %s (%s) on commit drop", temp, strings.Join(defs, ", "))); err != nil {
			return err
		}
		var args []any
		if t.holds {
			args = []any{privateProjects}
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf("declare loadtest_id_cursor no scroll cursor for select %s from %s t where %s",
			strings.Join(selects, ", "), quoteIdent(t.name), t.rewrite), args...); err != nil {
			return fmt.Errorf("read the rows of %s the id rule rewrites: %w", t.name, err)
		}
		changed := false
		for {
			// Each table's cursor answers columns of its own, so the fetch is sent unprepared: a
			// statement prepared for one table's columns would not fit the next's.
			rows, err := tx.Query(ctx, fmt.Sprintf("fetch forward %d from loadtest_id_cursor", copyScrubBatchRows), pgx.QueryExecModeSimpleProtocol)
			if err != nil {
				return fmt.Errorf("read the rows of %s the id rule rewrites: %w", t.name, err)
			}
			var page [][]any
			count := 0
			for rows.Next() {
				count++
				vals, err := rows.Values()
				if err != nil {
					rows.Close()
					return err
				}
				row := []any{vals[0], vals[1]}
				differs := false
				for i, c := range t.columns {
					v, rewritten, err := x.value(c, vals[i+2])
					if err != nil {
						rows.Close()
						return fmt.Errorf("%s.%s: %w", t.name, c.name, err)
					}
					differs = differs || rewritten
					row = append(row, v)
				}
				if differs {
					page = append(page, row)
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			if len(page) > 0 {
				changed = true
				if _, err := tx.CopyFrom(ctx, pgx.Identifier{temp}, names, pgx.CopyFromRows(page)); err != nil {
					return fmt.Errorf("write the rows of %s the id rule rewrites: %w", t.name, err)
				}
			}
			if count < copyScrubBatchRows {
				break
			}
		}
		if _, err := tx.Exec(ctx, "close loadtest_id_cursor"); err != nil {
			return err
		}
		if changed {
			updates = append(updates, fmt.Sprintf("u%d as (update %s t set %s from pg_temp.%s x where t.tableoid = x.rel and t.ctid = x.tid::tid returning 1)",
				len(updates), quoteIdent(t.name), strings.Join(sets, ", "), temp))
		}
	}
	if len(updates) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, "with "+strings.Join(updates, ",\n")+"\nselect 1"); err != nil {
		return fmt.Errorf("write the rewritten rows' words: %w", err)
	}
	return nil
}

// renameRecord gives the copy's record the names the rule gave the database: each private
// project's key, and each word it replaced in a status or an event type the census names. A word it
// replaced stands in no row that is not private, so a public project's status or type keeps every
// word.
func (x *copyPrivateIDs) renameRecord(rec *copyRecord) {
	for i := range rec.ProjectSpans {
		rec.ProjectSpans[i].Project = x.key(rec.ProjectSpans[i].Project)
	}
	for i, s := range rec.Census.IssuesByProjectStatus {
		rec.Census.IssuesByProjectStatus[i].Project, rec.Census.IssuesByProjectStatus[i].Status = x.key(s.Project), x.text(s.Status)
	}
	for i, e := range rec.Census.EventsByTypeHour {
		rec.Census.EventsByTypeHour[i].Type = x.text(e.Type)
	}
	for i, w := range rec.WriteTargets.Targets {
		rec.WriteTargets.Targets[i].Project, rec.WriteTargets.Targets[i].EventType = x.key(w.Project), x.text(w.EventType)
	}
	rec.PrivateProjects = x.renamedKeys(rec.PrivateProjects)
}

// pauseKeptByTriggers turns off, in tx, the triggers that keep a table's rows (each rule's KeptBy)
// and every trigger of such a kept table, its guards among them, and answers the function that
// turns each back to its own setting (pg_trigger.tgenabled). The key rename writes a kept table's
// rows with the rows they hang off, in one statement; a keeping trigger would mark the old key
// again, and a guard refuses a row that moves to another key (comment_watermarks_guard). It does
// nothing where pause is false.
func pauseKeptByTriggers(ctx context.Context, tx pgx.Tx, pause bool) (func() error, error) {
	if !pause {
		return func() error { return nil }, nil
	}
	var names, tables []string
	for table, rule := range copyRules {
		if rule.KeptBy == "" {
			continue
		}
		tables = append(tables, table)
		for name := range strings.SplitSeq(rule.KeptBy, ",") {
			names = append(names, strings.TrimSpace(name))
		}
	}
	rows, err := tx.Query(ctx, `select c.relname::text, t.tgname::text, t.tgenabled::text from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where c.relnamespace = 'public'::regnamespace and not t.tgisinternal and t.tgenabled <> 'D'
		  and (t.tgname = any($1::text[]) or c.relname = any($2::text[]))
		order by 1, 2`, names, tables)
	if err != nil {
		return nil, fmt.Errorf("read the triggers that keep rows: %w", err)
	}
	type trigger struct{ table, name, enabled string }
	var paused []trigger
	var tr trigger
	if _, err := pgx.ForEachRow(rows, []any{&tr.table, &tr.name, &tr.enabled}, func() error {
		paused = append(paused, tr)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the triggers that keep rows: %w", err)
	}
	for _, p := range paused {
		if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s disable trigger %s", quoteIdent(p.table), quoteIdent(p.name))); err != nil {
			return nil, err
		}
	}
	return func() error {
		for _, p := range paused {
			mode := map[string]string{"A": "enable always", "R": "enable replica"}[p.enabled]
			if mode == "" {
				mode = "enable"
			}
			if _, err := tx.Exec(ctx, fmt.Sprintf("alter table %s %s trigger %s", quoteIdent(p.table), mode, quoteIdent(p.name))); err != nil {
				return err
			}
		}
		return nil
	}, nil
}

// dropOldKeyRows deletes, in tx, each row of a kept table whose key column (its rule's KeyCols,
// ProjectKeyCol or IssueKeyCol) names a project key renames renamed, or one of its issues: once
// the rename has moved every row that names one to its new key, such a row is one a trigger wrote
// for the key that went away.
func dropOldKeyRows(ctx context.Context, tx pgx.Tx, renames []copyRename) error {
	if len(renames) == 0 {
		return nil
	}
	olds := make([]string, len(renames))
	for i, r := range renames {
		olds[i] = regexp.QuoteMeta(r.old)
	}
	key := "^(" + strings.Join(olds, "|") + ")(-[0-9]+)?$"
	for _, table := range slices.Sorted(maps.Keys(copyRules)) {
		rule := copyRules[table]
		if rule.Table != copyRuleReplicate && rule.Table != copyRuleGlobal {
			continue
		}
		var cols []string
		for _, col := range append(slices.Clone(rule.KeyCols), rule.ProjectKeyCol, rule.IssueKeyCol) {
			if col != "" && !slices.Contains(cols, col) {
				cols = append(cols, col)
			}
		}
		var where []string
		for _, col := range cols {
			where = append(where, fmt.Sprintf("%s::text ~ $1", quoteIdent(col)))
		}
		if len(where) == 0 {
			continue
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf("delete from %s where %s", quoteIdent(table), strings.Join(where, " or ")), key); err != nil {
			return fmt.Errorf("drop the rows of %s that name a renamed key: %w", table, err)
		}
	}
	return nil
}

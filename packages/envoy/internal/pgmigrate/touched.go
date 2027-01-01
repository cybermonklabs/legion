package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

type rowWrite int

const (
	writesRows rowWrite = iota + 1
	dropsTable
)

var touchedTablePatterns = []struct {
	pattern   *regexp.Regexp
	writes    rowWrite
	skipFirst []string
	only      bool
}{
	{pattern: regexp.MustCompile(`(?is)\bcreate\s+(?:unique\s+)?index\s+(?:concurrently\s+)?(?:(?:if\s+not\s+exists\s+)?[\w."]+\s+)?on\s+(?:only\s+)?([\w."]+)`)},
	{pattern: regexp.MustCompile(`(?is)\bdrop\s+table\s+(?:if\s+exists\s+)?([\w."]+(?:\s*,\s*[\w."]+)*)`), writes: dropsTable},
	{pattern: regexp.MustCompile(`(?is)\btruncate\s+(?:table\s+)?((?:only\s+)?[\w."]+(?:\s*,\s*(?:only\s+)?[\w."]+)*)`), skipFirst: []string{"on", "or"}},
	{pattern: regexp.MustCompile(`(?is)\bcreate\s+(?:or\s+replace\s+)?(?:constraint\s+)?trigger\s+[\w."]+.*?\bon\s+([\w."]+)`)},
	{pattern: regexp.MustCompile(`(?is)\bdrop\s+trigger\s+(?:if\s+exists\s+)?[\w."]+\s+on\s+([\w."]+)`)},
	{pattern: regexp.MustCompile(`(?is)\bupdate\s+(?:only\s+)?([\w."]+)(?:\s+(?:as\s+)?[\w"]+)?\s+set\b`), writes: writesRows},
	{pattern: regexp.MustCompile(`(?is)\bdelete\s+from\s+(?:only\s+)?([\w."]+)`), writes: writesRows},
	{pattern: regexp.MustCompile(`(?is)\binsert\s+into\s+([\w."]+)`), writes: writesRows},
	{pattern: regexp.MustCompile(`(?is)\block\s+(?:table\s+)?((?:only\s+)?[\w."]+(?:\s*,\s*(?:only\s+)?[\w."]+)*)`)},
	{pattern: regexp.MustCompile(`(?is)\breferences\s+(?:only\s+)?([\w."]+)`)},
	{pattern: regexp.MustCompile(`(?is)\b(?:create|alter|drop)\s+policy\s+(?:if\s+exists\s+)?[\w."]+\s+on\s+([\w."]+)`), only: true},
}

func alterTableTouch(sql string, tokens []sqlToken) touch {
	r := headReader{sql: sql, tokens: tokens}
	if !r.keyword("alter") || !r.keyword("table") {
		return touch{}
	}
	if r.keyword("if") && !r.keyword("exists") {
		r.at--
	}
	only := r.keyword("only")
	parenthesized := only && r.punctuation("(")
	name := readLockName(&r)
	if name == "" || parenthesized && !r.punctuation(")") {
		return touch{}
	}
	enable := only && r.keyword("enable") && r.keyword("row") &&
		r.keyword("level") && r.keyword("security") && r.at == len(tokens)
	return touch{name: name, only: enable}
}

var plainLockNamePart = regexp.MustCompile(`^[a-z_][a-z0-9_$]*$`)

func readLockName(r *headReader) string {
	var name strings.Builder
	first := true
	for r.at < len(r.tokens) {
		token := r.tokens[r.at]
		text := r.sql[token.start:token.end]
		switch token.kind {
		case sqlWord:
			text = downcaseIdentifier(text)
		case sqlQuotedIdentifier:
			if token.identifier == "" || len(text) != len(token.identifier)+strings.Count(token.identifier, `"`)+2 {
				return ""
			}
			if plainLockNamePart.MatchString(token.identifier) {
				text = token.identifier
			}
		default:
			return ""
		}
		r.at++
		if !r.punctuation(".") {
			if name.Len() == 0 {
				return text
			}
			name.WriteString(text)
			return name.String()
		}
		if !first || text != "public" {
			name.WriteString(text)
			name.WriteByte('.')
		}
		first = false
	}
	return ""
}

var touchedIndexPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?is)\bdrop\s+index\s+(?:concurrently\s+)?(?:if\s+exists\s+)?([\w."]+)`),
	regexp.MustCompile(`(?is)\balter\s+index\s+(?:if\s+exists\s+)?([\w."]+)`),
}

func TouchedTables(sql string) []string {
	_, matches := matchedTouches(sql)
	var names []string
	for _, touch := range matches {
		names = append(names, touch.name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

type touch struct {
	name   string
	writes rowWrite
	only   bool
}

func matchedTouches(sql string) (string, []touch) {
	var scrubbed strings.Builder
	out := readMigration(sql, &scrubbed, nil, false)
	code := keyedMatchText(scrubbed.String())
	for _, form := range touchedTablePatterns {
		for _, match := range matchedNames(code, form.pattern, form.skipFirst) {
			out = append(out, touch{name: match.name, writes: form.writes, only: match.only || form.only})
		}
	}
	return code.code, out
}

func indexMatches(code string) []string {
	text := keyedMatchText(code)
	var out []string
	for _, pattern := range touchedIndexPatterns {
		for _, match := range matchedNames(text, pattern, nil) {
			out = append(out, match.name)
		}
	}
	return out
}

var onlyBeforeName = regexp.MustCompile(`(?i)^only\s+`)

func matchedNames(code matchText, pattern *regexp.Regexp, skipFirst []string) []touch {
	var names []touch
	for _, match := range code.findAllSubmatch(pattern) {
		raws := strings.Split(match[1], ",")
		if len(skipFirst) != 0 && slices.Contains(skipFirst, strings.ToLower(strings.TrimSpace(raws[0]))) {
			continue
		}
		for _, raw := range raws {
			raw = strings.TrimSpace(raw)
			bare := onlyBeforeName.ReplaceAllString(raw, "")
			if name := normalizeMatchedName(bare); name != "" {
				names = append(names, touch{name: name, only: bare != raw})
			}
		}
	}
	return names
}

type matchText struct {
	code, folded string
	ascii        bool
}

func keyedMatchText(code string) matchText {
	for i := 0; i < len(code); i++ {
		if code[i] >= utf8.RuneSelf {
			return matchText{code: code}
		}
	}
	return matchText{code: code, folded: strings.ToLower(code), ascii: true}
}

type keyedPattern struct {
	anchored *regexp.Regexp
	keywords []string
}

var keyedPatterns = func() map[*regexp.Regexp]keyedPattern {
	keyed := map[*regexp.Regexp]keyedPattern{}
	patterns := slices.Clone(touchedIndexPatterns)
	for _, form := range touchedTablePatterns {
		patterns = append(patterns, form.pattern)
	}
	for _, pattern := range patterns {
		if key, ok := keyPattern(pattern); ok {
			keyed[pattern] = key
		}
	}
	return keyed
}()

func keyPattern(pattern *regexp.Regexp) (keyedPattern, bool) {
	tree, err := syntax.Parse(pattern.String(), syntax.Perl)
	if err != nil || tree.Op != syntax.OpConcat || len(tree.Sub) < 2 || tree.Sub[0].Op != syntax.OpWordBoundary {
		return keyedPattern{}, false
	}
	keywords, ok := literalWords(tree.Sub[1])
	if !ok {
		return keyedPattern{}, false
	}
	for i, keyword := range keywords {
		if keyword == "" || !isASCIIWordByte(keyword[0]) {
			return keyedPattern{}, false
		}
		keywords[i] = strings.ToLower(keyword)
	}
	return keyedPattern{anchored: regexp.MustCompile(`\A(?:` + pattern.String() + `)`), keywords: keywords}, true
}

func literalWords(tree *syntax.Regexp) ([]string, bool) {
	switch tree.Op {
	case syntax.OpEmptyMatch:
		return []string{""}, true
	case syntax.OpLiteral:
		for _, r := range tree.Rune {
			if r >= utf8.RuneSelf {
				return nil, false
			}
		}
		return []string{string(tree.Rune)}, true
	case syntax.OpAlternate:
		var words []string
		for _, sub := range tree.Sub {
			subWords, ok := literalWords(sub)
			if !ok {
				return nil, false
			}
			words = append(words, subWords...)
		}
		return words, true
	case syntax.OpConcat:
		words := []string{""}
		for _, sub := range tree.Sub {
			subWords, ok := literalWords(sub)
			if !ok {
				return nil, false
			}
			var joined []string
			for _, word := range words {
				for _, subWord := range subWords {
					joined = append(joined, word+subWord)
				}
			}
			words = joined
		}
		return words, true
	}
	return nil, false
}

func (t matchText) findAllSubmatch(pattern *regexp.Regexp) [][]string {
	keyed, ok := keyedPatterns[pattern]
	if !t.ascii || !ok {
		return pattern.FindAllStringSubmatch(t.code, -1)
	}
	var out [][]string
	next := make([]int, len(keyed.keywords))
	for i := range next {
		next[i] = t.keywordFrom(0, keyed.keywords[i])
	}
	for at := 0; at < len(t.code); {
		start := -1
		for i, keyword := range keyed.keywords {
			if next[i] >= 0 && next[i] < at {
				next[i] = t.keywordFrom(at, keyword)
			}
			if next[i] >= 0 && (start < 0 || next[i] < start) {
				start = next[i]
			}
		}
		if start < 0 {
			break
		}
		loc := keyed.anchored.FindStringSubmatchIndex(t.code[start:])
		if loc == nil {
			at = start + 1
			continue
		}
		match := make([]string, len(loc)/2)
		for i := range match {
			if loc[2*i] >= 0 {
				match[i] = t.code[start+loc[2*i] : start+loc[2*i+1]]
			}
		}
		out = append(out, match)
		at = start + loc[1]
	}
	return out
}

func (t matchText) keywordFrom(at int, keyword string) int {
	for at < len(t.folded) {
		i := strings.Index(t.folded[at:], keyword)
		if i < 0 {
			return -1
		}
		i += at
		if i == 0 || !isASCIIWordByte(t.folded[i-1]) {
			return i
		}
		at = i + 1
	}
	return -1
}

func isASCIIWordByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_'
}

func normalizeMatchedName(raw string) string {
	if !strings.ContainsRune(raw, '"') {
		return strings.TrimPrefix(downcaseIdentifier(raw), "public.")
	}
	var tokens []sqlToken
	scanSQL(raw, func(token sqlToken) error {
		tokens = append(tokens, token)
		return nil
	})
	r := headReader{sql: raw, tokens: tokens}
	name := readLockName(&r)
	if r.at != len(tokens) {
		return ""
	}
	return name
}

type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func indexTable(ctx context.Context, q Querier, index string) (string, error) {
	var table string
	err := q.QueryRow(ctx, "select indrelid::regclass::text from pg_index where indexrelid = to_regclass($1)", pgx.QueryExecModeExec, index).Scan(&table)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("resolve index %s: %w", index, err)
	}
	return strings.TrimPrefix(table, "public."), nil
}

func dropsTables(matches []touch) bool {
	return slices.ContainsFunc(matches, func(match touch) bool { return match.writes == dropsTable })
}

type foreignKey struct {
	from, to string
}

func foreignKeys(ctx context.Context, q Querier) ([]foreignKey, error) {
	rows, err := q.Query(ctx, `
		select conrelid::regclass::text, confrelid::regclass::text
		from pg_constraint where contype = 'f'
		order by 1, 2, conname`, pgx.QueryExecModeExec)
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (foreignKey, error) {
		var key foreignKey
		err := row.Scan(&key.from, &key.to)
		key.from, key.to = strings.TrimPrefix(key.from, "public."), strings.TrimPrefix(key.to, "public.")
		return key, err
	})
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	return keys, nil
}

func readMigration(sql string, code *strings.Builder, out []touch, inBody bool) []touch {
	statement := ""
	executes := false
	var alter []sqlToken
	finishAlter := func() {
		if table := alterTableTouch(sql, alter); table.name != "" {
			out = append(out, table)
		}
		alter = alter[:0]
	}
	scanSQL(sql, func(token sqlToken) error {
		text := sql[token.start:token.end]
		switch {
		case token.kind == sqlSpace || token.kind == sqlComment:
		case token.kind == sqlOther && text == ";":
			finishAlter()
		default:
			if inBody && len(alter) == 1 && !(token.kind == sqlWord && strings.EqualFold(text, "table")) {
				alter = alter[:0]
			}
			if len(alter) != 0 || (inBody || statement == "") && token.kind == sqlWord && strings.EqualFold(text, "alter") {
				alter = append(alter, token)
			}
		}
		switch {
		case token.kind == sqlComment, token.kind == sqlSpace:
			code.WriteByte(' ')
		case token.kind == sqlString, token.kind == sqlUnicodeEscape && text[2] == '\'':
			code.WriteString("''")
		case token.kind == sqlDollarString && (statement == "do" || executes):
			open := strings.IndexByte(text[1:], '$') + 2
			body := strings.TrimSuffix(text[open:], text[:open])
			code.WriteByte(' ')
			out = readMigration(body, code, out, !executes)
			code.WriteByte(' ')
		case token.kind == sqlDollarString:
			code.WriteString("''")
		default:
			switch {
			case token.kind == sqlWord && statement == "":
				statement = strings.ToLower(text)
			case text == ";":
				statement = ""
			}
			code.WriteString(text)
		}
		if token.kind != sqlSpace && token.kind != sqlComment {
			executes = inBody && token.kind == sqlWord && strings.EqualFold(text, "execute")
		}
		return nil
	})
	finishAlter()
	return out
}

type FirstLockTable struct {
	OID       uint32
	Qualified string
	Only      bool
}

func firstLockNames(ctx context.Context, q Querier, code string, matches []touch, keys []foreignKey) (map[string]bool, error) {
	names := map[string]bool{}
	record := func(name string, only bool) {
		prior, exists := names[name]
		names[name] = only && (!exists || prior)
	}
	dropped := map[string]bool{}
	for _, touch := range matches {
		if touch.writes != writesRows {
			record(touch.name, touch.only)
		}
		if touch.writes == dropsTable {
			dropped[touch.name] = true
		}
	}
	for _, index := range indexMatches(code) {
		table, err := indexTable(ctx, q, index)
		if err != nil {
			return nil, err
		}
		if table != "" {
			record(table, false)
		}
	}
	for _, key := range keys {
		if dropped[key.from] {
			record(key.to, false)
		}
	}
	return names, nil
}

func FirstLockTables(ctx context.Context, q Querier, sql string) ([]FirstLockTable, error) {
	return firstLockTables(ctx, q, sql[leadingAccessShareNowait(sql):])
}

func firstLockTables(ctx context.Context, q Querier, sql string) ([]FirstLockTable, error) {
	code, matches := matchedTouches(sql)
	var keys []foreignKey
	if dropsTables(matches) {
		var err error
		if keys, err = foreignKeys(ctx, q); err != nil {
			return nil, err
		}
	}
	onlyByName, err := firstLockNames(ctx, q, code, matches, keys)
	if err != nil {
		return nil, err
	}
	if len(onlyByName) == 0 {
		return nil, nil
	}
	names := slices.Sorted(maps.Keys(onlyByName))
	rows, err := q.Query(ctx, `
		select c.oid, n.nspname, c.relname, t.name
		from unnest($1::text[]) with ordinality as t(name, ord)
			join pg_class c on c.oid = to_regclass(t.name)
			join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p') and has_table_privilege(c.oid, 'UPDATE, DELETE, TRUNCATE')
		order by t.ord`, pgx.QueryExecModeExec, names)
	if err != nil {
		return nil, fmt.Errorf("resolve first-lock tables %s: %w", strings.Join(names, ", "), err)
	}
	tables := make([]FirstLockTable, 0, len(names))
	seen := make(map[uint32]int, len(names))
	var oid uint32
	var schema, relname, name string
	_, err = pgx.ForEachRow(rows, []any{&oid, &schema, &relname, &name}, func() error {
		only := onlyByName[name]
		if i, ok := seen[oid]; ok {
			tables[i].Only = tables[i].Only && only
		} else {
			seen[oid] = len(tables)
			tables = append(tables, FirstLockTable{OID: oid, Qualified: pgx.Identifier{schema, relname}.Sanitize(), Only: only})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("resolve first-lock tables %s: %w", strings.Join(names, ", "), err)
	}
	return tables, nil
}

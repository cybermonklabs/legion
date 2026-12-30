package store

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// KeyNamesReport is what SearchKeysByNames found in each table that stores keys.
type KeyNamesReport struct{ Tables []KeyNamesTable }

// KeyNamesTable is what SearchKeysByNames found in one table. Named counts the rows that name an item of a project, and
// Elsewhere those of them that name one of a project other than the row's own. A table with no such row proves nothing
// about its sources. Personal counts the rows that name an item of no project, which the search does not judge. Unread
// says why the table was not read to its end. Estimate is what PostgreSQL expects the table to hold, and is below 0 for a
// table that it has never counted.
type KeyNamesTable struct {
	Table                            string
	Rows, Named, Elsewhere, Personal int
	Estimate                         int
	Wrong                            []KeyNamesPlace
	Excepted                         []KeyNamesPlace
	Unread                           string
}

// KeyNamesPlace is one place in a table's rows whose names lack their project among the rows' keys: a column, or a path
// into its JSON, after the kinds that the rows state. Kind says what the names are. Rule says why the rows may lack the
// project, and is empty where nothing allows it. Keys are the primary keys of the first rows, and Lacks are the projects
// that the first of them lacks.
type KeyNamesPlace struct {
	Place, Kind, Rule string
	Rows              int
	Keys, Lacks       []string
}

// Clean says whether every table was read to its end and no row lacks the project of an item that it names.
func (r KeyNamesReport) Clean() bool {
	return !slices.ContainsFunc(r.Tables, func(table KeyNamesTable) bool { return table.Unread != "" || len(table.Wrong) != 0 })
}

// Unproven lists the tables in which no row names an item of another project, so that a clean result says nothing of them.
func (r KeyNamesReport) Unproven() []string {
	var tables []string
	for _, table := range r.Tables {
		if table.Elsewhere == 0 {
			tables = append(tables, table.Table)
		}
	}
	return tables
}

// SearchKeysByNames looks for rows whose keys lack the project of an item that the row names itself, in a column, in its
// text or in its JSON. It asks no list of sources: which tables and columns there are comes from the catalog, and which
// project an item has comes from the item's own row. RowSecurityClasses says only which columns of a table are its keys. So
// it finds a source that both the stamps and the count of wrong keys leave out.
//
// It reads each table by its primary key in pages of at most page rows. A page that the server cancels, as a read replica
// does, is read again in halves. A row that seems wrong counts only if it is still wrong when it is read again by itself.
// It writes nothing.
func (s *Store) SearchKeysByNames(ctx context.Context, page int, tables ...string) (KeyNamesReport, error) {
	catalog, err := readKeyNamesCatalog(ctx, s.Pool)
	if err != nil {
		return KeyNamesReport{}, err
	}
	names, err := readItemNames(ctx, s.Pool, catalog, page)
	if err != nil {
		return KeyNamesReport{}, err
	}
	var report KeyNamesReport
	seemWrong := map[string][][]string{}
	for _, table := range slices.Sorted(maps.Keys(catalog)) {
		if !catalog[table].keyed() || len(tables) != 0 && !slices.Contains(tables, table) {
			continue
		}
		found, suspects, err := searchTableByNames(ctx, s.Pool, catalog[table], names, page)
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
		if err != nil {
			found.Unread = err.Error()
		}
		report.Tables = append(report.Tables, found)
		if len(suspects) != 0 {
			seemWrong[table] = suspects
		}
	}
	if len(seemWrong) == 0 {
		return report, nil
	}
	if names, err = readItemNames(ctx, s.Pool, catalog, page); err != nil {
		return report, err
	}
	for index := range report.Tables {
		found := &report.Tables[index]
		if err := readSuspectsAgain(ctx, s.Pool, catalog[found.Table], names, seemWrong[found.Table], found); err != nil {
			found.Unread = strings.TrimPrefix(found.Unread+"; "+err.Error(), "; ")
		}
	}
	return report, ctx.Err()
}

type namesTable struct {
	name           string
	estimate       int
	columns, types []string
	primary        []string
	home           string
	keys           []string
}

func (t namesTable) keyed() bool {
	return t.home != "" || slices.Contains(t.keys, "target_project_keys") || slices.Contains(t.keys, "target_project_key")
}

func (t namesTable) has(column string) bool { return slices.Contains(t.columns, column) }

func (t namesTable) typeOf(column string) string {
	if column == "ctid" {
		return "tid"
	}
	return t.types[slices.Index(t.columns, column)]
}

const keyNamesCatalogSQL = `
	select c.relname::text, c.reltuples::bigint, array_agg(a.attname::text order by a.attnum), array_agg(format_type(a.atttypid, null) order by a.attnum),
		coalesce((select array_agg(k.attname::text order by array_position(i.indkey::int2[], k.attnum))
			from (select i.* from pg_index i where i.indrelid = c.oid and i.indisvalid and i.indisunique and i.indpred is null and i.indexprs is null
				and not exists (select from pg_attribute n where n.attrelid = c.oid and n.attnum = any(i.indkey) and not n.attnotnull)
				order by not i.indisprimary, i.indnatts, i.indexrelid limit 1) i
			join pg_attribute k on k.attrelid = i.indrelid and k.attnum = any(i.indkey)), '{}')
	from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
	where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and not c.relispartition
	group by c.oid, c.relname, c.reltuples`

func readKeyNamesCatalog(ctx context.Context, q Queryer) (map[string]namesTable, error) {
	rows, err := q.Query(ctx, keyNamesCatalogSQL)
	if err != nil {
		return nil, fmt.Errorf("read the catalog: %w", err)
	}
	catalog := map[string]namesTable{}
	var table namesTable
	_, err = pgx.ForEachRow(rows, []any{&table.name, &table.estimate, &table.columns, &table.types, &table.primary}, func() error {
		held := namesTable{name: table.name, estimate: table.estimate, columns: slices.Clone(table.columns), types: slices.Clone(table.types), primary: slices.Clone(table.primary)}
		if class, listed := RowSecurityClasses[held.name]; listed && (class.installed() || class.TargetOnly) {
			for _, column := range rowSecurityStoredColumns(RowSecurityClasses, held.name) {
				if held.has(column.Name) {
					held.keys = append(held.keys, column.Name)
				}
			}
			if home := cmp.Or(class.Key, "project_key"); slices.Contains(held.keys, home) {
				held.home = home
			}
		}
		catalog[held.name] = held
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the catalog: %w", err)
	}
	return catalog, nil
}

type projectSet int32

// itemNames holds the project of every item that a row can name. A set of no project stands for an item that belongs to
// persons alone. Where items of several tables have one id, ids holds the first and shared the others, and a name means any
// one of them.
type itemNames struct {
	projects      map[string]projectSet
	issues        map[string]projectSet
	sessions      map[string]projectSet
	ids           map[[16]byte]projectSet
	shared        map[[16]byte][]projectSet
	agentFiles    map[[16]byte]bool
	pullRequests  map[string]projectSet
	sets          [][]string
	numbersOfSets map[string]projectSet
}

func (n *itemNames) set(projects ...string) projectSet {
	projects = slices.Compact(slices.Sorted(slices.Values(slices.DeleteFunc(projects, func(project string) bool {
		return project == "" || project == NobodyTarget || project == EveryProjectTarget
	}))))
	text := strings.Join(projects, "\x00")
	if number, known := n.numbersOfSets[text]; known {
		return number
	}
	number := projectSet(len(n.sets))
	n.sets, n.numbersOfSets[text] = append(n.sets, projects), number
	return number
}

func readItemNames(ctx context.Context, q Queryer, catalog map[string]namesTable, page int) (*itemNames, error) {
	names := &itemNames{projects: map[string]projectSet{}, issues: map[string]projectSet{}, sessions: map[string]projectSet{},
		ids: map[[16]byte]projectSet{}, shared: map[[16]byte][]projectSet{}, agentFiles: map[[16]byte]bool{}, pullRequests: map[string]projectSet{}, numbersOfSets: map[string]projectSet{}}
	addID := func(id, project string) {
		if key, ok := parseUUID(id); ok {
			set := names.set(project)
			if held, twice := names.ids[key]; !twice {
				names.ids[key] = set
			} else if held != set && !slices.Contains(names.shared[key], set) {
				names.shared[key] = append(names.shared[key], set)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		table := catalog[name]
		if len(table.primary) != 1 {
			continue
		}
		key := table.primary[0]
		var add func(name, project string)
		project, agentFile := "''", "false"
		switch {
		case name == "projects":
			project, add = "t."+quoted(key), func(name, project string) { names.projects[name] = names.set(project) }
		case name == "issues":
			project, add = "t.project_key", func(name, project string) { names.issues[name] = names.set(project) }
		case name == "agent_sessions":
			add = func(name, project string) {
				names.sessions[name] = names.set(project)
				addID(name, project)
			}
		case table.home != "" && table.typeOf(key) == "uuid":
			add = addID
			if name == "artifacts" {
				agentFile = "t.project_key is null"
			}
		default:
			continue
		}
		if table.home != "" && project == "''" {
			project = "coalesce(t." + quoted(table.home) + ", '')"
		}
		if err := readPages(ctx, q, table, project+", '{}'::text[], "+agentFile+", null::text", page*4, func(row namesRow) {
			add(row.key[0], row.home)
			if id, ok := parseUUID(row.key[0]); ok && row.closed {
				names.agentFiles[id] = true
			}
		}); err != nil {
			return nil, fmt.Errorf("read the items of %s: %w", name, err)
		}
	}
	if _, stored := catalog["pull_request_items"]; !stored {
		return names, nil
	}
	table := catalog["pull_request_items"]
	return names, readPages(ctx, q, table, `'', array(select i.project_key from public.issues i where i.key = any(t.item_claim_issue_keys)), false, null::text`, page, func(row namesRow) {
		names.pullRequests[pullRequestName(row.key[0], row.key[1])] = names.set(row.targets...)
	})
}

func pullRequestName(repository, number string) string {
	return strings.TrimSuffix(strings.ToLower(repository), ".git") + "#" + number
}

func parseUUID(text string) (id [16]byte, ok bool) {
	if len(text) != 36 || text[8] != '-' || text[13] != '-' || text[18] != '-' || text[23] != '-' {
		return id, false
	}
	n, err := hex.Decode(id[:], []byte(strings.ReplaceAll(text, "-", "")))
	return id, err == nil && n == len(id)
}

type namesRow struct {
	key     []string
	home    string
	targets []string
	closed  bool
	json    []byte
}

func (r namesRow) has(project string) bool {
	return project == r.home || slices.Contains(r.targets, project)
}

// smallestPage is the fewest rows that a page is halved to before its error counts.
const smallestPage = 16

const pageTimeout = 25 * time.Second

func readPages(ctx context.Context, q Queryer, table namesTable, selected string, page int, each func(namesRow)) error {
	if len(table.primary) == 0 {
		table.primary = []string{"ctid"}
	}
	key, ordered, bound := make([]string, len(table.primary)), make([]string, len(table.primary)), make([]string, len(table.primary))
	for index, column := range table.primary {
		ordered[index] = "t." + quoted(column)
		key[index] = ordered[index] + "::text"
		bound[index] = fmt.Sprintf("($1::text[])[%d]::%s", index+1, table.typeOf(column))
	}
	statement := `select array[` + strings.Join(key, ", ") + `], ` + selected + ` from public.` + quoted(table.name) + ` t
		where $1::text[] is null or (` + strings.Join(ordered, ", ") + `) > (` + strings.Join(bound, ", ") + `) order by ` + strings.Join(ordered, ", ") + ` limit $2`
	var after []string
	for size := page; ; {
		read, err := readPage(ctx, q, statement, after, size)
		switch {
		case err != nil && pageWasCancelled(err) && ctx.Err() == nil && size > smallestPage:
			size = max(smallestPage, size/2)
			continue
		case err != nil:
			return err
		}
		for _, row := range read {
			each(row)
		}
		if len(read) < size {
			return nil
		}
		after = read[len(read)-1].key
		size = min(page, size*2)
	}
}

func readPage(ctx context.Context, q Queryer, statement string, after []string, size int) ([]namesRow, error) {
	limited, stop := context.WithTimeout(ctx, pageTimeout)
	defer stop()
	rows, err := q.Query(limited, statement, after, size)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (read namesRow, err error) {
		return read, row.Scan(&read.key, &read.home, &read.targets, &read.closed, &read.json)
	})
}

// pageWasCancelled says whether err ended a page for the time it took or for its place on a read replica.
func pageWasCancelled(err error) bool {
	var refused *pgconn.PgError
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &refused) &&
		(refused.Code == pgerrcode.QueryCanceled || refused.Code == pgerrcode.SerializationFailure || refused.Code == pgerrcode.DeadlockDetected)
}

func (t namesTable) judged() string {
	home, targets, closed := "''", "'{}'::text[]", []string{"false"}
	if t.home != "" {
		home = "coalesce(t." + quoted(t.home) + ", '')"
	}
	if slices.Contains(t.keys, "target_project_keys") {
		targets = "coalesce(t.target_project_keys, '{}')"
	}
	if slices.Contains(t.keys, "target_project_key") {
		targets += " || array_remove(array[t.target_project_key], null)"
	}
	if slices.Contains(t.keys, "source_rule_required") {
		closed = append(closed, "t.source_rule_required")
	}
	var left []string
	for _, column := range t.columns {
		if kind := t.typeOf(column); slices.Contains(t.keys, column) || kind == "bytea" || kind == "tsvector" || strings.HasPrefix(kind, "vector") || strings.HasPrefix(kind, "halfvec") {
			left = append(left, "'"+strings.ReplaceAll(column, "'", "''")+"'")
		}
	}
	return home + ", " + targets + ", coalesce(" + strings.Join(closed, " or ") + ", false), (to_jsonb(t) - array[" + strings.Join(left, ", ") + "]::text[])::text"
}

// searchTableByNames reads a whole table. It answers what the exceptions allow, and the keys of the rows that seem wrong.
func searchTableByNames(ctx context.Context, q Queryer, table namesTable, names *itemNames, page int) (KeyNamesTable, [][]string, error) {
	report := KeyNamesTable{Table: table.name, Estimate: table.estimate}
	excepted := namesPlaces{}
	var suspects [][]string
	var broken error
	err := readPages(ctx, q, table, table.judged(), page, func(row namesRow) {
		report.Rows++
		found, err := itemsNamedIn(row.json, names)
		if err != nil {
			broken = errors.Join(broken, fmt.Errorf("row %s: %w", strings.Join(row.key, " "), err))
			return
		}
		named, elsewhere, personal := false, false, false
		for _, name := range found {
			projects := names.sets[name.projects]
			personal = personal || len(projects) == 0
			named = named || len(projects) != 0
			elsewhere = elsewhere || slices.ContainsFunc(projects, func(project string) bool { return project != row.home })
		}
		for counted, holds := range map[*int]bool{&report.Named: named, &report.Elsewhere: elsewhere, &report.Personal: personal} {
			if holds {
				*counted++
			}
		}
		wrong := excepted.add(table.name, row, lackingNames(row, found, names), names, true)
		if wrong {
			suspects = append(suspects, row.key)
		}
	})
	report.Excepted = excepted.sorted()
	return report, suspects, errors.Join(err, broken)
}

// readSuspectsAgain counts the suspects that are still wrong now.
func readSuspectsAgain(ctx context.Context, q Queryer, table namesTable, names *itemNames, suspects [][]string, report *KeyNamesTable) error {
	wrong := namesPlaces{}
	for _, key := range suspects {
		row, err := readRow(ctx, q, table, key)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		found, err := itemsNamedIn(row.json, names)
		if err != nil {
			return err
		}
		wrong.add(table.name, row, lackingNames(row, found, names), names, false)
	}
	report.Wrong = wrong.sorted()
	return nil
}

func readRow(ctx context.Context, q Queryer, table namesTable, key []string) (row namesRow, err error) {
	if len(table.primary) == 0 {
		table.primary = []string{"ctid"}
	}
	matches := make([]string, len(table.primary))
	for index, column := range table.primary {
		matches[index] = fmt.Sprintf("t.%s = ($1::text[])[%d]::%s", quoted(column), index+1, table.typeOf(column))
	}
	for attempt := range 5 {
		row = namesRow{key: key}
		err = q.QueryRow(ctx, "select "+table.judged()+" from public."+quoted(table.name)+" t where "+strings.Join(matches, " and "), key).
			Scan(&row.home, &row.targets, &row.closed, &row.json)
		if err == nil || !pageWasCancelled(err) || ctx.Err() != nil {
			return row, err
		}
		time.Sleep(time.Duration(attempt) * time.Second)
	}
	return row, err
}

type namesPlaces map[[2]string]*KeyNamesPlace

// add counts row at each place whose names lack their project, among the excepted places alone or among the others alone,
// and says whether any place is not excepted.
func (p namesPlaces) add(table string, row namesRow, lacking []foundName, names *itemNames, excepted bool) (wrong bool) {
	counted := map[[2]string]bool{}
	for _, name := range lacking {
		at := [2]string{name.place, name.kind}
		rule := keyNamesRule(table, name.place, name.kind)
		wrong = wrong || rule == ""
		if counted[at] || (rule != "") != excepted {
			continue
		}
		counted[at] = true
		if p[at] == nil {
			p[at] = &KeyNamesPlace{Place: name.place, Kind: name.kind, Rule: rule, Lacks: slices.DeleteFunc(slices.Clone(names.sets[name.projects]), row.has)}
		}
		p[at].Rows++
		if len(p[at].Keys) < 5 {
			p[at].Keys = append(p[at].Keys, strings.Join(row.key, " "))
		}
	}
	return wrong
}

func (p namesPlaces) sorted() []KeyNamesPlace {
	var places []KeyNamesPlace
	for _, place := range p {
		places = append(places, *place)
	}
	slices.SortFunc(places, func(a, b KeyNamesPlace) int {
		return cmp.Or(cmp.Compare(a.Place, b.Place), cmp.Compare(a.Kind, b.Kind))
	})
	return places
}

func lackingNames(row namesRow, found []foundName, names *itemNames) []foundName {
	if row.closed || row.home == NobodyTarget || slices.Contains(row.targets, NobodyTarget) || slices.Contains(row.targets, EveryProjectTarget) {
		return nil
	}
	lacks := func(projects projectSet) bool {
		return slices.ContainsFunc(names.sets[projects], func(project string) bool { return !row.has(project) })
	}
	var lacking []foundName
	for _, name := range found {
		if lacks(name.projects) && !slices.ContainsFunc(name.others, func(projects projectSet) bool { return !lacks(projects) }) {
			lacking = append(lacking, name)
		}
	}
	return lacking
}

type nameAt struct {
	place, kind string
	projects    projectSet
}

type foundName struct {
	nameAt
	others []projectSet
}

var (
	idInText          = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	issueInText       = regexp.MustCompile(`\b[A-Z][A-Z0-9_]*-[0-9]+\b`)
	pullRequestInText = regexp.MustCompile(`(?i)github\.com/([\w.-]+/[\w.-]+)/(?:pull|issues)/([0-9]+)`)
	repositoryName    = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)
)

// kindColumns are the columns whose value says what another column of the row holds.
var kindColumns = []string{"type", "kind", "from_kind", "to_kind"}

func isActor(value map[string]any) bool {
	kind, _ := value["kind"].(string)
	_, named := value["id"].(string)
	return named && (kind == "user" || kind == "session" || kind == "system")
}

// itemsNamedIn finds each name of an item in a row's JSON: an id, an issue's key, a session, a project's key that stands alone,
// and a pull request by its address or by a repository beside a number.
func itemsNamedIn(row []byte, names *itemNames) ([]foundName, error) {
	decoder := json.NewDecoder(bytes.NewReader(row))
	decoder.UseNumber()
	var values map[string]any
	if err := decoder.Decode(&values); err != nil {
		return nil, err
	}
	var kinds []string
	for _, column := range kindColumns {
		if kind, ok := values[column].(string); ok {
			kinds = append(kinds, column+"="+kind)
		}
	}
	prefix := ""
	if len(kinds) != 0 {
		prefix = "[" + strings.Join(kinds, " ") + "]."
	}
	var found []foundName
	seen := map[nameAt]bool{}
	inActor := false
	add := func(place, kind string, projects projectSet, others ...projectSet) {
		if inActor {
			kind = "actor"
		}
		if at := (nameAt{prefix + place, kind, projects}); len(others) != 0 || !seen[at] {
			seen[at] = true
			found = append(found, foundName{at, others})
		}
	}
	text := func(place, value string) {
		if projects, known := names.projects[value]; known {
			add(place, "project", projects)
		}
		if projects, known := names.sessions[value]; known {
			add(place, "session", projects)
		}
		for _, id := range idInText.FindAllString(value, -1) {
			if key, ok := parseUUID(id); ok {
				if projects, known := names.ids[key]; known {
					kind := "id"
					if names.agentFiles[key] {
						kind = "agent file"
					}
					add(place, kind, projects, names.shared[key]...)
				}
			}
		}
		for _, key := range issueInText.FindAllString(value, -1) {
			if projects, known := names.issues[key]; known {
				add(place, "issue", projects)
			}
		}
		for _, address := range pullRequestInText.FindAllStringSubmatch(value, -1) {
			if projects, known := names.pullRequests[pullRequestName(address[1], address[2])]; known {
				add(place, "pull request", projects)
			}
		}
	}
	var walk func(place string, value any)
	walk = func(place string, value any) {
		switch value := value.(type) {
		case string:
			text(place, value)
		case []any:
			for _, one := range value {
				walk(place+"[]", one)
			}
		case map[string]any:
			if isActor(value) && !inActor {
				inActor = true
				defer func() { inActor = false }()
			}
			var repositories, numbers []string
			for _, name := range slices.Sorted(maps.Keys(value)) {
				at := name
				if place != "" {
					text(place+".{}", name)
					at = place + "." + name
				}
				switch one := value[name].(type) {
				case json.Number:
					if _, err := strconv.Atoi(one.String()); err == nil {
						numbers = append(numbers, name)
					}
				case string:
					if repositoryName.MatchString(one) {
						repositories = append(repositories, name)
					}
				}
				walk(at, value[name])
			}
			for _, repository := range repositories {
				for _, number := range numbers {
					if projects, known := names.pullRequests[pullRequestName(value[repository].(string), value[number].(json.Number).String())]; known {
						add(strings.TrimPrefix(place+"."+repository+"#"+number, "."), "pull request", projects)
					}
				}
			}
		}
	}
	walk("", values)
	return found, nil
}

func quoted(name string) string { return pgx.Identifier{name}.Sanitize() }

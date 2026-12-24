package api

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	r3StrippedSwitch   = "DISPATCH_R3_STRIPPED_SPEC_VECTORS"
	r3StoredRankSwitch = "DISPATCH_R3_RANK_ON_STORED_VECTORS"
)

const r3Project = "RULE"

var r3Reader = model.Actor{Kind: "user", ID: "alice"}

var r3KeywordTables = []string{"search_text_versions", "search_text_versions_fill", "search_text_versions_spec"}

type r3Issue struct {
	title, retitle    string
	retitledBefore    int
	versions          int
	halved, differing int
	spec              func(version int) string
}

func r3Paragraphs(paragraphs ...string) string {
	return strings.Join(slices.DeleteFunc(paragraphs, func(p string) bool { return p == "" }), "\n\n") + "\n"
}

func r3When(held bool, paragraph string) string {
	if held {
		return paragraph
	}
	return ""
}

var r3Issues = []r3Issue{
	{title: "Wombat census of the eastern ridge", retitle: "Wombat census of the eastern ridge, counted twice", retitledBefore: 3, versions: 7,
		spec: func(v int) string {
			return r3Paragraphs(
				"Survey teams walk the ridge at dawn and count each wombat burrow.",
				fmt.Sprintf("The census tally of round %d is kept on the shared sheet.", v),
				r3When(v >= 3, "The quick brown fox was seen near the second burrow."),
				r3When(v <= 4, "Mark every collapsed burrow in chalk."),
				r3When(v >= 6, "Over the lazy dog's objections, the team counts again."))
		}},
	{title: "Map the gum trees along the creek", versions: 7, halved: 2,
		spec: func(v int) string {
			return r3Paragraphs(
				r3When(v == 1, "The eucalyptus stands line the north bank."),
				"Each tree gets a numbered tag.",
				r3When(v >= 3, "The survey crew logs each girth and height."),
				r3When(v >= 4, "Walkers with a lazy dog keep to the path."),
				r3When(v >= 5, "A kookaburra nests in tree fourteen."),
				r3When(v >= 6, "The red fox den sits under tree nine."))
		}},
	{title: "Inspect the lazy dog kennels", versions: 6, differing: 3,
		spec: func(v int) string {
			return r3Paragraphs(
				"The quick brown fox jumps over the lazy dog.",
				"Each kennel is checked for drafts.",
				r3When(v == 2 || v == 3, "Kennel four needs a new latch."),
				r3When(v >= 3, "The census of the dogs is due in spring."),
				r3When(v >= 4, "The latch of kennel four was fixed."),
				r3When(v >= 5, "A red fox was seen near kennel two."),
				r3When(v >= 6, "The lazy dog sleeps through every inspection."))
		}},
	{title: "Rewrite the link checker", versions: 6,
		spec: func(v int) string {
			return r3Paragraphs(
				"The checker keeps example.com/it's and x.org/o'neil''s as written.",
				r3When(v <= 3, "O'Brien wrote the first parser."),
				r3When(v >= 2, `It follows http://example.com/a'b''c and example.com/a\b'c without escaping them.`),
				r3When(v >= 3, "Reports go to user@example.com, and the service answers at dispatch.example.com."),
				r3When(v >= 4, "Track it under INFRA-7359 with the fox-cat fixtures."),
				r3When(v >= 5, "Café naïve spellings stay as written, and version 3.14 v2.0 parses them."),
				r3When(v >= 6, "Don't stop at the first a-b c token."))
		}},
	{title: "Keys rotate before the signing audit", versions: 6,
		spec: func(v int) string {
			paragraphs := []string{"Each region's audit confirms that the signing keys rotate on time."}
			for region := 2; region <= v; region++ {
				paragraphs = append(paragraphs, fmt.Sprintf("Region %d rotated its keys in week %d.", region, region+3))
			}
			return r3Paragraphs(paragraphs...)
		}},
	{title: "Marsupial tracking collars", versions: 6,
		spec: func(v int) string {
			return r3Paragraphs(
				"Fit each quokka with a light collar.",
				r3When(v <= 2, "The quick brown fox avoids the traps."),
				r3When(v >= 2, "The wombat census team shares the receivers."),
				r3When(v >= 3, "A red fox chewed the third collar."),
				r3When(v >= 4, "Patrols with a lazy dog scare the quokka off."),
				r3When(v >= 5, "The quick brown fox came back for the bait."))
		}},
}

var r3ShapeQueries = []string{
	`wombat`,
	`wombat census`,
	`wombat or census`,
	`-wombat`,
	`"wombat census"`,
	`"over the lazy dog"`,
	`-"quick brown"`,
	`fox -"quick brown"`,
	`fox or -"quick brown"`,
	`--"quick brown"`,
	`o'brien`,
	`fox-cat`,
	`INFRA-7359`,
	`dispatch.example.com`,
	`the of and`,
	`-wombat -census`,
	`"quick brown" "lazy dog"`,
	`example.com/it's`,
	`x.org/o'neil''s`,
	`http://example.com/a'b''c`,
	`example.com/a\b'c`,
	`don't stop`,
	`café naïve`,
	`3.14 v2.0`,
	`a:b c:*`,
	`(wombat census)`,
	`"a-b c"`,
	`user@example.com`,
	`"quick brown" or "lazy dog" -"red fox"`,
}

var r3ExtraQueries = []string{
	"marsupial",
	"eucalyptus",
	"kookaburra",
	"marsupial quokka",
	`"signing keys"`,
	`"ridge survey"`,
	"dingo",
	"platypus",
	"quokka",
}

var r3RouteQueries = []string{"wombat", `"ridge survey"`, `"signing keys"`, "eucalyptus", "dingo", "quokka"}

func r3Queries() []string {
	return slices.Concat(r3ShapeQueries, r3ExtraQueries)
}

type r3World struct {
	searchAtCutWorld
	deps                          Deps
	keys, specs                   []string
	firstComments, messages, asks []string
}

func newR3World(t *testing.T) *r3World {
	t.Helper()
	database := storetest.Open(t)
	database.TextVersionsReachMargin = asOfReachMargin
	handler, _, deps, served := newRegisteredTestServer(t, testServerOptions{store: database})
	count := len(r3Issues)
	return &r3World{searchAtCutWorld: searchAtCutWorld{handler: handler, database: database, served: served}, deps: deps,
		keys: make([]string, count), specs: make([]string, count), firstComments: make([]string, count),
		messages: make([]string, count), asks: make([]string, count)}
}

const (
	r3Rounds = 7
	r3Half   = 4
)

type r3Database struct {
	name  string
	world *searchAtCutWorld
}

type r3Cut struct {
	cut   asof.Cut
	event int64
}

type r3Query struct {
	text       string
	sent       bool
	ranksFirst bool
	arguments  []any
}

type r3AtCut struct {
	refused error
	answers []*statementAnswer
}

func r3CountSent(queries []r3Query) int {
	sent := 0
	for _, query := range queries {
		if query.sent {
			sent++
		}
	}
	return sent
}

func r3Cuts(t *testing.T, database *store.Store) []r3Cut {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select created_at, max(id) from events group by created_at order by created_at`)
	if err != nil {
		t.Fatalf("read the events' times: %v", err)
	}
	cuts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (r3Cut, error) {
		var at time.Time
		var cut r3Cut
		err := row.Scan(&at, &cut.event)
		cut.cut = asof.CutAt(at)
		return cut, err
	})
	if err != nil || len(cuts) == 0 {
		t.Fatalf("read the events' times: %v, %d cuts", err, len(cuts))
	}
	return cuts
}

func requireR3Specials(t *testing.T, w *r3World, b *store.Store) {
	t.Helper()
	for n, issue := range r3Issues {
		for _, version := range []int{issue.halved, issue.differing} {
			if version == 0 {
				continue
			}
			var marks []string
			if err := b.Pool.QueryRow(t.Context(), `
				select coalesce(array_agg(coalesce(s.spec_vector, 'none') order by v.event_seq), '{}')
				  from public.search_text_versions v
				  left join public.search_text_versions_spec s on s.id = v.id and s.event_seq = v.event_seq
				 where v.kind = 'issue' and v.id = $1 and v.spec_artifact_id = $2::uuid and v.spec_version = $3`,
				w.keys[n], w.specs[n], version).Scan(&marks); err != nil {
				t.Fatalf("read the marks of %s's spec version %d: %v", w.keys[n], version, err)
			}
			if len(marks) == 0 || slices.ContainsFunc(marks, func(mark string) bool { return mark != "row" }) {
				t.Fatalf("%s's rows of spec version %d, which the sweep must keep whole, are marked %v on B; want 'row'", w.keys[n], version, marks)
			}
		}
	}
}

func r3Strip(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		with stripped as (
		  update public.search_text_versions v set search = strip(v.search)
		    from public.search_text_versions_spec s
		   where s.spec_vector = 'version' and v.kind = 'issue' and v.id = s.id and v.event_seq = s.event_seq
		  returning v.id, v.event_seq)
		update public.search_text_versions_spec s set spec_vector = 'row', spec_vector_bytes = null
		  from stripped x where s.id = x.id and s.event_seq = x.event_seq`); err != nil {
		t.Fatalf("narrow the replaced spec versions with no copy of their positions (%s): %v", r3StrippedSwitch, err)
	}
}

func r3Served(t *testing.T, database *store.Store) *searchAtCutWorld {
	t.Helper()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database})
	return &searchAtCutWorld{handler: handler, database: database, served: served}
}

func r3ReadQueries(t *testing.T, w *r3World) []r3Query {
	t.Helper()
	ctx := t.Context()
	var queries []r3Query
	for _, text := range r3Queries() {
		reading := readSearchQuery(text)
		parameters := searchParameters{text: text, limit: searchDefaultLimit, keywordsOnly: true, reading: &reading, who: r3Reader, viewer: everyProjectViewer}
		keys, err := w.served.searchOwnIssueKeys(ctx, text, parameters.numberScope())
		if err != nil {
			t.Fatalf("resolve the keys %q names: %v", text, err)
		}
		parameters.ownKeys = keys
		query := r3Query{text: text, sent: true}
		if len(keys) == 0 {
			var nodes int
			var lexemes bool
			if err := w.database.Pool.QueryRow(ctx,
				"select numnode(websearch_to_tsquery('english', "+searchWebsearchText+")), exists (select from unnest($2::text[]) w where numnode(plainto_tsquery('english', w)) > 0)",
				text, parameters.queryReading().words).Scan(&nodes, &lexemes); err != nil {
				t.Fatalf("read the nodes of %q: %v", text, err)
			}
			parameters.stopWordsOnly = !lexemes
			query.sent = nodes > 0
		}
		query.ranksFirst, query.arguments = parameters.ranksFirstAtACut(), searchQueryArguments(t.Context(), parameters)
		queries = append(queries, query)
	}
	return queries
}

func r3AnswersOn(ctx context.Context, database *store.Store, cuts []r3Cut, queries []r3Query, storedRank bool) ([]r3AtCut, error) {
	answered := make([]r3AtCut, len(cuts))
	for index, at := range cuts {
		versions, err := database.TextVersionsAt(ctx, at.cut.Time())
		if err != nil {
			answered[index].refused = err
			continue
		}
		bound := map[bool]string{}
		for _, ranksFirst := range []bool{true, false} {
			statement := searchAsOfQuery(versions, ranksFirst, 0)
			if storedRank {
				if statement, err = r3RankOnStored(statement); err != nil {
					return nil, err
				}
			}
			if bound[ranksFirst], err = asof.Bind(statement, at.cut); err != nil {
				return nil, fmt.Errorf("bind the statement at the cut %s: %w", at.cut, err)
			}
		}
		answers, err := r3AnswersAt(ctx, database, bound, queries)
		if err != nil {
			return nil, fmt.Errorf("at the cut %s, of event %d: %w", at.cut, at.event, err)
		}
		answered[index].answers = answers
	}
	return answered, nil
}

var r3Statements = map[bool]string{true: "r3_ranking_first", false: "r3_reading_whole"}

func r3AnswersAt(ctx context.Context, database *store.Store, bound map[bool]string, queries []r3Query) ([]*statementAnswer, error) {
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, fmt.Errorf("begin the statements' transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	for _, setting := range append(searchScanSettings(searchKeywordScan, searchStatementBound), searchGenericPlanSetting) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return nil, fmt.Errorf("%s: %w", setting, err)
		}
	}
	for ranksFirst, statement := range bound {
		if _, err := tx.Prepare(ctx, r3Statements[ranksFirst], statement); err != nil {
			return nil, fmt.Errorf("prepare the statement %s: %w", r3Statements[ranksFirst], err)
		}
		defer func() { _ = tx.Conn().Deallocate(context.WithoutCancel(ctx), r3Statements[ranksFirst]) }()
	}
	answers := make([]*statementAnswer, len(queries))
	for index, query := range queries {
		if !query.sent {
			continue
		}
		rows, err := tx.Query(ctx, r3Statements[query.ranksFirst], query.arguments...)
		if err != nil {
			return nil, fmt.Errorf("the query %q: %w", query.text, err)
		}
		answer := &statementAnswer{rows: []string{}}
		for rows.Next() {
			if err := answer.read(rows); err != nil {
				rows.Close()
				return nil, fmt.Errorf("the query %q: read a row: %w", query.text, err)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("the query %q: %w", query.text, err)
		}
		answers[index] = answer
	}
	return answers, nil
}

func r3RankOnStored(statement string) (string, error) {
	carried := "v.search from text_versions v"
	ranked := searchKeywordRank("v.search") + " as r\n"
	if strings.Count(statement, carried) != 2 || strings.Count(statement, ranked) != 2 {
		return "", fmt.Errorf("the keyword statement does not hold %q twice and %q twice, which %s rewrites (searchAsOfVersions)", carried, ranked, r3StoredRankSwitch)
	}
	statement = strings.ReplaceAll(statement, carried, "v.search, v.match_search from text_versions v")
	return strings.ReplaceAll(statement, ranked, searchKeywordRank("v.match_search")+" as r\n"), nil
}

func r3IssueVersionsAt(t *testing.T, b *store.Store, cut asof.Cut) (narrowed, latest map[string]bool) {
	t.Helper()
	rows, err := b.Pool.Query(t.Context(), `
		select v.id,
		       coalesce((select s.spec_vector = 'version' from public.search_text_versions_spec s
		                  where s.id = v.id and s.event_seq = v.event_seq), false),
		       not exists (select from public.search_text_versions l
		                    where l.kind = 'issue' and l.id = v.id and l.event_seq > v.event_seq)
		  from `+(store.TextVersions{Cut: cut.Time()}).SQL()+` v
		 where v.kind = 'issue'`)
	if err != nil {
		t.Fatalf("read B's issue versions at the cut %s: %v", cut, err)
	}
	defer rows.Close()
	narrowed, latest = map[string]bool{}, map[string]bool{}
	for rows.Next() {
		var key string
		var isNarrowed, isLatest bool
		if err := rows.Scan(&key, &isNarrowed, &isLatest); err != nil {
			t.Fatalf("read B's issue versions at the cut %s: %v", cut, err)
		}
		narrowed["issue/"+key], latest["issue/"+key] = isNarrowed, isLatest
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read B's issue versions at the cut %s: %v", cut, err)
	}
	return narrowed, latest
}

func r3RouteAnswer(t *testing.T, world *searchAtCutWorld, query string, cut asof.Cut) map[string]string {
	t.Helper()
	answer := world.searchAt(t, keywords(query), cut)
	members := map[string]string{"Dispatch-As-Of-Absent": strings.Join(answer.absent, ",")}
	for name, value := range answer.raw {
		if name == "search_id" || name == "took_ms" {
			continue
		}
		members[name] = fmt.Sprintf("%#v", value)
	}
	return members
}

type r3RestoreTools struct {
	dump, restore string
}

const r3PostgresLibraries = "/usr/lib/postgresql"

func requireR3RestoreTools(t *testing.T, database *store.Store) r3RestoreTools {
	t.Helper()
	var serverVersion string
	if err := database.Pool.QueryRow(t.Context(), `show server_version_num`).Scan(&serverVersion); err != nil {
		t.Fatalf("read the server's version: %v", err)
	}
	number, err := strconv.Atoi(serverVersion)
	if err != nil {
		t.Fatalf("the server's version %q is no number: %v", serverVersion, err)
	}
	serverMajor := number / 10000
	major := regexp.MustCompile(`\(PostgreSQL\) (\d+)`)
	version := func(path string) (string, bool) {
		output, err := exec.CommandContext(t.Context(), path, "--version").Output()
		if err != nil {
			return fmt.Sprintf("%s, none that runs (%v)", path, err), false
		}
		printed := strings.TrimSpace(string(output))
		found := major.FindStringSubmatch(printed)
		if found == nil {
			return fmt.Sprintf("%s %q", path, printed), false
		}
		toolMajor, _ := strconv.Atoi(found[1])
		return fmt.Sprintf("%s %q", path, printed), toolMajor >= serverMajor
	}
	var tried []string
	take := func(from string, tools r3RestoreTools) bool {
		dump, dumpFits := version(tools.dump)
		restore, restoreFits := version(tools.restore)
		if dumpFits && restoreFits {
			t.Logf("the restore runs %s and %s, from %s, for a server of %d (server_version_num %d)",
				dump, restore, from, serverMajor, number)
			return true
		}
		tried = append(tried, fmt.Sprintf("%s gives %s and %s", from, dump, restore))
		return false
	}

	onPath := func(tool string) string {
		if path, err := exec.LookPath(tool); err == nil {
			return path
		}
		return tool
	}
	if tools := (r3RestoreTools{dump: onPath("pg_dump"), restore: onPath("pg_restore")}); take("PATH", tools) {
		return tools
	}
	entries, err := os.ReadDir(r3PostgresLibraries)
	if err != nil {
		tried = append(tried, fmt.Sprintf("%s gives none (%v)", r3PostgresLibraries, err))
	}
	var majors []int
	for _, entry := range entries {
		if libraryMajor, err := strconv.Atoi(entry.Name()); err == nil {
			majors = append(majors, libraryMajor)
		}
	}
	slices.Sort(majors)
	slices.Reverse(majors)
	for _, libraryMajor := range majors {
		directory := filepath.Join(r3PostgresLibraries, strconv.Itoa(libraryMajor), "bin")
		tools := r3RestoreTools{dump: filepath.Join(directory, "pg_dump"), restore: filepath.Join(directory, "pg_restore")}
		if take(directory, tools) {
			return tools
		}
	}
	t.Fatalf("the restore needs a pg_dump and a pg_restore of the server's major version or later from one place, and none gives both: %s; for a server of %d (server_version_num %d)",
		strings.Join(tried, "; "), serverMajor, number)
	return r3RestoreTools{}
}

func r3Dump(t *testing.T, tools r3RestoreTools, database *store.Store, name string, excludedData ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name+".dump")
	arguments := []string{"--format=custom", "--file=" + path}
	for _, table := range excludedData {
		arguments = append(arguments, "--exclude-table-data=public."+table)
	}
	r3RunTool(t, tools.dump, database.Pool.Config().ConnString(), arguments...)
	return path
}

func r3Restore(t *testing.T, tools r3RestoreTools, dump string) string {
	t.Helper()
	target := storetest.Empty(t)
	r3RunTool(t, tools.restore, target, "--exit-on-error", "--no-owner", "--no-comments", dump)
	return target
}

func r3Open(t *testing.T, databaseURL, what string) *store.Store {
	t.Helper()
	database, err := store.Open(t.Context(), databaseURL)
	if err != nil {
		t.Fatalf("open the restored database %s: %v", what, err)
	}
	testcleanup.Add(t, database.Pool.Close)
	database.TextVersionsReachMargin = asOfReachMargin
	return database
}

func r3RunTool(t *testing.T, tool, databaseURL string, arguments ...string) {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatalf("%s: the database URL does not parse", tool)
	}
	environment := os.Environ()
	if parsed.User != nil {
		if password, set := parsed.User.Password(); set {
			environment = append(environment, "PGPASSWORD="+password)
		}
		parsed.User = url.User(parsed.User.Username())
	}
	command := exec.CommandContext(t.Context(), tool, append([]string{"--dbname=" + parsed.String()}, arguments...)...)
	command.Env = environment
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s of the database %s: %v\n%s", tool, strings.TrimPrefix(parsed.Path, "/"), err, output)
	}
}

func awaitDocumentSettled(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	testwait.Until(t, "the pending settlement of "+artifactID+" to be gone (owed at the last read)", func() (bool, bool) {
		owed := documentOwesSettlement(t, database, artifactID)
		return owed, !owed
	})
}

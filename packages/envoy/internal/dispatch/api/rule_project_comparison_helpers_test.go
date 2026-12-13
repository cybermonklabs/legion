package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type ruleProjectDefinition struct {
	identity, definition string
}

type ruleProjectBaseline struct {
	functions map[string]string
	triggers  map[string]catalogTrigger
	policies  map[string]bool
	columns   map[string][]string
	xids      map[string]map[string]bool
}

func readRuleProjectBaseline(t *testing.T) *ruleProjectBaseline {
	t.Helper()
	database := openRuleProjectBase(t)
	catalog := readRuleProjectCatalog(t, database)
	base := &ruleProjectBaseline{functions: map[string]string{}, triggers: map[string]catalogTrigger{}, policies: map[string]bool{}, columns: map[string][]string{}, xids: map[string]map[string]bool{}}
	for _, trigger := range catalog.triggers {
		base.triggers[trigger.key()] = trigger
	}
	for _, policy := range catalog.policies {
		base.policies[policy.table+"."+policy.name] = true
	}
	for table, columns := range catalog.columns {
		for column, attribute := range columns {
			if attribute.kind == "xid" || attribute.kind == "xid8" {
				if base.xids[table] == nil {
					base.xids[table] = map[string]bool{}
				}
				base.xids[table][column] = true
			}
			base.columns[table] = append(base.columns[table], column)
		}
		slices.Sort(base.columns[table])
	}
	for _, function := range ruleProjectFunctionDefinitions(t, database) {
		base.functions[function.identity] = function.definition
	}
	return base
}

func ruleProjectFunctionDefinitions(t *testing.T, database *store.Store) []ruleProjectDefinition {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select p.oid::regprocedure::text, pg_get_functiondef(p.oid)
		from pg_proc p where p.pronamespace='public'::regnamespace and p.prokind='f'
		and not exists (select from pg_depend d where d.classid='pg_proc'::regclass and d.objid=p.oid and d.deptype='e')
		order by p.oid::regprocedure::text`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var definitions []ruleProjectDefinition
	for rows.Next() {
		var definition ruleProjectDefinition
		if err := rows.Scan(&definition.identity, &definition.definition); err != nil {
			t.Fatal(err)
		}
		definitions = append(definitions, definition)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return definitions
}

func ruleProjectComparisonExec(t *testing.T, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func (base *ruleProjectBaseline) copies(t *testing.T, database *store.Store) map[string][]string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select c.relname::text, public.dispatch_rule_project_columns(c.relname)
		from pg_class c join pg_namespace n on n.oid=c.relnamespace
		where n.nspname='public' and c.relkind='r' order by c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	copies := map[string][]string{}
	for rows.Next() {
		var table string
		var columns []string
		if err := rows.Scan(&table, &columns); err != nil {
			t.Fatal(err)
		}
		if _, existed := base.columns[table]; !existed {
			continue
		}
		for _, column := range columns {
			if !slices.Contains(base.columns[table], column) {
				copies[table] = append(copies[table], column)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(copies) == 0 {
		t.Fatal("the catalog lists no added project columns")
	}
	return copies
}

func (base *ruleProjectBaseline) rows(t *testing.T, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) map[string][]json.RawMessage {
	t.Helper()
	result := map[string][]json.RawMessage{}
	for _, table := range slices.Sorted(maps.Keys(base.columns)) {
		var fields []string
		for _, column := range base.columns[table] {
			fields = append(fields, pgx.Identifier{column}.Sanitize())
		}
		rows, err := q.Query(t.Context(), "select to_jsonb(r) from (select "+strings.Join(fields, ",")+" from public."+pgx.Identifier{table}.Sanitize()+") r order by to_jsonb(r)::text")
		if err != nil {
			t.Fatalf("read base columns of %s: %v", table, err)
		}
		result[table], err = pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
		if err != nil {
			t.Fatalf("read base rows of %s: %v", table, err)
		}
	}
	return result
}

func (base *ruleProjectBaseline) empty(t *testing.T, database *store.Store) {
	t.Helper()
	before := base.rows(t, database.Pool)
	catalog := readRuleProjectCatalog(t, database)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	for table, columns := range base.copies(t, database) {
		name := "public." + pgx.Identifier{table}.Sanitize()
		ruleProjectComparisonExec(t, tx, "alter table "+name+" disable trigger user")
		var assignments []string
		for _, column := range columns {
			assignments = append(assignments, pgx.Identifier{column}.Sanitize()+"=null")
		}
		ruleProjectComparisonExec(t, tx, "update "+name+" set "+strings.Join(assignments, ","))
		for _, trigger := range catalog.triggers {
			if trigger.table == table && trigger.enabled {
				ruleProjectComparisonExec(t, tx, "alter table "+name+" enable trigger "+pgx.Identifier{trigger.name}.Sanitize())
			}
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if after := base.rows(t, database.Pool); !reflect.DeepEqual(after, before) {
		t.Fatal("emptying added columns changed a base row, queue, watermark, or existing project label")
	}
}

func (base *ruleProjectBaseline) restore(t *testing.T, database *store.Store) {
	t.Helper()
	base.restoreRules(t, database)
	base.empty(t, database)
}

func (base *ruleProjectBaseline) restoreRules(t *testing.T, database *store.Store) {
	t.Helper()
	head := readRuleProjectCatalog(t, database)
	for _, policy := range head.policies {
		if _, existed := base.columns[policy.table]; existed && !base.policies[policy.table+"."+policy.name] {
			ruleProjectComparisonExec(t, database.Pool, "drop policy "+pgx.Identifier{policy.name}.Sanitize()+" on public."+pgx.Identifier{policy.table}.Sanitize())
		}
	}
	held := map[string]bool{}
	for _, trigger := range head.triggers {
		held[trigger.key()] = true
		old, existed := base.triggers[trigger.key()]
		switch {
		case !existed:
			ruleProjectComparisonExec(t, database.Pool, "alter table public."+pgx.Identifier{trigger.table}.Sanitize()+" disable trigger "+pgx.Identifier{trigger.name}.Sanitize())
		case old.definition != trigger.definition:
			ruleProjectComparisonExec(t, database.Pool, "drop trigger "+pgx.Identifier{trigger.name}.Sanitize()+" on public."+pgx.Identifier{trigger.table}.Sanitize())
			ruleProjectComparisonExec(t, database.Pool, old.definition)
		}
	}
	for key := range base.triggers {
		if !held[key] {
			t.Fatalf("head removed base trigger %s", key)
		}
	}
	functions := map[string]string{}
	for _, function := range ruleProjectFunctionDefinitions(t, database) {
		functions[function.identity] = function.definition
	}
	for identity, definition := range base.functions {
		head, exists := functions[identity]
		if !exists {
			t.Fatalf("head removed base function %s", identity)
		}
		if head != definition {
			ruleProjectComparisonExec(t, database.Pool, definition)
		}
	}
	ruleProjectComparisonExec(t, database.Pool, `update rule_project_earlier_mark set writing=false`)
	ruleProjectComparisonExec(t, database.Pool, `update rule_project_reading set reading=false`)
	var membershipFill bool
	if err := database.Pool.QueryRow(t.Context(), `select to_regclass('public.priority_member_projects_fill') is not null`).Scan(&membershipFill); err != nil {
		t.Fatal(err)
	}
	if membershipFill {
		ruleProjectComparisonExec(t, database.Pool, `update priority_member_projects_fill set done=false`)
	}
}

var ruleProjectCorpusMetadata struct {
	sync.Mutex
	seed *driveWorld
}

const ruleProjectCorpusKey = "the real copied-project route and producer corpus"

type ruleProjectCorpus struct {
	filled  storetest.Filled
	options testServerOptions
	github  *driveGitHub
	broker  *ciphertokentest.StubBroker
	caller  *brokerCaller
	seed    *driveWorld
	first   *store.Store
}

func newRuleProjectCorpus(t *testing.T) *ruleProjectCorpus {
	t.Helper()
	c := &ruleProjectCorpus{}
	c.filled = storetest.Filled{Key: ruleProjectCorpusKey, Fill: func(ctx context.Context, target *store.Store) error {
		c.configure(t, nil)
		directory, err := os.MkdirTemp("", "rule-project-snapshot-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(directory)
		var snapshot *ruleProjectSnapshot
		func(seed *testing.T) {
			drain := testcleanup.Scope(seed)
			defer drain()
			lifetime, cancel := context.WithCancel(seed.Context())
			defer cancel()
			source := storetest.Open(seed)
			w := c.world(seed, source, lifetime)
			seedPeople(seed, source, drivePerson, rlsOwner)
			w.mintTokens(seed)
			w.seed(seed)
			w.startPersonalPair(seed)
			w.as(seed, rlsOwner, "POST", "/api/v1/issues", map[string]any{"project": driveRelatedProject, "title": "The comparison's other project", "force": true}, 201)
			ruleProjectSeedGuardRows(seed, w)
			w.as(seed, rlsOwner, "POST", "/api/v1/issues/"+w.values["issue"]+"/comments", map[string]any{
				"body": "A delivered comment for the update guards.", "mentions": []map[string]any{{"target": "session:" + driveSession}}, "delivery": "btw"}, 201)
			w.as(seed, rlsOwner, "POST", "/api/v1/artifacts/"+w.values["notes"]+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": "The second version.", "with": "The edited version."}}}, 200)
			awaitSettledDocuments(seed, source)
			w.as(seed, rlsOwner, "POST", "/api/v1/artifacts/_test/quiesce", nil, 200)
			fillCoverageCounts(seed, source)
			drainSearchItems(seed, ctx, source)
			if err := w.waitReadWork(ctx); err != nil {
				seed.Fatal(err)
			}
			seedRuleProjectRealProducers(seed, w)
			// Seed restricted RLS members only after the real role-publish outbox producers run:
			// rolePublishWithheld refuses unheld role publishes whenever any limited member exists.
			ruleProjectComparisonExec(seed, source.Pool, `delete from session_projects_filled`)
			seedRLSPeople(seed, source)
			listOnProject(seed, source, driveProject, "group", rlsGroup)
			listOnProject(seed, source, driveProject, "person", rlsListed)
			listOnProject(seed, source, driveProject, "person", drivePerson)
			snapshot = ruleProjectCapture(seed, source, target, directory)
			identities := &driveWorld{values: maps.Clone(w.values), caller: w.caller, github: w.github,
				readOnly: w.readOnly, writer: w.writer, personalReadOnly: w.personalReadOnly, personalWriter: w.personalWriter}
			cancel()
			drain()
			ruleProjectCorpusMetadata.Lock()
			ruleProjectCorpusMetadata.seed = identities
			ruleProjectCorpusMetadata.Unlock()
		}(t)
		if t.Failed() {
			return errors.New("seeding the route corpus failed")
		}
		return snapshot.restore(ctx, target)
	}}
	c.first = storetest.OpenFilled(t, c.filled)
	ruleProjectCorpusMetadata.Lock()
	c.seed = ruleProjectCorpusMetadata.seed
	ruleProjectCorpusMetadata.Unlock()
	if c.seed == nil {
		t.Fatal("the shared route corpus has no retained fixture identities")
	}
	return c
}

func (c *ruleProjectCorpus) configure(t *testing.T, seed *driveWorld) {
	t.Helper()
	if c.caller != nil {
		return
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	c.github, c.caller = &driveGitHub{}, newBrokerCaller(t)
	if seed != nil {
		c.github, c.caller = seed.github, seed.caller
	}
	c.broker = ciphertokentest.NewStubBroker(t)
	c.options = testServerOptions{testHooks: true, searchItemsWorkerRuns: true,
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))},
		githubAPIBase: c.github.serve(t), envoyURL: driveListener(t, driveSessionsJSON, map[string][]string{driveSession: {"notifications.dispatch.issue." + driveProject + "-1.>"}}),
		mergeWindowRepos: []string{driveWindowRepo}, mergeWindowQueueCaps: mergewindow.QueueCaps{driveWindowRepo: driveWindowCap},
		dashboardAssets: holdingSourceMap(driveSourceMap), brokerTokens: stubBrokerTokens(t, c.broker)}
	if seed != nil {
		answer := ciphertokentest.NarrowedAnswers(t, c.caller.jkt, driveSession, time.Now().Add(pastTheRun).Unix())["machine-login"]
		writer := answer
		writer.ProjectScope, writer.Scope = "person", ""
		c.broker.Says(seed.readOnly, answer)
		c.broker.Says(seed.writer, writer)
	}
}

func (c *ruleProjectCorpus) world(t *testing.T, database *store.Store, lifetime context.Context) *driveWorld {
	t.Helper()
	options := c.options
	tracer := &poolStatements{}
	options.store, options.tracer, options.lifetime = database, tracer, lifetime
	handler, traced, deps, served := newRegisteredTestServer(t, options)
	world := &driveWorld{raw: database, tracer: tracer, github: c.github, caller: c.caller, values: map[string]string{},
		rig: &brokerTokenRig{handler: handler, database: traced, deps: deps, served: served, broker: c.broker}}
	tracer.waitWork = world.waitReadWork
	if c.seed != nil {
		world.values = maps.Clone(c.seed.values)
		world.readOnly, world.writer = c.seed.readOnly, c.seed.writer
		world.personalReadOnly, world.personalWriter = c.seed.personalReadOnly, c.seed.personalWriter
	}
	return world
}

func (c *ruleProjectCorpus) open(t *testing.T) *driveWorld {
	t.Helper()
	c.configure(t, c.seed)
	return c.world(t, c.database(t), t.Context())
}

func (c *ruleProjectCorpus) database(t *testing.T) *store.Store {
	t.Helper()
	if c.first != nil {
		database := c.first
		c.first = nil
		return database
	}
	return storetest.OpenFilled(t, c.filled)
}

var ruleProjectHalfFilled = errors.New("the real project fill reached its middle")

func ruleProjectPreparePhase(t *testing.T, base *ruleProjectBaseline, database *store.Store, phase string) {
	t.Helper()
	// Binary restore shares xmins across tables; every mode must break that sharing alike.
	base.empty(t, database)
	switch phase {
	case "base":
		base.restoreRules(t, database)
	case "filled", "reading_off":
		ruleProjectComparisonArrival(t, database)
		storetest.CopiesActing(t, database)
		if phase == "reading_off" {
			ruleProjectComparisonArrival(t, database)
		}
	case "half_filled":
		ruleProjectComparisonArrival(t, database)
		if err := storetest.AgeRuleProjectMark(t.Context(), database); err != nil {
			t.Fatal(err)
		}
		expectedBatches := 0
		plan, err := database.RuleProjectFillPlan(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, table := range plan {
			var count int
			if err := database.Pool.QueryRow(t.Context(), "select count(*) from public."+pgx.Identifier{table.Table}.Sanitize()).Scan(&count); err != nil {
				t.Fatal(err)
			}
			expectedBatches += count/7 + 1
		}
		batches := 0
		fill := store.RuleProjectFill{Batch: 7, Poll: time.Millisecond, Step: func(ctx context.Context, step store.RuleProjectFillStep, table string) error {
			if step == store.RuleProjectFillBatched {
				batches++
				if batches >= max(1, expectedBatches/2) {
					return ruleProjectHalfFilled
				}
			}
			return nil
		}}
		if _, err := fill.Run(t.Context(), database); !errors.Is(err, ruleProjectHalfFilled) {
			t.Fatalf("half fill: %v", err)
		}
	default:
		t.Fatalf("unknown comparison phase %q", phase)
	}
	if phase != "base" {
		// The shared reset clears chain copies too; their fill is independent of R1's fleet gate.
		if _, err := database.FillPriorityMemberProjects(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func ruleProjectComparisonArrival(t *testing.T, database *store.Store) {
	t.Helper()
	w := newRuleProjectFillWorld(t, database)
	w.register("00000000-0000-4000-8000-000000000791", 0, 0)
	w.exec(`delete from server_processes where instance='00000000-0000-4000-8000-000000000791'`)
	state := w.state()
	if state.Writing || state.Reading {
		t.Fatalf("earlier arrival left the copies acting: %+v", state)
	}
}

func ruleProjectStaleSources(t *testing.T, database *store.Store) {
	t.Helper()
	ruleProjectComparisonExec(t, database.Pool, `update comments set issue_key=(select key from issues where project_key in ('RELB','OTHER') order by project_key,key limit 1)
		where id=(select id from comments where artifact_id is null order by (issue_key='DRV-1') desc,id limit 1)
		and exists(select from issues where project_key in ('RELB','OTHER'))`)
	ruleProjectComparisonExec(t, database.Pool, `delete from document_blocks b where exists
		(select from refs r where r.to_kind='block' and r.to_id=b.node_id)`)
}

var ruleProjectUUID = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
var ruleProjectTimestamp = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})`)
var ruleProjectDocumentToken = regexp.MustCompile(`sha256:[0-9a-f]{64}`)

type ruleProjectGenerated struct {
	ids, times, xids, opaque map[string]string
	writes                   ruleProjectWriteFields
	tokens                   map[string]string
	blocks                   int
	nearCopy                 [][]ruleProjectScoredCandidate
	coverageVersions         map[string]ruleProjectCoverageVersion
	ordinaryVersions         map[string]ruleProjectOrdinaryVersion
}

func (g *ruleProjectGenerated) text(text string) string {
	if g.ids == nil {
		g.ids, g.times = map[string]string{}, map[string]string{}
	}
	text = g.opaqueValues(text, false)
	if len(g.tokens) != 0 && strings.Contains(text, "sha256:") {
		text = ruleProjectDocumentToken.ReplaceAllStringFunc(text, func(token string) string {
			if canonical, verified := g.tokens[token]; verified {
				return canonical
			}
			return token
		})
	}
	text = ruleProjectUUID.ReplaceAllStringFunc(text, func(value string) string {
		if _, exists := g.ids[value]; !exists {
			g.ids[value] = fmt.Sprintf("<id:%d>", len(g.ids)+1)
		}
		return g.ids[value]
	})
	return ruleProjectTimestamp.ReplaceAllStringFunc(text, func(value string) string {
		if _, exists := g.times[value]; !exists {
			g.times[value] = fmt.Sprintf("<time:%d>", len(g.times)+1)
		}
		return g.times[value]
	})
}

func (g *ruleProjectGenerated) prime(rows map[string][]json.RawMessage) {
	if g.ids == nil {
		g.ids, g.times = map[string]string{}, map[string]string{}
	}
	for table, values := range rows {
		for _, row := range values {
			g.primeBlockIDs(row)
			g.opaqueValues(string(row), true)
			if table == "search_coverage_issues" || table == "embedding_issue_sources" {
				var source struct{ Inputs, Source string }
				if err := json.Unmarshal(row, &source); err != nil {
					panic(err)
				}
				var xids []string
				// Bounded splitting keeps colons in titles out of the seed's physical stamp anchors.
				if table == "search_coverage_issues" {
					if parts := strings.SplitN(source.Inputs, ":", 7); len(parts) == 7 {
						xids = []string{parts[2], parts[4]}
					}
				} else if parts := strings.SplitN(source.Source, ":", 4); len(parts) == 4 {
					xids = []string{parts[1]}
				}
				for _, xid := range xids {
					if xid != "-" {
						if g.xids == nil {
							g.xids = map[string]string{}
						}
						value := string(ruleProjectWriteJSON(xid))
						g.xids[value] = value
					}
				}
			}
			for _, id := range ruleProjectUUID.FindAllString(string(row), -1) {
				if _, exists := g.ids[id]; !exists {
					g.ids[id] = id
				}
			}
			for _, at := range ruleProjectTimestamp.FindAllString(string(row), -1) {
				if _, exists := g.times[at]; !exists {
					g.times[at] = at
				}
			}
		}
	}
}

func (base *ruleProjectBaseline) normalizeRows(before, after map[string][]json.RawMessage) map[string][]json.RawMessage {
	return base.normalizeRowsWith(&ruleProjectGenerated{}, before, after)
}

func (base *ruleProjectBaseline) normalizeRowsWith(generated *ruleProjectGenerated, before, after map[string][]json.RawMessage) map[string][]json.RawMessage {
	generated.prime(before)
	generated.ordinaryVersions = map[string]ruleProjectOrdinaryVersion{}
	kept := map[string]bool{}
	for table, values := range before {
		for _, row := range values {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(row, &fields); err != nil {
				panic(err)
			}
			for column := range base.xids[table] {
				kept[table+"."+column+"="+string(fields[column])] = true
			}
		}
	}
	if generated.xids == nil {
		generated.xids = map[string]string{}
	}
	rows := map[string][]json.RawMessage{}
	for _, table := range slices.Sorted(maps.Keys(after)) {
		rows[table] = nil
		if table == "write_suggestions" {
			generated.registerSuggestionIDs(after[table])
		}
		for _, row := range after[table] {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(row, &fields); err != nil {
				panic(err)
			}
			for column, value := range generated.writes[table][string(row)] {
				fields[column] = value
			}
			for column := range base.xids[table] {
				value := string(fields[column])
				if value == "null" || kept[table+"."+column+"="+value] {
					continue
				}
				if _, exists := generated.xids[value]; !exists {
					generated.xids[value] = fmt.Sprintf(`"<xid:%d>"`, len(generated.xids)+1)
				}
				fields[column] = json.RawMessage(generated.xids[value])
			}
			var exactColumn string
			switch table {
			case "search_term_totals":
				exactColumn = "snapshot"
			case "search_coverage_issues":
				exactColumn = "inputs"
			case "embedding_issue_sources":
				exactColumn = "source"
			}
			var exactValue json.RawMessage
			if exactColumn != "" {
				// Proofs and semantic source bytes must not inherit generated substitutions.
				exactValue = fields[exactColumn]
				delete(fields, exactColumn)
			}
			encoded, err := json.Marshal(fields)
			if err != nil {
				panic(err)
			}
			normalized := json.RawMessage(generated.text(string(encoded)))
			if table == "artifact_versions" && len(generated.coverageVersions) != 0 {
				var identity struct{ ID string }
				if err := json.Unmarshal(row, &identity); err != nil {
					panic(err)
				}
				if _, duplicate := generated.ordinaryVersions[identity.ID]; duplicate {
					panic("duplicate ordinary version identity")
				}
				generated.ordinaryVersions[identity.ID] = ruleProjectOrdinaryVersion{row: row, normalized: normalized}
			}
			if exactValue != nil {
				if table == "search_coverage_issues" {
					exactValue, err = generated.coverageVersionValue(row, exactValue)
					if err != nil {
						panic(err)
					}
				}
				fields = ruleProjectFields(normalized)
				fields[exactColumn] = exactValue
				normalized = ruleProjectWriteJSON(fields)
			}
			rows[table] = append(rows[table], normalized)
		}
		slices.SortFunc(rows[table], func(a, b json.RawMessage) int { return strings.Compare(string(a), string(b)) })
	}
	return rows
}

var ruleProjectSuggestionKeyColumns = [...]string{
	"source_kind", "source_issue_key", "source_artifact_id", "source_ask_id",
	"role", "suggested_kind", "suggested_id", "suggested_issue_key",
}

// Raw JSON distinguishes SQL null from the text "null" without joining field values.
type ruleProjectSuggestionKey [len(ruleProjectSuggestionKeyColumns)]string

// Registering a dependency here would make the key depend on raw row traversal.
func (g *ruleProjectGenerated) suggestionKey(fields map[string]json.RawMessage) (ruleProjectSuggestionKey, bool) {
	var key ruleProjectSuggestionKey
	for index, column := range ruleProjectSuggestionKeyColumns {
		key[index] = string(fields[column])
		var id string
		if json.Unmarshal(fields[column], &id) != nil || id == "" || ruleProjectUUID.FindString(id) != id {
			continue
		}
		label, known := g.ids[id]
		if !known {
			return key, false
		}
		key[index] = string(ruleProjectWriteJSON(label))
	}
	return key, true
}

// Fresh row UUID order does not establish correspondence between logical suggestions.
func (g *ruleProjectGenerated) registerSuggestionIDs(rows []json.RawMessage) {
	type suggestion struct {
		id  string
		key ruleProjectSuggestionKey
	}
	var candidates []suggestion
	for _, row := range rows {
		fields := ruleProjectFields(row)
		var id string
		if json.Unmarshal(fields["id"], &id) != nil || id == "" || ruleProjectUUID.FindString(id) != id {
			continue
		}
		key, ready := g.suggestionKey(fields)
		if ready {
			candidates = append(candidates, suggestion{id: id, key: key})
		}
	}
	slices.SortFunc(candidates, func(a, b suggestion) int {
		return slices.Compare(a.key[:], b.key[:])
	})
	qualified := candidates[:0]
	for start := 0; start < len(candidates); {
		end := start + 1
		unique := true
		for end < len(candidates) && candidates[start].key == candidates[end].key {
			unique = unique && candidates[start].id == candidates[end].id
			end++
		}
		candidate := candidates[start]
		if _, known := g.ids[candidate.id]; unique && !known {
			qualified = append(qualified, candidate)
		}
		start = end
	}
	for _, candidate := range qualified {
		g.text(candidate.id)
	}
}

func (g *ruleProjectGenerated) opaqueValues(text string, prime bool) string {
	var value any
	if json.Unmarshal([]byte(text), &value) != nil {
		return text
	}
	if g.opaque == nil {
		g.opaque = map[string]string{}
	}
	type replacement struct{ from, to string }
	var replacements []replacement
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(value)) {
				if key == "token" || key == "prefix" || key == "token_hash" {
					if scalar, ok := value[key].(string); ok && scalar != "" {
						identity := key + "=" + scalar
						if _, exists := g.opaque[identity]; !exists {
							g.opaque[identity] = scalar
							if !prime {
								g.opaque[identity] = fmt.Sprintf("<generated-%s:%d>", key, len(g.opaque))
							}
						}
						if !prime {
							from, _ := json.Marshal(scalar)
							to, _ := json.Marshal(g.opaque[identity])
							replacements = append(replacements, replacement{string(from), string(to)})
						}
					}
				}
				walk(value[key])
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	walk(value)
	for _, replacement := range replacements {
		text = strings.ReplaceAll(text, replacement.from, replacement.to)
	}
	return text
}

func firstJSONDifference(got, want []byte) string {
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		return fmt.Sprintf("none: the answer is no JSON (%v)", err)
	}
	if err := json.Unmarshal(want, &b); err != nil {
		return fmt.Sprintf("none: the read below this change's answer is no JSON (%v)", err)
	}
	path, at, wanted := jsonDifference("$", a, b)
	if path == "" {
		return "none: the two answers hold the same values in other bytes"
	}
	describe := func(value any) string {
		encoded, _ := json.Marshal(value)
		return fmt.Sprintf("%.200s", encoded)
	}
	return fmt.Sprintf("%s (the server answers %s, the read below this change %s)", path, describe(at), describe(wanted))
}

func jsonDifference(path string, a, b any) (string, any, any) {
	switch wanted := b.(type) {
	case map[string]any:
		got, isObject := a.(map[string]any)
		if !isObject {
			return path, a, b
		}
		keys := make([]string, 0, len(wanted)+len(got))
		for key := range wanted {
			keys = append(keys, key)
		}
		for key := range got {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for _, key := range slices.Compact(keys) {
			if differs, at, want := jsonDifference(path+"."+key, got[key], wanted[key]); differs != "" {
				return differs, at, want
			}
		}
		return "", nil, nil
	case []any:
		got, isList := a.([]any)
		if !isList {
			return path, a, b
		}
		for index := range min(len(got), len(wanted)) {
			if differs, at, want := jsonDifference(fmt.Sprintf("%s[%d]", path, index), got[index], wanted[index]); differs != "" {
				return differs, at, want
			}
		}
		if len(got) != len(wanted) {
			return fmt.Sprintf("%s[%d]", path, min(len(got), len(wanted))), len(got), len(wanted)
		}
		return "", nil, nil
	default:
		if !reflect.DeepEqual(a, b) {
			return path, a, b
		}
		return "", nil, nil
	}
}

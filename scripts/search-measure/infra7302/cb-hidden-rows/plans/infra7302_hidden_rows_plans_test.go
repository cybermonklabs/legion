package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const infra7302PlansTest = "TestInfra7302HiddenRowsPlans"

func init() {
	walkTwinBaseUsers = append(walkTwinBaseUsers, infra7302PlansTest)
	walkTwinHiddenUsers = append(walkTwinHiddenUsers, infra7302PlansTest)
	walkTwinRelatedUsers = append(walkTwinRelatedUsers, infra7302PlansTest)
}

// infra7302Hidden is the hidden project's partition, whose name no statement may hold.
const infra7302Hidden = "meaning_vectors_p_priv"

// infra7302Readable is what each reader of the walk-twin checks may read: bob every project but
// PRIV, carol HOME alone.
var infra7302Readable = map[string][]string{walkTwinReader: {"HOME", "SIDE"}, walkTwinCarol: {"HOME"}}

type infra7302PlansWorld struct {
	world   *walkTwinWorld
	lowered *server
	trace   *infra7302Trace
	exact   int64
	inline  *infra7302PlansInlineFill
	stop    func()
}

func infra7302PlansWorldOn(t *testing.T, side string, database *store.Store) *infra7302PlansWorld {
	t.Helper()
	database.TextVersionsReachMargin = asOfReachMargin
	markMeaningVectorGraphsResident(t, database)
	trace := newInfra7302Trace()
	options := walkTwinServerOptions(t, database, trace.tracerOver(database))
	production, deps, served, stopProduction := newStoppableTestServer(t, options)
	t.Cleanup(stopProduction)
	lowered, _, loweredServer, stopLowered := newStoppableTestServer(t, walkTwinServerOptions(t, database, trace.tracerOver(database)))
	t.Cleanup(stopLowered)
	served.meaningGraphTuning, loweredServer.meaningGraphTuning = walkTwinTuning, walkTwinTuning
	loweredServer.meaningWalkSettings = walkTwinWalkLowered
	served.meaningItemRewrite, loweredServer.meaningItemRewrite = walkTwinSharedSource(t), walkTwinSharedSource(t)
	world := &walkTwinWorld{side: side, database: database, deps: deps, served: served, production: production, lowered: lowered}
	return &infra7302PlansWorld{world: world, lowered: loweredServer, trace: trace, exact: options.meaningVectorExactWindows,
		stop: func() {
			stopLowered()
			loweredServer.readWorkers.Wait()
			stopProduction()
			served.readWorkers.Wait()
		}}
}

func infra7302PlansFiltered(t *testing.T, w *infra7302PlansWorld) (*walkTwinFiltered, func()) {
	t.Helper()
	options := walkTwinServerOptions(t, w.world.database, w.trace.tracerOver(w.world.database))
	options.clock = clocktest.New(time.Now())
	f := &walkTwinFiltered{world: w.world}
	var stop func()
	handler, _, served, stopServer := newStoppableTestServer(t, options)
	f.handler, f.served = handler, served
	stop = func() {
		defer served.readWorkers.Wait()
		stopServer()
	}
	t.Cleanup(stop)
	f.served.meaningItemRewrite = walkTwinSharedSource(t)
	bound := sharedWaitBound(t)
	f.served.searchBound = bound
	f.allowance = bound
	f.served.meaningFilteredTuning = func(_ string, budget meaningFilteredBudget) meaningFilteredBudget {
		f.mu.Lock()
		defer f.mu.Unlock()
		budget.allowance, budget.passRows = f.allowance, f.passRows
		if f.exactWindows > 0 {
			budget.exactWindows = f.exactWindows
		}
		return budget
	}
	f.served.meaningFilteredSeen = func(event meaningFilteredEvent) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.events = append(f.events, event)
	}
	return f, stop
}

type infra7302PlansRequest struct {
	Label      string                    `json:"label"`
	Side       string                    `json:"side"`
	Arm        string                    `json:"arm"`
	Form       string                    `json:"form"`
	Reader     string                    `json:"reader"`
	Settings   string                    `json:"settings"`
	Target     string                    `json:"target"`
	Inline     string                    `json:"inline,omitempty"`
	InlineFill *infra7302PlansInlineFill `json:"inline_fill,omitempty"`
	Paths      map[string][]string       `json:"filtered_paths,omitempty"`
	Statements []infra7302PlansStatement `json:"statements"`
	Problems   []string                  `json:"problems"`
}

type infra7302PlansStatement struct {
	Item       string   `json:"item"`
	Graph      string   `json:"graph"`
	Arm        string   `json:"arm,omitempty"`
	Project    string   `json:"project,omitempty"`
	SQLSHA256  string   `json:"sql_sha256"`
	Path       string   `json:"path"`
	Partitions []string `json:"partitions_read"`
	Listed     []string `json:"partitions_listed"`
	Graphs     []string `json:"graphs_read"`
	Problems   []string `json:"problems"`
	SharedScan bool     `json:"executed_shared_index_scan"`
	File       string   `json:"file"`
	FileSHA256 string   `json:"file_sha256"`
}

type infra7302PlansInlineFill struct {
	Form               string `json:"form"`
	LabelsFilled       bool   `json:"labels_filled"`
	VectorsFilled      bool   `json:"vectors_filled"`
	ArmsOff            bool   `json:"arms_off"`
	ProjectWindows     int64  `json:"project_windows"`
	UnlabelledWindows  int64  `json:"unlabelled_windows"`
	MislabelledWindows int64  `json:"mislabelled_windows"`
}

//nolint:paralleltest // isolated inline controls write package-wide statements and searchMeaningScan.
func TestInfra7302HiddenRowsPlans(t *testing.T) {
	ctx := t.Context()
	out := infra7302Out(t, "hidden-rows-plans")
	if err := os.MkdirAll(out+"/statements", 0o755); err != nil {
		t.Fatalf("make the statements directory: %v", err)
	}
	fixture := infra7302PlansWorldOn(t, "fixture", storetest.OpenFilled(t, walkTwinHiddenFilled(t, walkTwinBaseFilled(t))))
	fixture.world.hidden = *walkTwinHiddenItems.Load()
	twin := infra7302PlansWorldOn(t, "twin", storetest.OpenFilled(t, walkTwinBaseFilled(t)))
	seedMember(t, twin.world.database, twin.world.deps, walkTwinCarol, "restricted", "HOME")
	twin.world.settle(t)
	fixture.world.takeCut(t)
	twin.world.takeCut(t)
	infra7302PlansCatalog(t, out, "walks", fixture, twin)

	seq := 0
	read := func(w *infra7302PlansWorld, request *infra7302PlansRequest) {
		if request.Inline != "" {
			if w.inline == nil {
				t.Fatalf("%s: no verified inline fixture fill state", request.Label)
			}
			request.InlineFill = w.inline
			if request.Inline != w.inline.Form {
				request.Problems = append(request.Problems, fmt.Sprintf("the request names inline form %s, but its verified fixture fill selects %s", request.Inline, w.inline.Form))
			}
		}
		for _, event := range w.trace.labelled(request.Label) {
			item, graph := infra7302Item(event.SQL)
			lowered := strings.ToLower(strings.TrimSpace(event.SQL))
			inline := request.Inline != ""
			if inline && item == "" {
				switch {
				case event.SQL == relatedMeaningScopedBeforeFillStatement.plain, event.SQL == relatedMeaningJoinedBeforeFillStatement.plain:
					item, graph = "inline", "issue,ask,message "+w.inline.Form
					want := relatedMeaningJoinedBeforeFillStatement.plain
					if w.inline.LabelsFilled {
						want = relatedMeaningScopedBeforeFillStatement.plain
					}
					if event.SQL != want {
						request.Problems = append(request.Problems, "the traced inline statement differs from the form selected by the verified fixture fill")
					}
				case event.SQL == relatedOtherProjectsBeforeFillSQL:
					item, graph = "inline", "other_project ask"
				}
			}
			if item == "" && (!infra7302Contains(lowered, "meaning_vectors", "embeddings") ||
				!(strings.HasPrefix(lowered, "select") || strings.HasPrefix(lowered, "with") || strings.HasPrefix(lowered, "/*"))) {
				continue
			}
			seq++
			reading := w.trace.explain(ctx, w.world.database.Pool, event, false)
			statement := infra7302PlansRead(ctx, t, w, event, item, graph, request.Reader, reading)
			if item == "walk" && strings.Contains(event.SQL, "other_project_walk as materialized") {
				statement.Arm = "other_project"
			}
			statement.File = fmt.Sprintf("statements/%05d-%s-%s.json", seq, w.world.side, infra7302Or(item, "page"))
			statement.FileSHA256 = infra7302Write(t, out, statement.File, map[string]any{
				"request": request.Label, "side": w.world.side, "classification": statement,
				"statement": infra7302Show(event.SQL, event.Args), "conn": event.Conn, "reading": reading,
			})
			request.Statements = append(request.Statements, statement)
			request.Problems = append(request.Problems, statement.Problems...)
		}
		if request.Inline != "" {
			for _, graph := range []string{"issue,ask,message " + request.Inline, "other_project ask"} {
				if !slices.ContainsFunc(request.Statements, func(s infra7302PlansStatement) bool { return s.Item == "inline" && s.Graph == graph }) {
					request.Problems = append(request.Problems, "the trace holds no expected inline statement for "+graph)
				}
			}
			if slices.ContainsFunc(request.Statements, func(s infra7302PlansStatement) bool { return s.Item != "" && s.Item != "inline" }) {
				request.Problems = append(request.Problems, "an inline-exact request sent a meaning queue statement")
			}
		} else if !slices.ContainsFunc(request.Statements, func(s infra7302PlansStatement) bool { return s.Item != "" }) {
			request.Problems = append(request.Problems, "the trace holds no meaning queue statement of the request")
		}
		if walkTwinSharedGraph == "ask" && walkTwinInlineArm == "" && request.Arm == "related-item check" &&
			!slices.ContainsFunc(request.Statements, func(s infra7302PlansStatement) bool {
				return s.Item == "walk" && s.Arm == "other_project" && s.SharedScan
			}) {
			request.Problems = append(request.Problems, "the separate cross-project ask leg executed no shared Index Scan")
		}
	}
	var reported [][]string
	post := func(request infra7302PlansRequest) {
		infra7302Post(t, "INFRA7302_PLANS", request)
		var paths []string
		for _, s := range request.Statements {
			path := infra7302Or(s.Item, "page") + " " + s.Graph
			if s.Project != "" {
				path += " " + s.Project
			}
			path += fmt.Sprintf(" (reads %v, graphs %v; %s)", s.Partitions, s.Graphs, s.File)
			paths = append(paths, path)
		}
		reported = append(reported, []string{request.Label, request.Side, strings.Join(paths, "<br>"), infra7302Verdict(request.Problems)})
		for _, problem := range request.Problems {
			t.Errorf("%s (%s): %s", request.Label, request.Side, problem)
		}
	}
	each := func(arm, form, reader string, lowered bool, target string, send func(w *infra7302PlansWorld)) {
		settings := walkTwinSettings[0].name
		if lowered {
			settings = walkTwinSettings[1].name
		}
		label := fmt.Sprintf("the %s arm, %s, as %s, at %s", arm, form, reader, settings)
		for _, w := range []*infra7302PlansWorld{fixture, twin} {
			w.trace.setLabel(label)
			send(w)
			w.world.served.detached.Wait()
			w.lowered.detached.Wait()
			w.trace.setLabel("")
			request := infra7302PlansRequest{Label: label, Side: w.world.side, Arm: arm, Form: form, Reader: reader, Settings: settings, Target: target}
			read(w, &request)
			post(request)
		}
	}

	parts := map[string]bool{"present": true, "cut": true, "related": true, "inline": true, "filtered": true}
	if named := os.Getenv("INFRA7302_PLANS_PARTS"); named != "" {
		parts = map[string]bool{}
		for _, part := range strings.Split(named, ",") {
			parts[strings.TrimSpace(part)] = true
		}
	}
	t.Logf("the reading reads the parts %v", parts)
	if parts["present"] {
		for _, kind := range store.MeaningGraphKinds {
			for _, form := range walkTwinPresentForms(kind.Key) {
				for _, reader := range []string{walkTwinReader, walkTwinCarol} {
					for _, settings := range walkTwinSettings {
						each(kind.Key, form.name, reader, settings.lowered, form.target, func(w *infra7302PlansWorld) {
							w.world.meaningListAs(t, form.target, settings.lowered, reader)
						})
					}
				}
			}
		}
	}
	if parts["cut"] {
		for _, kind := range []string{"issue", "ask", "message"} {
			query := "/api/v1/search/results?q=" + url.QueryEscape(walkTwinQuery) + "&kind=" + kind + fmt.Sprintf("&limit=%d", searchMaxLimit)
			for _, form := range []struct{ name, target string }{{"no project", query}, {"one project", query + "&project=HOME"}} {
				for _, reader := range []string{walkTwinReader, walkTwinCarol} {
					for _, settings := range walkTwinSettings {
						each(kind+" at a cut", form.name, reader, settings.lowered, form.target, func(w *infra7302PlansWorld) {
							w.world.meaningListAs(t, withAsOf(t, form.target, w.world.cut), settings.lowered, reader)
						})
					}
				}
			}
		}
	}
	if parts["related"] {
		for _, settings := range walkTwinSettings {
			each("related-item check", "the check of HOME", walkTwinReader, settings.lowered, "POST /api/v1/projects/HOME/related", func(w *infra7302PlansWorld) {
				w.world.related(t, settings.lowered)
			})
		}
	}

	if parts["filtered"] {
		fixtureReads, stopFixtureReads := infra7302PlansFiltered(t, fixture)
		twinReads, stopTwinReads := infra7302PlansFiltered(t, twin)
		pairWalkTwinFilteredBounds(t, fixtureReads, twinReads)
		fixtureReads.served.meaningGraphTuning, twinReads.served.meaningGraphTuning = walkTwinTuning, walkTwinTuning
		for _, kind := range filteredKinds {
			for _, reader := range []string{walkTwinReader, walkTwinCarol} {
				for _, form := range walkTwinFilteredForms(kind, reader) {
					rows := twin.world.passing(t, form.filter, kind, "")
					for _, walked := range []bool{false, true} {
						windows := int64(0)
						if walked {
							windows = 1
						}
						fixtureReads.setExactWindows(windows)
						twinReads.setExactWindows(windows)
						for _, settings := range walkTwinSettings {
							label := fmt.Sprintf("the %s arm, %s, as %s, at %s, filtered walk %t, at R %d", kind, form.name, reader, settings.name, walked, rows)
							paths := map[string]map[string][]string{}
							var requests []infra7302PlansRequest
							for _, side := range []struct {
								w     *infra7302PlansWorld
								reads *walkTwinFiltered
							}{{fixture, fixtureReads}, {twin, twinReads}} {
								side.w.trace.setLabel(label)
								_, started := side.reads.listAs(t, form.target, kind, rows, settings.lowered, reader)
								side.reads.served.detached.Wait()
								side.w.trace.setLabel("")
								paths[side.w.world.side] = started
								request := infra7302PlansRequest{Label: label, Side: side.w.world.side, Arm: kind, Form: form.name, Reader: reader,
									Settings: settings.name, Target: form.target, Paths: started}
								read(side.w, &request)
								requests = append(requests, request)
							}
							for _, project := range form.projects {
								if got, want := paths["fixture"][project], paths["twin"][project]; !slices.Equal(got, want) || len(got) == 0 {
									requests[0].Problems = append(requests[0].Problems, fmt.Sprintf("%s's %s slice took %v on the fixture and %v on the twin", project, kind, got, want))
								}
							}
							for _, request := range requests {
								post(request)
							}
						}
					}
				}
			}
		}
		stopTwinReads()
		stopFixtureReads()
	}
	twin.stop()
	fixture.stop()

	if parts["inline"] {
		func() {
			type inlineCase struct {
				form    string
				armsOff bool
				pair    [2]*infra7302PlansWorld
			}
			var cases []inlineCase
			var stops []func()
			var restore func()
			defer func() {
				for _, stop := range slices.Backward(stops) {
					stop()
				}
				if restore != nil {
					restore()
				}
			}()
			bound := sharedWaitBound(t)
			for _, labelled := range []bool{true, false} {
				form := "joined"
				if labelled {
					form = "scoped"
				}
				for _, armsOff := range []bool{true, false} {
					c := inlineCase{form: form, armsOff: armsOff}
					for index, side := range []struct {
						name   string
						hidden bool
					}{{"fixture", true}, {"twin", false}} {
						database := storetest.OpenFilled(t, walkTwinRelatedFilled(t, labelled, side.hidden))
						if !armsOff {
							seedExec(t, database, "the meaning vector fill not yet complete", `update public.meaning_vectors_fill set done = false`)
						}
						fill := infra7302PlansInlineFillOn(t, database, labelled, armsOff)
						trace := newInfra7302Trace()
						world, stop := walkTwinRelatedWorldOn(t, side.name, database, trace.tracerOver(database), armsOff)
						stops = append(stops, stop)
						world.served.withRelatedBound(bound)
						if got := world.served.deps.MeaningVectors == nil; got != fill.ArmsOff {
							t.Fatalf("%s: inline arms off=%t, want %t", side.name, got, fill.ArmsOff)
						}
						c.pair[index] = &infra7302PlansWorld{world: world, lowered: world.served, trace: trace, inline: fill}
						infra7302Write(t, out, fmt.Sprintf("inline-%s-arms-off-%t-%s-fill.json", form, armsOff, side.name), fill)
					}
					infra7302PlansCatalog(t, out, fmt.Sprintf("inline-%s-arms-off-%t", form, armsOff), c.pair[0], c.pair[1])
					cases = append(cases, c)
				}
			}
			// Inline read workers can outlive their request, so globals must outlive server shutdown and worker drains.
			restore = installWalkTwinInlineControl(t)
			settings := "inline transaction: ef_search 400, iterative_scan relaxed_order"
			if walkTwinInlineArm != "" {
				settings = "isolated inline transaction: ef_search 1, iterative_scan off"
			}
			for _, c := range cases {
				for _, w := range c.pair {
					label := fmt.Sprintf("the inline related arms, %s, as %s, arms off %t", c.form, walkTwinReader, c.armsOff)
					w.trace.setLabel(label)
					w.world.relatedRead(t, w.world.production, true)
					w.world.served.detached.Wait()
					w.trace.setLabel("")
					request := infra7302PlansRequest{Label: label, Side: w.world.side, Arm: "issue,ask,message; other_project ask",
						Form: c.form, Reader: walkTwinReader, Settings: settings, Target: "POST /api/v1/projects/HOME/related", Inline: c.form}
					read(w, &request)
					post(request)
				}
			}
		}()
	}
	infra7302Report(t, out, "cb-hidden-rows: the traced statements of each meaning arm and their plans",
		[]string{"Each compared request ran on the walk-twin fixture and on its twin, at production's walk settings and at the lowered ones. Each statement's text, traced arguments, replayed settings, plan and classification are in the file its row names; the hidden project's partition is " + infra7302Hidden + "."},
		[]string{"request", "side", "statements (item, graph, project; partitions and graphs read)", "verdict"}, reported)
}

func infra7302PlansInlineFillOn(t *testing.T, database *store.Store, labelled, armsOff bool) *infra7302PlansInlineFill {
	t.Helper()
	fill := &infra7302PlansInlineFill{LabelsFilled: embeddingProjectKeyFillIsDone(t, database), ArmsOff: armsOff, Form: "joined"}
	if fill.LabelsFilled {
		fill.Form = "scoped"
	}
	var err error
	if fill.VectorsFilled, err = database.MeaningVectorsFillDone(t.Context()); err != nil {
		t.Fatalf("read the inline fixture's meaning vector fill: %v", err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select count(*),
		count(*) filter (where e.project_key is null),
		count(*) filter (where e.project_key is not null and e.project_key is distinct from o.project_key)
		from public.embeddings e cross join lateral public.meaning_vectors_owner(e.kind, e.id) o
		where e.kind in ('issue', 'ask_part', 'message_block') and o.project_key is not null`).
		Scan(&fill.ProjectWindows, &fill.UnlabelledWindows, &fill.MislabelledWindows); err != nil {
		t.Fatalf("read the inline fixture's project labels: %v", err)
	}
	wantUnlabelled := fill.ProjectWindows
	if fill.LabelsFilled {
		wantUnlabelled = 0
	}
	if fill.LabelsFilled != labelled || !armsOff && fill.VectorsFilled || fill.ProjectWindows == 0 ||
		fill.UnlabelledWindows != wantUnlabelled || fill.MislabelledWindows != 0 {
		t.Fatalf("inline fixture fill rejected: %+v; want labels filled=%t and %d unlabelled project windows", *fill, labelled, wantUnlabelled)
	}
	return fill
}

func infra7302PlansCatalog(t *testing.T, out, label string, fixture, twin *infra7302PlansWorld) {
	t.Helper()
	const absent = `select to_regclass('public.walk_twin_shared_vectors') is null`
	if walkTwinSharedGraph == "" {
		for _, w := range []*infra7302PlansWorld{fixture, twin} {
			var missing bool
			if err := w.world.database.Pool.QueryRow(t.Context(), absent).Scan(&missing); err != nil || !missing {
				t.Fatalf("%s %s: pristine shared graph absent=%t: %v", label, w.world.side, missing, err)
			}
			infra7302Write(t, out, label+"-"+w.world.side+"-catalog.json", map[string]any{"shared_graph_absent": missing})
		}
		return
	}
	kind := meaningGraphKind(walkTwinSharedGraph)
	const query = `with relation as (
		select c.*, pg_get_partkeydef(c.oid) as partkey from pg_class c
		where c.oid = 'public.walk_twin_shared_vectors'::regclass
	), indexes as (
		select x.relname, am.amname, i.indisvalid, i.indisready, i.indislive,
			pg_get_indexdef(x.oid) as definition, pg_get_expr(i.indpred, i.indrelid) as predicate,
			pg_relation_filenode(x.oid) as file
		from pg_index i join pg_class x on x.oid = i.indexrelid join pg_am am on am.oid = x.relam
		where i.indrelid = 'public.walk_twin_shared_vectors'::regclass
	), readable as (
		select md5(coalesce(string_agg(row(v.*)::text, E'\n' order by project_key, kind, id), '')) as digest
		from public.walk_twin_shared_vectors v where project_key <> 'PRIV'
	)
	select jsonb_build_object(
		'database', current_database(), 'relation', (select row_to_json(r) from relation r),
		'indexes', (select jsonb_agg(i) from indexes i),
		'origin', (select row_to_json(o) from public.walk_twin_shared_origin o),
		'readable', (select digest from readable),
		'rows', (select jsonb_agg(c) from (select kind, project_key, count(*) from public.walk_twin_shared_vectors group by 1,2 order by 1,2) c),
		'generated', (select jsonb_agg(c) from (
			select a.attname, a.attgenerated, pg_get_expr(d.adbin, d.adrelid) as expression
			from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
			where a.attrelid = 'public.walk_twin_shared_vectors'::regclass and a.attnum > 0 and not a.attisdropped order by a.attnum) c),
		'hidden', (select count(*) from public.walk_twin_shared_vectors where project_key = 'PRIV'),
		'ok', (select relkind = 'r' and not relispartition and partkey is null from relation)
			and not exists(select 1 from pg_inherits where inhrelid = 'public.walk_twin_shared_vectors'::regclass or inhparent = 'public.walk_twin_shared_vectors'::regclass)
			and (select count(*) = 1 and bool_and(amname = 'hnsw' and indisvalid and indisready and indislive
				and relname = $1 and position($2 in definition) > 0 and position($3 in definition) > 0
				and (($4 = '' and predicate is null) or ($4 <> '' and position($5 in predicate) > 0))) from indexes)
			and not exists(select 1 from public.walk_twin_shared_vectors where kind <> $5)
			and (select digest from readable) = (select readable_digest from public.walk_twin_shared_origin)
			and not exists(
				(select project_key, kind, id, owner_id, author_kind, model, embedding::text, text_repeat from public.walk_twin_shared_vectors
				 except all
				 select project_key, kind, id, owner_id, author_kind, model, embedding::text, text_repeat from public.meaning_vectors where kind = $5)
				union all
				(select project_key, kind, id, owner_id, author_kind, model, embedding::text, text_repeat from public.meaning_vectors where kind = $5 and project_key <> 'PRIV'
				 except all
				 select project_key, kind, id, owner_id, author_kind, model, embedding::text, text_repeat from public.walk_twin_shared_vectors where project_key <> 'PRIV'))
	)::text`
	var readable, origin string
	for _, w := range []*infra7302PlansWorld{fixture, twin} {
		var raw string
		if err := w.world.database.Pool.QueryRow(t.Context(), query, "walk_twin_shared_"+kind.Key+"_hnsw",
			kind.Column, kind.OpClass, kind.Predicate, kind.VectorKind).Scan(&raw); err != nil {
			t.Fatalf("%s %s: read shared graph catalog: %v", label, w.world.side, err)
		}
		var catalog struct {
			OK       bool            `json:"ok"`
			Readable string          `json:"readable"`
			Origin   json.RawMessage `json:"origin"`
			Hidden   int             `json:"hidden"`
		}
		if err := json.Unmarshal([]byte(raw), &catalog); err != nil {
			t.Fatalf("decode shared graph catalog: %v", err)
		}
		infra7302Write(t, out, label+"-"+w.world.side+"-catalog.json", json.RawMessage(raw))
		if w == fixture {
			var equal bool
			if err := w.world.database.Pool.QueryRow(t.Context(), `select not exists(
				(select project_key, kind, id, embedding::text from public.meaning_vectors where project_key = 'PRIV' and kind = $1
				 except all select project_key, kind, id, embedding::text from public.walk_twin_shared_vectors where project_key = 'PRIV')
				union all
				(select project_key, kind, id, embedding::text from public.walk_twin_shared_vectors where project_key = 'PRIV'
				 except all select project_key, kind, id, embedding::text from public.meaning_vectors where project_key = 'PRIV' and kind = $1))`,
				kind.VectorKind).Scan(&equal); err != nil || !equal {
				t.Errorf("%s: shared hidden rows equal their source=%t: %v", label, equal, err)
			}
		}
		if !catalog.OK || w == fixture && catalog.Hidden == 0 || w == twin && catalog.Hidden != 0 {
			t.Errorf("%s %s: shared graph catalog rejected: %s", label, w.world.side, raw)
		}
		if w == fixture {
			readable, origin = catalog.Readable, string(catalog.Origin)
		} else if readable != catalog.Readable || origin != string(catalog.Origin) {
			t.Errorf("%s: shared graphs have different readable rows or template origins", label)
		}
	}
}

func infra7302Or(value, otherwise string) string {
	if value != "" {
		return value
	}
	return otherwise
}

func infra7302PlansRead(ctx context.Context, t *testing.T, w *infra7302PlansWorld, event *infra7302Event, item, graph, reader string, reading infra7302Reading) infra7302PlansStatement {
	t.Helper()
	s := infra7302PlansStatement{Item: item, Graph: graph, SQLSHA256: infra7302Hash(event.SQL)}
	problem := func(format string, args ...any) {
		s.Problems = append(s.Problems, fmt.Sprintf("%s statement %s: ", infra7302Or(item, "page"), s.SQLSHA256[:12])+fmt.Sprintf(format, args...))
	}
	if strings.Contains(event.SQL, infra7302Hidden) {
		problem("its text names %s", infra7302Hidden)
	}
	if project, ok := infra7302Arg(event.SQL, infra7302ItemProject, event.Args); ok {
		s.Project = fmt.Sprint(project)
	}
	if item == "walk" && walkTwinSharedGraph != "" && walkTwinInlineArm == "" && graph == walkTwinSharedGraph {
		if count := strings.Count(event.SQL, "from public.walk_twin_shared_vectors v"); count != 1 {
			problem("the traced selected %s graph control holds %d shared vector sources, want 1", graph, count)
		}
	}
	inlineWalk := ""
	if item == "inline" {
		var arm *meaningVectorArmKind
		switch walkTwinInlineArm {
		case "":
		case "issue":
			arm = meaningVectorIssueArm
		case "ask":
			arm = meaningVectorAskArm
		case "message":
			arm = meaningVectorMessageArm
		case "other_project":
			arm = relatedOtherProjectsArm
		default:
			problem("unsupported inline graph control %q", walkTwinInlineArm)
		}
		if arm != nil && (graph == "other_project ask") == (walkTwinInlineArm == "other_project") {
			inlineWalk = arm.name + "_inline_walk"
			if arm.graph.Key != walkTwinSharedGraph {
				problem("the selected inline %s control requires the %s shared graph, not %q", walkTwinInlineArm, arm.graph.Key, walkTwinSharedGraph)
			}
			for _, form := range []string{
				inlineWalk + " as materialized (",
				"from public.walk_twin_shared_vectors v",
				"from " + inlineWalk + " w",
			} {
				if count := strings.Count(event.SQL, form); count != 1 {
					problem("the traced selected inline %s control holds %d copies of %q, want 1", walkTwinInlineArm, count, form)
				}
			}
			if count := strings.Count(event.SQL, "_inline_walk as materialized ("); count != 1 {
				problem("the traced selected inline %s control holds %d inline walk definitions, want 1", walkTwinInlineArm, count)
			}
		} else if strings.Contains(event.SQL, "_inline_walk as materialized") || strings.Contains(event.SQL, "walk_twin_shared_vectors") {
			problem("an untargeted inline statement holds a shared-graph control")
		}
	}
	if reading.Error != "" {
		problem("its reading failed: %s", reading.Error)
		return s
	}
	nodes, err := infra7302Nodes(reading.Plan)
	if err != nil {
		problem("its plan does not decode: %v", err)
		return s
	}
	inlineSharedScan := false
	for _, n := range nodes {
		relation, index := n.node.Relation, n.node.Index
		if strings.HasPrefix(relation, "meaning_vectors_p_") || strings.HasPrefix(index, "meaning_vectors_p_") {
			name := relation
			if name == "" {
				name = index
			}
			if !slices.Contains(s.Listed, name) {
				s.Listed = append(s.Listed, name)
			}
			if n.executed() && relation != "" && !slices.Contains(s.Partitions, relation) {
				s.Partitions = append(s.Partitions, relation)
			}
		}
		if strings.HasSuffix(index, "_hnsw") || strings.HasPrefix(index, "embeddings_cosine") {
			if n.executed() && !slices.Contains(s.Graphs, index) {
				s.Graphs = append(s.Graphs, index)
			}
		}
		if n.executed() && n.node.NodeType == "Index Scan" && relation == "walk_twin_shared_vectors" &&
			index == "walk_twin_shared_"+walkTwinSharedGraph+"_hnsw" {
			s.SharedScan = true
			if inlineWalk != "" && n.under == "CTE "+inlineWalk {
				inlineSharedScan = true
			}
		}
	}
	for _, name := range s.Listed {
		if strings.HasPrefix(name, infra7302Hidden) {
			problem("its plan names %s (read: %t)", name, slices.Contains(s.Partitions, name))
		}
	}
	readable := infra7302Readable[reader]
	switch item {
	case "inline":
		s.Path = "inline exact read from embeddings"
		if strings.Contains(event.SQL, "_inline_walk as materialized") {
			s.Path = "isolated inline shared-graph control"
			if !s.SharedScan {
				problem("the inline graph control executed no Index Scan of its shared graph")
			}
		} else if len(s.Partitions) != 0 || len(s.Graphs) != 0 {
			problem("the inline exact read holds partitions %v or graphs %v", s.Partitions, s.Graphs)
		}
		if inlineWalk != "" && !inlineSharedScan {
			problem("the selected inline %s control executed no Index Scan of its shared graph inside CTE %s", walkTwinInlineArm, inlineWalk)
		}
	case "walk":
		s.Path = "walk"
		partition := "meaning_vectors_p_" + strings.ToLower(s.Project)
		want := store.MeaningGraphName(partition, graph)
		if !slices.Contains(readable, s.Project) {
			problem("it walks %s, which %s may not read", s.Project, reader)
		}
		if !slices.Equal(s.Graphs, []string{want}) {
			problem("it reads the graphs %v, want %s alone, its kind's own graph of %s's partition", s.Graphs, want, s.Project)
		}
		if walkTwinSharedGraph != "" && walkTwinInlineArm == "" && graph == walkTwinSharedGraph && !s.SharedScan {
			problem("the graph control executed no Index Scan of its shared graph")
		}
	case "exact", "short":
		s.Path = "exact read of the slice"
		if item == "short" {
			s.Path = "exact read after a short walk"
		}
		var copies int64
		if err := w.world.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = $1 and kind = (
			select vector_kind from (values ('issue', 'issue'), ('ask', 'ask_part'), ('message', 'message_block'),
			  ('document', 'document_block'), ('comment', 'comment_block')) k(key, vector_kind) where key = $2)`, s.Project, graph).Scan(&copies); err != nil {
			problem("count its slice's copies: %v", err)
		}
		designed := copies <= int64(max(w.exact, 0)) || slices.Contains([]string{"issue", "ask", "message"}, graph)
		if !designed {
			problem("it reads %s's %d %s copies exactly, where the Design gives the slice a walk alone", s.Project, copies, graph)
		}
		if !slices.Contains(readable, s.Project) {
			problem("it reads %s, which %s may not read", s.Project, reader)
		}
	case "none":
		s.Path = "exact read of the rows of no project, from embeddings"
		if len(s.Partitions) != 0 {
			problem("it reads the partitions %v", s.Partitions)
		}
	case "code":
		s.Path = "exact read of the windows a complete pass counted"
	case "pass":
		s.Path = "count pass"
	case "candidates":
		s.Path = "keyed rerank of the walks' candidates"
	default:
		s.Path = "page or other statement"
	}
	if item != "walk" && len(s.Graphs) != 0 {
		problem("it reads the graphs %v, which only a walk reads", s.Graphs)
	}
	for _, partition := range s.Partitions {
		project := strings.ToUpper(strings.TrimPrefix(partition, "meaning_vectors_p_"))
		if !slices.Contains(readable, project) {
			problem("it reads %s, a partition %s may not read", partition, reader)
		}
	}
	return s
}

package api

import (
	"context"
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

// The plan reading of INFRA-7302's cb-hidden-rows, part (1): every compared request of the meaning
// arms of TestHiddenVectorsChangeNoMeaningResultOfAnApproximateWalk, on its walk-twin fixture and
// twin, at production's walk settings and at the lowered ones, through servers whose pools the
// statement trace of cb-degraded's S2 (infra7302Trace) records. Each statement the head's server
// sends for an arm (each meaning queue item, and each other statement of the request that reads
// meaning_vectors or embeddings, the page among them) is explained with ANALYZE on the database it
// ran on, after the settings its connection set before it, and held to the check's rules: no
// statement names a partition of the hidden project; each walk reads its kind's own graph of a
// readable project's partition, by name, and no graph over every project; an exact read stands
// only where the Design names one; and each filtered search's document and comment slices take
// the same path on the fixture as on the twin.

const infra7302PlansTest = "TestInfra7302HiddenRowsPlans"

func init() {
	walkTwinBaseUsers = append(walkTwinBaseUsers, infra7302PlansTest)
	walkTwinHiddenUsers = append(walkTwinHiddenUsers, infra7302PlansTest)
}

// infra7302Hidden is the hidden project's partition, whose name no statement may hold.
const infra7302Hidden = "meaning_vectors_p_priv"

// infra7302Readable is what each reader of the walk-twin checks may read: bob every project but
// PRIV, carol HOME alone.
var infra7302Readable = map[string][]string{walkTwinReader: {"HOME", "SIDE"}, walkTwinCarol: {"HOME"}}

// infra7302PlansWorld is a walk-twin world whose production and lowered servers' pools the trace
// records.
type infra7302PlansWorld struct {
	world   *walkTwinWorld
	lowered *server
	trace   *infra7302Trace
	exact   int64
}

// infra7302PlansWorldOn is walkTwinWorldOn with traced servers: walkTwinServersOn's production and
// lowered servers, each with the trace beside its pool's own tracers.
func infra7302PlansWorldOn(t *testing.T, side string, database *store.Store) *infra7302PlansWorld {
	t.Helper()
	database.TextVersionsReachMargin = asOfReachMargin
	markMeaningVectorGraphsResident(t, database)
	trace := newInfra7302Trace()
	options := walkTwinServerOptions(t, database, trace.tracerOver(database))
	production, _, deps, served := newRegisteredTestServer(t, options)
	lowered, _, _, loweredServer := newRegisteredTestServer(t, walkTwinServerOptions(t, database, trace.tracerOver(database)))
	served.meaningGraphTuning, loweredServer.meaningGraphTuning = walkTwinTuning, walkTwinTuning
	loweredServer.meaningWalkSettings = walkTwinWalkLowered
	world := &walkTwinWorld{side: side, database: database, deps: deps, served: served, production: production, lowered: lowered}
	return &infra7302PlansWorld{world: world, lowered: loweredServer, trace: trace, exact: options.meaningVectorExactWindows}
}

// infra7302PlansFiltered is newWalkTwinFiltered with the trace beside its server's pool.
func infra7302PlansFiltered(t *testing.T, w *infra7302PlansWorld) *walkTwinFiltered {
	t.Helper()
	options := walkTwinServerOptions(t, w.world.database, w.trace.tracerOver(w.world.database))
	options.clock = clocktest.New(time.Now())
	f := &walkTwinFiltered{world: w.world}
	f.handler, _, _, f.served = newRegisteredTestServer(t, options)
	bound := sharedWaitBound(t)
	f.served.searchBound = bound
	f.served.meaningFilteredTuning = func(_ string, budget meaningFilteredBudget) meaningFilteredBudget {
		f.mu.Lock()
		defer f.mu.Unlock()
		budget.allowance, budget.passRows = bound, f.passRows
		return budget
	}
	f.served.meaningFilteredSeen = func(event meaningFilteredEvent) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.events = append(f.events, event)
	}
	return f
}

// infra7302PlansRequest is one compared request on one side as the post shows it.
type infra7302PlansRequest struct {
	Label      string                    `json:"label"`
	Side       string                    `json:"side"`
	Arm        string                    `json:"arm"`
	Form       string                    `json:"form"`
	Reader     string                    `json:"reader"`
	Settings   string                    `json:"settings"`
	Target     string                    `json:"target"`
	Paths      map[string][]string       `json:"filtered_paths,omitempty"`
	Statements []infra7302PlansStatement `json:"statements"`
	Problems   []string                  `json:"problems"`
}

// infra7302PlansStatement is one statement of a request, its reading and its classification.
type infra7302PlansStatement struct {
	Item       string   `json:"item"`
	Graph      string   `json:"graph"`
	Projects   []string `json:"projects,omitempty"`
	SQLSHA256  string   `json:"sql_sha256"`
	Path       string   `json:"path"`
	Partitions []string `json:"partitions_read"`
	Listed     []string `json:"partitions_listed"`
	Graphs     []string `json:"graphs_read"`
	Problems   []string `json:"problems"`
	File       string   `json:"file"`
	FileSHA256 string   `json:"file_sha256"`
}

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

	seq := 0
	read := func(w *infra7302PlansWorld, request *infra7302PlansRequest) {
		for _, event := range w.trace.labelled(request.Label) {
			item, graph := infra7302Item(event.SQL)
			lowered := strings.ToLower(strings.TrimSpace(event.SQL))
			if item == "" && (!infra7302Contains(lowered, "meaning_vectors", "embeddings") ||
				!(strings.HasPrefix(lowered, "select") || strings.HasPrefix(lowered, "with") || strings.HasPrefix(lowered, "/*"))) {
				continue
			}
			seq++
			reading := w.trace.explain(ctx, w.world.database.Pool, event, false)
			statement := infra7302PlansRead(ctx, t, w, event, item, graph, request.Reader, reading)
			statement.File = fmt.Sprintf("statements/%05d-%s-%s.json", seq, w.world.side, infra7302Or(item, "page"))
			statement.FileSHA256 = infra7302Write(t, out, statement.File, map[string]any{
				"request": request.Label, "side": w.world.side, "classification": statement,
				"statement": infra7302Show(event.SQL, event.Args), "conn": event.Conn, "reading": reading,
			})
			request.Statements = append(request.Statements, statement)
			request.Problems = append(request.Problems, statement.Problems...)
		}
		if !slices.ContainsFunc(request.Statements, func(s infra7302PlansStatement) bool { return s.Item != "" }) {
			request.Problems = append(request.Problems, "the trace holds no meaning queue statement of the request")
		}
	}
	var reported [][]string
	post := func(request infra7302PlansRequest) {
		infra7302Post(t, "INFRA7302_PLANS", request)
		var paths []string
		for _, s := range request.Statements {
			path := infra7302Or(s.Item, "page") + " " + s.Graph
			if len(s.Projects) != 0 {
				path += " " + strings.Join(s.Projects, ", ")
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

	// INFRA7302_PLANS_PARTS names the parts a control's reading reads (present, cut, related,
	// filtered, comma separated); the ordinary reading reads every part.
	parts := map[string]bool{"present": true, "cut": true, "related": true, "filtered": true}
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
				for _, settings := range walkTwinSettings {
					each(kind+" at a cut", form.name, walkTwinReader, settings.lowered, form.target, func(w *infra7302PlansWorld) {
						w.world.meaningList(t, withAsOf(t, form.target, w.world.cut), settings.lowered)
					})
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
		fixtureReads, twinReads := infra7302PlansFiltered(t, fixture), infra7302PlansFiltered(t, twin)
		for _, kind := range filteredKinds {
			forms := walkTwinPresentForms(kind)
			for _, filter := range walkTwinPassFilters {
				at := slices.IndexFunc(forms, func(form struct{ name, target string }) bool { return form.name == filter.form })
				rows := twin.world.passing(t, filter, kind, "")
				label := fmt.Sprintf("the %s arm, %s, at R %d, as %s", kind, filter.form, rows, walkTwinReader)
				paths := map[string]map[string][]string{}
				var requests []infra7302PlansRequest
				for _, side := range []struct {
					w     *infra7302PlansWorld
					reads *walkTwinFiltered
				}{{fixture, fixtureReads}, {twin, twinReads}} {
					side.w.trace.setLabel(label)
					_, started := side.reads.list(t, forms[at].target, kind, rows)
					side.reads.served.detached.Wait()
					side.w.trace.setLabel("")
					paths[side.w.world.side] = started
					request := infra7302PlansRequest{Label: label, Side: side.w.world.side, Arm: kind, Form: filter.form, Reader: walkTwinReader,
						Settings: walkTwinSettings[0].name, Target: forms[at].target, Paths: started}
					read(side.w, &request)
					requests = append(requests, request)
				}
				for _, project := range []string{"HOME", "SIDE"} {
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
	infra7302Report(t, out, "cb-hidden-rows: the traced statements of each meaning arm and their plans",
		[]string{"Each compared request ran on the walk-twin fixture and on its twin, at production's walk settings and at the lowered ones. Each statement's text, traced arguments, replayed settings, plan and classification are in the file its row names; the hidden project's partition is " + infra7302Hidden + "."},
		[]string{"request", "side", "statements (item, graph, projects; partitions and graphs read)", "verdict"}, reported)
}

func infra7302Or(value, otherwise string) string {
	if value != "" {
		return value
	}
	return otherwise
}

// infra7302PlansRead classifies one statement of a request by its text and its reading on w's
// database.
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
		s.Projects = []string{fmt.Sprint(project)}
	} else if projects, ok := infra7302Arg(event.SQL, infra7302ItemProjects, event.Args); ok {
		s.Projects = infra7302Strings(projects)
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
	}
	for _, name := range s.Listed {
		if strings.HasPrefix(name, infra7302Hidden) {
			problem("its plan names %s (read: %t)", name, slices.Contains(s.Partitions, name))
		}
	}
	readable := infra7302Readable[reader]
	if (item == "walk" || item == "exact" || item == "short" || item == "code") && len(s.Projects) == 0 {
		problem("its projects are not among its traced arguments")
	}
	for _, project := range s.Projects {
		if !slices.Contains(readable, project) {
			problem("it reads %s, which %s may not read", project, reader)
		}
	}
	switch item {
	case "walk":
		s.Path = "walk"
		var want []string
		for _, project := range s.Projects {
			want = append(want, store.MeaningGraphName("meaning_vectors_p_"+strings.ToLower(project), graph))
		}
		if len(want) != 1 || !slices.Equal(s.Graphs, want) {
			problem("it reads the graphs %v, want its kind's own graph of its one project's partition alone, %v", s.Graphs, want)
		}
	case "exact", "short":
		s.Path = "exact read of its projects' slices"
		if item == "short" {
			s.Path = "exact read after a short walk"
		}
		var copies int64
		if err := w.world.database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = any($1) and kind = (
			select vector_kind from (values ('issue', 'issue'), ('ask', 'ask_part'), ('message', 'message_block'),
			  ('document', 'document_block'), ('comment', 'comment_block')) k(key, vector_kind) where key = $2)`, s.Projects, graph).Scan(&copies); err != nil {
			problem("count its slices' copies: %v", err)
		}
		designed := copies <= int64(max(w.exact, 0)) || slices.Contains([]string{"issue", "ask", "message"}, graph)
		if !designed {
			problem("it reads the %d %s copies of %v exactly, where the Design gives a slice above %d copies a walk alone", copies, graph, s.Projects, w.exact)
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

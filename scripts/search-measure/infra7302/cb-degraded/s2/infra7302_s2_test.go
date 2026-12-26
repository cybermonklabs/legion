package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Scratch run S2 of INFRA-7302 at the head (cb-degraded): the filtered count pass and the exact
// code read that the head's document and comment arms send for each filter, taken from a trace of
// the head's server (infra7302Trace) and explained with ANALYZE on the same database, each plan
// held to the check's rule for its statement. The database is the head's filtered fixture
// (filteredBaseFilled, written through the API, whose passing rows are bob's) beside synthetic
// owners, items and windows in the shape of production's slices, from scratch runs S1 to S5's
// fixture (scripts/search-measure/filtered-costs, fixture.sql and driver.py at 4645c8a8): FFAR
// takes INFRA's shape and FNEAR every other project's. The server keeps production's exact-read
// bound, R, T and f; only its time allowances are raised, so that no timeout chooses a path.

const infra7302S2Test = "TestInfra7302S2PassPlans"

func init() {
	filteredBaseUsers = append(filteredBaseUsers, infra7302S2Test)
}

// infra7302S2Shape is one project's synthetic rows: its issues, documents and comments, and the
// window counts of each (1 + hash % max, one more for extra percent of them), as fixture.sql draws
// them.
type infra7302S2Shape struct {
	project                     string
	issues, documents, comments int
	docMax, docExtra            int
	commentMax, commentExtra    int
	salt                        int
}

// infra7302S2Scale is a size of the reading: the shapes, the exact-read bound the server keeps (0:
// production's) and the R each kind takes (0: production's).
type infra7302S2Scale struct {
	shapes                                  []infra7302S2Shape
	exactWindows, documentRows, commentRows int64
}

var infra7302S2Scales = map[string]infra7302S2Scale{
	// Section 2's largest slice, INFRA, at one time (2,097,384 document windows over 52,815
	// documents, 1,072,185 comment windows over 413,492 comments) and every other project's owners
	// and windows, to production's totals: driver.py's SCALES["1x"] and COMMON.
	"1x": {shapes: []infra7302S2Shape{
		{project: filteredFar, issues: 12300, documents: 52815, comments: 413492, docMax: 78, docExtra: 21, commentMax: 4, commentExtra: 9, salt: 0},
		{project: filteredNear, issues: 15257, documents: 65671, comments: 509120, docMax: 78, docExtra: 0, commentMax: 3, commentExtra: 34, salt: 1 << 30},
	}},
	// A proof of the harness alone, in minutes: the slices are smaller than production's exact-read
	// bound, so the server takes a lower one, and R is lowered so the bounded values pass it.
	"smoke": {shapes: []infra7302S2Shape{
		{project: filteredFar, issues: 200, documents: 300, comments: 2000, docMax: 78, docExtra: 21, commentMax: 4, commentExtra: 9, salt: 0},
		{project: filteredNear, issues: 300, documents: 400, comments: 2500, docMax: 78, docExtra: 0, commentMax: 3, commentExtra: 34, salt: 1 << 30},
	}, exactWindows: 1000, documentRows: 30, commentRows: 80},
}

// infra7302S2Values are the values of each filter the reading searches by: exact, which the
// fixture's passing rows and one percent of the synthetic items take, within R, so the pass
// completes and the code read follows; bounded, which twenty percent or more of the synthetic
// items take, past R, so the pass stops at R.
var infra7302S2Values = []struct {
	filter, exact, bounded string
}{
	{"author", filteredAuthor, "carol"},
	{"status", filteredStatus, "todo"},
	{"updated_since", "2001-01-01T00:00:00Z", "2000-01-01T00:00:00Z"},
}

var infra7302S2PassColumns = map[string]map[string][]string{
	"author":        {"search_items": {"project_key", "kind", "(author->>'id'::text)"}},
	"updated_since": {"search_items": {"project_key", "kind", "written_at"}},
	"status":        {"issues": {"project_key", "status"}, "search_items": {"project_key", "kind", "issue_key"}},
}

func TestInfra7302S2PassPlans(t *testing.T) {
	scaleName := os.Getenv("INFRA7302_S2_SCALE")
	if scaleName == "" {
		scaleName = "1x"
	}
	scale, known := infra7302S2Scales[scaleName]
	if !known {
		t.Fatalf("INFRA7302_S2_SCALE=%q names no scale", scaleName)
	}
	ctx := t.Context()
	out := infra7302Out(t, "s2")
	database := storetest.OpenFilled(t, filteredBaseFilled(t))
	started := time.Now()
	infra7302S2Fill(t, database, scale.shapes)
	markMeaningVectorGraphsResident(t, database)
	census := infra7302S2Census(t, database, scaleName, time.Since(started))
	infra7302Post(t, "INFRA7302_S2_FIXTURE", census)
	if err := os.MkdirAll(out+"/statements", 0o755); err != nil {
		t.Fatalf("make the statements directory: %v", err)
	}
	partitions := infra7302S2PartitionIndexes(t, database)
	infra7302Write(t, out, "catalog.json", partitions)

	trace := newInfra7302Trace()
	options := filteredServerOptions(t, database)
	options.tracer = trace.tracerOver(database)
	options.meaningVectorExactWindows = scale.exactWindows
	handler, _, _, served := newRegisteredTestServer(t, options)
	const ample = 2 * time.Minute
	served.searchBound = ample
	served.meaningFilteredTuning = func(graph string, budget meaningFilteredBudget) meaningFilteredBudget {
		budget.allowance = ample
		switch {
		case graph == "document" && scale.documentRows != 0:
			budget.passRows = scale.documentRows
		case graph == "comment" && scale.commentRows != 0:
			budget.passRows = scale.commentRows
		}
		return budget
	}
	var mu sync.Mutex
	var events []string
	served.meaningFilteredSeen = func(event meaningFilteredEvent) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, fmt.Sprintf("%s %s path=%d started=%t outcome=%s", event.graph, event.project, event.path, event.started, event.outcome))
	}

	seq := 0
	var rows [][]string
	for _, kind := range filteredKinds {
		for _, value := range infra7302S2Values {
			for _, side := range []struct{ name, value string }{{"exact", value.exact}, {"bounded", value.bounded}} {
				for _, project := range []string{filteredFar, ""} {
					scope := "every project"
					query := url.Values{"q": {filteredQuery}, "kind": {kind}, value.filter: {side.value}, "limit": {strconv.Itoa(searchMaxLimit)}}
					if project != "" {
						scope = "one project"
						query.Set("project", project)
					}
					label := fmt.Sprintf("%s, %s %s (%s), %s", kind, value.filter, side.value, side.name, scope)
					target := "/api/v1/search/results?" + query.Encode()
					mu.Lock()
					events = nil
					mu.Unlock()
					trace.setLabel(label)
					response := dispatchRequest(t, handler, http.MethodGet, target, nil, filteredAuthor)
					served.detached.Wait()
					trace.setLabel("")
					mu.Lock()
					seen := slices.Clone(events)
					mu.Unlock()
					request := infra7302S2Request{Label: label, Target: target, Caller: filteredAuthor, Status: response.Code, Filter: value.filter,
						Value: side.value, Expect: side.name, Scope: scope, Kind: kind, FilteredEvents: seen}
					if response.Code != http.StatusOK {
						request.Problems = append(request.Problems, fmt.Sprintf("answered %d: %s", response.Code, response.Body.String()))
					}
					expectedProjects := slices.Sorted(slices.Values(filteredReader.Sees))
					if project != "" {
						expectedProjects = []string{project}
					}
					var passes []infra7302S2Pass
					for _, event := range trace.labelled(label) {
						item, graph := infra7302Item(event.SQL)
						if graph != kind || (item != "pass" && item != "code") {
							continue
						}
						seq++
						record := infra7302S2Read(ctx, t, trace, database, event, item, value.filter, expectedProjects, partitions, passes)
						record.Request = label
						record.File = fmt.Sprintf("statements/%03d-%s-%s.json", seq, item, kind)
						record.FileSHA256 = infra7302Write(t, out, record.File, record)
						if item == "pass" {
							passes = append(passes, record.pass)
						}
						request.Statements = append(request.Statements, record.summary())
						request.Problems = append(request.Problems, record.Problems...)
						for _, gap := range record.Gaps {
							request.Problems = append(request.Problems, "unproved measurement: "+gap)
						}
					}
					request.Problems = append(request.Problems, infra7302S2Expect(side.name, passes, request.Statements)...)
					infra7302Post(t, "INFRA7302_S2", request)
					rows = append(rows, []string{label, strconv.Itoa(request.Status), infra7302S2Cells(request.Statements), infra7302Verdict(request.Problems)})
					for _, problem := range request.Problems {
						t.Errorf("%s: %s", label, problem)
					}
				}
			}
		}
	}
	fixture, err := json.Marshal(census)
	if err != nil {
		t.Fatalf("encode the census: %v", err)
	}
	infra7302Report(t, out, "Scratch run S2 at the head: the traced pass and code reads and their plans",
		[]string{"Scale `" + scaleName + "`. Fixture census: `" + string(fixture) + "`.", "",
			"Each statement's text, traced arguments, replayed settings, plan and rules are in the file its row names."},
		[]string{"search", "status", "statements (item, project, rules)", "verdict"}, rows)
}

// infra7302S2Cells is a search's statements as one report cell.
func infra7302S2Cells(statements []infra7302S2Summary) string {
	var cells []string
	for _, s := range statements {
		cell := s.Item + " " + s.Graph
		if s.Pass != nil {
			cell += fmt.Sprintf(" of %v, R %d, bounded %t, counts %v", s.Pass.Projects, s.Pass.Rows, s.Pass.Bounded, s.Pass.Counts)
		} else {
			cell += fmt.Sprintf(" of %s, %d ids", s.Project, s.CodeIDs)
		}
		var failed []string
		for name, verdict := range s.Rules {
			if strings.HasPrefix(verdict, "FAIL") {
				failed = append(failed, name)
			}
		}
		slices.Sort(failed)
		if len(failed) == 0 && len(s.Gaps) == 0 {
			cell += fmt.Sprintf(" (%d rules pass; %s)", len(s.Rules), s.File)
		} else if len(failed) == 0 {
			cell += fmt.Sprintf(" (rules unproved; %s)", s.File)
		} else {
			cell += fmt.Sprintf(" (rules failing: %s; %s)", strings.Join(failed, ", "), s.File)
		}
		if len(s.Gaps) > 0 {
			cell += " (unproved: " + strings.Join(s.Gaps, "; ") + ")"
		}
		cells = append(cells, cell)
	}
	return strings.Join(cells, "<br>")
}

// infra7302S2Request is one search as the post shows it.
type infra7302S2Request struct {
	Label          string               `json:"label"`
	Target         string               `json:"target"`
	Caller         string               `json:"caller"`
	Status         int                  `json:"status"`
	Kind           string               `json:"kind"`
	Filter         string               `json:"filter"`
	Value          string               `json:"value"`
	Expect         string               `json:"expect"`
	Scope          string               `json:"scope"`
	FilteredEvents []string             `json:"filtered_events"`
	Statements     []infra7302S2Summary `json:"statements"`
	Problems       []string             `json:"problems"`
}

// infra7302S2Pass is a pass statement's answer, read by running it again with its traced
// arguments in the reading's snapshot: its projects, R, whether it stopped at R, and each
// project's window count and ids.
type infra7302S2Pass struct {
	Projects []string            `json:"projects"`
	Rows     int64               `json:"r"`
	Bounded  bool                `json:"bounded"`
	Counts   map[string]int64    `json:"counts"`
	IDs      map[string][]string `json:"ids"`
}

// infra7302S2Record is one traced statement, its reading and its rules.
type infra7302S2Record struct {
	Request    string            `json:"request"`
	Item       string            `json:"item"`
	Graph      string            `json:"graph"`
	Conn       int               `json:"conn"`
	SQLSHA256  string            `json:"sql_sha256"`
	Statement  infra7302Shown    `json:"statement"`
	Reading    infra7302Reading  `json:"reading"`
	Rules      map[string]string `json:"rules"`
	Problems   []string          `json:"problems"`
	Gaps       []string          `json:"gaps,omitempty"`
	File       string            `json:"-"`
	FileSHA256 string            `json:"-"`
	pass       infra7302S2Pass
	project    string
	ids        []string
}

type infra7302S2Summary struct {
	Item       string            `json:"item"`
	Graph      string            `json:"graph"`
	Project    string            `json:"project,omitempty"`
	Pass       *infra7302S2Pass  `json:"pass,omitempty"`
	CodeIDs    int               `json:"code_ids,omitempty"`
	SQLSHA256  string            `json:"sql_sha256"`
	Rules      map[string]string `json:"rules"`
	Gaps       []string          `json:"gaps,omitempty"`
	File       string            `json:"file"`
	FileSHA256 string            `json:"file_sha256"`
}

func (r infra7302S2Record) summary() infra7302S2Summary {
	s := infra7302S2Summary{Item: r.Item, Graph: r.Graph, Project: r.project, SQLSHA256: r.SQLSHA256, Rules: r.Rules, Gaps: r.Gaps, File: r.File, FileSHA256: r.FileSHA256}
	if r.Item == "pass" {
		pass := r.pass
		s.Pass = &pass
	} else {
		s.CodeIDs = len(r.ids)
	}
	return s
}

// The parameters a pass or code statement binds, found in its own text: the projects and R of a
// pass, the window ids of a code read (its project, as a walk's, is infra7302ItemProject).
var (
	infra7302PassProjects  = regexp.MustCompile(`v\.project_key = any\(\$(\d+)::text\[\]\)`)
	infra7302PassRows      = regexp.MustCompile(`limit \$(\d+)::bigint \+ 1`)
	infra7302CodeIDs       = regexp.MustCompile(`v\.id = any\(\$(\d+)::text\[\]\)`)
	infra7302ArrayLiteral  = regexp.MustCompile(`project_key = ANY \('\{([^}]*)\}'::text\[\]\)`)
	infra7302ParamArray    = regexp.MustCompile(`project_key = ANY \(\$(\d+)`)
	infra7302ProjectUnnest = regexp.MustCompile(`unnest\(\$(\d+)::text\[\]\) as ([a-z_][a-z_0-9]*)\(project_key\)`)
	infra7302IDLiteral     = regexp.MustCompile(`(?:^|[^a-z_])id = ANY \('\{([^}]*)\}'::text\[\]\)`)
	infra7302IDParameter   = regexp.MustCompile(`(?:^|[^a-z_])id = ANY \(\$(\d+)`)
)

func infra7302Strings(value any) []string {
	switch v := value.(type) {
	case []string:
		return slices.Clone(v)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			out = append(out, fmt.Sprint(item))
		}
		return out
	}
	return nil
}

func infra7302Int(value any) (int64, bool) {
	switch v := value.(type) {
	case int64:
		return v, true
	case int:
		return int64(v), true
	case int32:
		return int64(v), true
	}
	return 0, false
}

// infra7302S2Read explains the traced statement before evaluating its saved plan and arguments.
func infra7302S2Read(ctx context.Context, t *testing.T, trace *infra7302Trace, database *store.Store, event *infra7302Event, item, filter string,
	expectedProjects []string, partitions infra7302S2Partitions, passes []infra7302S2Pass) infra7302S2Record {
	t.Helper()
	reading := trace.explain(ctx, database.Pool, event, item == "pass")
	return infra7302S2Evaluate(event, item, filter, expectedProjects, partitions, passes, reading)
}

func infra7302S2Evaluate(event *infra7302Event, item, filter string, expectedProjects []string,
	partitions infra7302S2Partitions, passes []infra7302S2Pass, reading infra7302Reading) infra7302S2Record {
	record := infra7302S2Record{Item: item, Conn: event.Conn, SQLSHA256: infra7302Hash(event.SQL), Statement: infra7302Show(event.SQL, event.Args), Reading: reading, Rules: map[string]string{}}
	_, record.Graph = infra7302Item(event.SQL)
	rule := func(name string, ok bool, detail string) {
		verdict := "pass: " + detail
		if !ok {
			verdict = "FAIL: " + detail
			record.Problems = append(record.Problems, fmt.Sprintf("%s statement (%s): %s: %s", item, record.SQLSHA256[:12], name, detail))
		}
		record.Rules[name] = verdict
	}
	if event.Err != "" {
		rule("traced statement ran", false, "the server's run of it ended with "+event.Err)
	}
	if record.Reading.Error != "" {
		rule("reading", false, record.Reading.Error)
		return record
	}
	nodes, err := infra7302Nodes(record.Reading.Plan)
	if err != nil {
		rule("reading", false, "the plan does not decode: "+err.Error())
		return record
	}
	seqOn := func(relation func(string) bool) []string {
		var scans []string
		for _, n := range nodes {
			if n.node.NodeType == "Seq Scan" && relation(n.node.Relation) && n.executed() {
				scans = append(scans, n.node.Relation)
			}
		}
		return scans
	}
	partitionScans := seqOn(func(r string) bool { return strings.HasPrefix(r, "meaning_vectors_p_") })
	rule("no sequential scan of a partition", len(partitionScans) == 0, fmt.Sprintf("sequential scans of %v", partitionScans))

	if item == "pass" {
		projectsArg, okProjects := infra7302Arg(event.SQL, infra7302PassProjects, event.Args)
		rowsArg, okRows := infra7302Arg(event.SQL, infra7302PassRows, event.Args)
		pass := infra7302S2Pass{Projects: infra7302Strings(projectsArg), Counts: map[string]int64{}, IDs: map[string][]string{}}
		pass.Rows, okRows = infra7302Int(rowsArg)
		if !okProjects || !okRows || len(pass.Projects) == 0 {
			rule("traced arguments", false, fmt.Sprintf("the pass's projects (%v) or R (%v) are not among its traced arguments", projectsArg, rowsArg))
			return record
		}
		rule("traced project scope", slices.Equal(pass.Projects, expectedProjects),
			fmt.Sprintf("the pass binds projects %v; the request searches %v", pass.Projects, expectedProjects))
		if len(record.Reading.Rows) != 1 || len(record.Reading.Rows[0]) != 2 {
			rule("answer", false, fmt.Sprintf("the pass answered %d rows, want one of its gate and its counts", len(record.Reading.Rows)))
			return record
		}
		var answer struct {
			Bounded  bool `json:"bounded"`
			Projects []struct {
				Project string   `json:"project"`
				Count   int64    `json:"count"`
				IDs     []string `json:"ids"`
			} `json:"projects"`
		}
		gate := record.Reading.Rows[0][0]
		rule("gate", gate == "true", "the pass's gate (every pass index valid, ready and live) read "+gate)
		if err := json.Unmarshal([]byte(record.Reading.Rows[0][1]), &answer); err != nil {
			rule("answer", false, "the pass's counts do not decode: "+err.Error())
			return record
		}
		pass.Bounded = answer.Bounded
		for _, p := range answer.Projects {
			pass.Counts[p.Project] = p.Count
			pass.IDs[p.Project] = p.IDs
		}
		record.pass = pass

		wanted := infra7302S2PassColumns[filter]
		issuesCTE := "CTE meaning_" + record.Graph + "_pass_issues"
		itemsCTE := "CTE meaning_" + record.Graph + "_pass_items"
		items := []string{issuesCTE, itemsCTE}
		unnestAliases := map[string][]string{
			issuesCTE: infra7302ProjectAliases(nodes, issuesCTE, event, expectedProjects),
			itemsCTE:  infra7302ProjectAliases(nodes, itemsCTE, event, expectedProjects),
		}
		var issueAliases []string
		issuesBound, issuesRead := true, false
		for _, n := range nodes {
			if n.under == issuesCTE && n.relation == "issues" && n.node.Index != "" {
				issuesRead = true
				issuesBound = issuesBound && strings.Contains(n.node.IndexCond, "status") &&
					infra7302BindsProjects(n.node.IndexCond, expectedProjects, event.Args, unnestAliases[issuesCTE])
			}
		}
		if issuesRead && issuesBound {
			for _, n := range nodes {
				if n.under == itemsCTE && "CTE "+n.node.CTE == issuesCTE {
					issueAliases = append(issueAliases, n.node.Alias)
				}
			}
		}
		var reads, tableScans, shapeProblems []string
		bindsAll := true
		used := map[string]bool{}
		for _, n := range nodes {
			if !slices.Contains(items, n.under) || (n.relation != "search_items" && n.relation != "issues") {
				continue
			}
			if n.node.NodeType == "Seq Scan" {
				tableScans = append(tableScans, n.node.Relation)
			}
			if n.node.Index == "" {
				continue
			}
			reads = append(reads, fmt.Sprintf("%s by %s on (%s), loops %g", n.node.NodeType, n.node.Index, n.node.IndexCond, n.node.ActualLoops))
			used[n.relation] = true
			aliases := slices.Concat(unnestAliases[n.under], issueAliases)
			if !infra7302BindsProjects(n.node.IndexCond, expectedProjects, event.Args, aliases) ||
				(n.relation == "search_items" && !infra7302KindBound(n.node.IndexCond, record.Graph)) {
				bindsAll = false
			}
			index, known := partitions.Indexes[n.node.Index]
			if !known && partitions.Indexes == nil {
				record.Gaps = append(record.Gaps, "no retained catalog proof for source index "+n.node.Index)
			} else {
				leading := []string{"project_key", "kind"}
				if n.relation == "issues" {
					leading = []string{"project_key", "status"}
				}
				if !known || index.Relation != n.relation || !index.leads(leading...) {
					bindsAll = false
				}
				if !known || index.Relation != n.relation || index.Method != "btree" || !index.leads(wanted[n.relation]...) {
					shapeProblems = append(shapeProblems, fmt.Sprintf("%s has catalog shape %s %v on %s", n.node.Index, index.Method, index.Keys, index.Relation))
				}
			}
			columns := wanted[n.relation]
			if len(columns) == 0 {
				shapeProblems = append(shapeProblems, n.node.Index+" reads "+n.relation+", which this filter's pass does not lead with")
				continue
			}
			column := columns[len(columns)-1]
			if strings.Contains(column, "author") {
				column = "author"
			}
			if !strings.Contains(n.node.IndexCond, column) {
				shapeProblems = append(shapeProblems, n.node.Index+" has no "+column+" index condition")
			}
		}
		usedAll := true
		for relation := range wanted {
			if !used[relation] {
				usedAll = false
			}
		}
		rule("pass index read binding project_key", len(reads) > 0 && bindsAll && usedAll && len(tableScans) == 0,
			fmt.Sprintf("reads %v; sequential scans %v; want each source index condition bound to searched projects %v", reads, tableScans, expectedProjects))
		rule("filter-specific source index shape", len(shapeProblems) == 0, fmt.Sprintf("spec source deviations %v; want %v; catalog recorded %t", shapeProblems, wanted, partitions.Indexes != nil))

		owners, others, unproved := infra7302OwnerReads(nodes, "CTE meaning_"+record.Graph+"_pass_windows", partitions, expectedProjects, record.Graph)
		record.Gaps = append(record.Gaps, unproved...)
		rule("windows by meaning_vectors_owner_idx", (len(owners) > 0 || pass.Bounded || len(unproved) > 0) && len(others) == 0,
			fmt.Sprintf("catalog-proved executed owner-index reads %v; rejected executed partition reads %v; unproved %v; bounded %t", owners, others, unproved, pass.Bounded))
		if len(others) == 0 && len(unproved) > 0 {
			record.Rules["windows by meaning_vectors_owner_idx"] = "GAP: " + strings.Join(unproved, "; ")
		}

		limits, read := infra7302S2LimitRows(nodes, record.Graph)
		stopped := read > pass.Rows
		eager := infra7302EagerReads(nodes, items, pass.Rows+1)
		record.Gaps = append(record.Gaps, eager...)
		rule("stops at R", limits && read <= pass.Rows+1 && stopped == pass.Bounded,
			fmt.Sprintf("limited output: %t; handed up %d rows at R %d; bounded %t; eager work beyond output bound %v; output alone proves no underlying-work bound", limits, read, pass.Rows, pass.Bounded, eager))
		if len(eager) > 0 && !strings.HasPrefix(record.Rules["stops at R"], "FAIL") {
			record.Rules["stops at R"] = "GAP: output limit holds, but " + strings.Join(eager, "; ")
		}
		return record
	}

	projectArg, okProject := infra7302Arg(event.SQL, infra7302ItemProject, event.Args)
	idsArg, okIDs := infra7302Arg(event.SQL, infra7302CodeIDs, event.Args)
	record.project, record.ids = fmt.Sprint(projectArg), infra7302Strings(idsArg)
	if !okProject || !okIDs {
		rule("traced arguments", false, "the code read's project or ids are not among its traced arguments")
		return record
	}
	rule("reads a searched project", slices.Contains(expectedProjects, record.project),
		fmt.Sprintf("the code read binds project %s; searched projects %v", record.project, expectedProjects))
	var returned []string
	found := false
	for _, pass := range slices.Backward(passes) {
		if ids, ok := pass.IDs[record.project]; ok {
			returned, found = ids, true
			break
		}
	}
	sortedIDs := slices.Sorted(slices.Values(record.ids))
	rule("reads the keys the pass returned", found && slices.Equal(sortedIDs, slices.Sorted(slices.Values(returned))),
		fmt.Sprintf("the code read binds %d window ids of %s; the traced pass returned %d for it (found %t)", len(record.ids), record.project, len(returned), found))
	keyed, others, unproved := infra7302CodeReads(nodes, "CTE meaning_"+record.Graph+"_code", partitions, record.project, record.Graph, record.ids, event.Args)
	record.Gaps = append(record.Gaps, unproved...)
	rule("codes by the partition's returned keys", (len(keyed) > 0 || len(unproved) > 0) && len(others) == 0,
		fmt.Sprintf("catalog-proved keyed reads %v; rejected reads %v; unproved %v", keyed, others, unproved))
	if len(others) == 0 && len(unproved) > 0 {
		record.Rules["codes by the partition's returned keys"] = "GAP: " + strings.Join(unproved, "; ")
	}
	rule("exact nearest top L", infra7302CodeTopL(nodes, record.Graph, event),
		"the code CTE limits a full Hamming-distance-plus-zero sort, then id, to its traced L")
	return record
}

func infra7302KindBound(cond, kind string) bool {
	return regexp.MustCompile(`(?:^|[^a-z_])kind = '` + regexp.QuoteMeta(kind) + `'::text(?:[^a-z_]|$)`).MatchString(cond)
}

func infra7302ProjectAliases(nodes []infra7302PlacedNode, cte string, event *infra7302Event, projects []string) []string {
	var scans []infra7302PlanNode
	for _, n := range nodes {
		if n.under == cte && n.node.NodeType == "Function Scan" && n.node.FunctionName == "unnest" {
			scans = append(scans, n.node)
		}
	}
	if len(scans) != 1 {
		return nil
	}
	for _, match := range infra7302ProjectUnnest.FindAllStringSubmatch(event.SQL, -1) {
		value, ok := infra7302Arg(match[0], infra7302ProjectUnnest, event.Args)
		if !ok || !slices.Equal(infra7302Strings(value), projects) {
			continue
		}
		alias := scans[0].Alias
		if alias != match[2] && !regexp.MustCompile(`^`+regexp.QuoteMeta(match[2])+`_\d+$`).MatchString(alias) {
			continue
		}
		if match := regexp.MustCompile(`unnest\('\{([^}]*)\}'::text\[\]\)`).FindStringSubmatch(scans[0].FunctionCall); match != nil {
			if !slices.Equal(strings.Split(match[1], ","), projects) {
				continue
			}
		} else if value, ok := infra7302Arg(scans[0].FunctionCall, regexp.MustCompile(`unnest\(\$(\d+)::text\[\]\)`), event.Args); !ok || !slices.Equal(infra7302Strings(value), projects) {
			continue
		}
		return []string{alias}
	}
	return nil
}

func infra7302PartitionIndex(index infra7302S2Index, project string, shapes ...[]string) bool {
	if index.PartitionOf != "meaning_vectors" || index.Method != "btree" ||
		index.PartitionBound != "FOR VALUES IN ('"+project+"')" {
		return false
	}
	return slices.ContainsFunc(shapes, func(shape []string) bool { return index.leads(shape...) })
}

func infra7302OwnerReads(nodes []infra7302PlacedNode, cte string, catalog infra7302S2Partitions, projects []string, graph string) (through, others, unproved []string) {
	partitions := infra7302Partitions(projects)
	for _, n := range nodes {
		if n.under != cte || !n.executed() || !strings.HasPrefix(n.relation, "meaning_vectors_p_") {
			continue
		}
		if n.node.Index == "" && n.node.Relation == "" {
			continue
		}
		if n.node.NodeType == "Bitmap Heap Scan" {
			continue
		}
		read := fmt.Sprintf("%s %s by %s on (%s), loops %g", n.node.NodeType, n.relation, n.node.Index, n.node.IndexCond, n.node.ActualLoops)
		if n.node.Index == "" || !slices.Contains(partitions, n.relation) ||
			!infra7302KindBound(n.node.IndexCond, graph+"_block") || !strings.Contains(n.node.IndexCond, "owner_id = ") {
			others = append(others, read)
			continue
		}
		index, known := catalog.Indexes[n.node.Index]
		if !known && catalog.Indexes == nil {
			unproved = append(unproved, "no retained catalog proof for owner read "+read)
			continue
		}
		at := slices.Index(partitions, n.relation)
		if index.Relation == n.relation && infra7302PartitionIndex(index, projects[at], []string{"kind", "owner_id"}) {
			through = append(through, read)
		} else {
			others = append(others, read)
		}
	}
	return through, others, unproved
}

func infra7302CodeReads(nodes []infra7302PlacedNode, cte string, catalog infra7302S2Partitions, project, graph string, ids []string, args []any) (through, others, unproved []string) {
	partition := "meaning_vectors_p_" + strings.ToLower(project)
	for _, n := range nodes {
		if n.under != cte || !n.executed() || !strings.HasPrefix(n.relation, "meaning_vectors_p_") {
			continue
		}
		if n.node.Index == "" && n.node.Relation == "" {
			continue
		}
		if n.node.NodeType == "Bitmap Heap Scan" {
			continue
		}
		read := fmt.Sprintf("%s %s by %s on (%s), loops %g", n.node.NodeType, n.relation, n.node.Index, n.node.IndexCond, n.node.ActualLoops)
		var bound []string
		if match := infra7302IDLiteral.FindStringSubmatch(n.node.IndexCond); match != nil {
			bound = strings.Split(match[1], ",")
			for at := range bound {
				bound[at] = strings.Trim(bound[at], `"`)
			}
		} else if value, ok := infra7302Arg(n.node.IndexCond, infra7302IDParameter, args); ok {
			bound = infra7302Strings(value)
		}
		if len(ids) == 0 || n.node.Index == "" || n.relation != partition || !infra7302KindBound(n.node.IndexCond, graph+"_block") ||
			!slices.Equal(slices.Sorted(slices.Values(bound)), slices.Sorted(slices.Values(ids))) {
			others = append(others, read)
			continue
		}
		index, known := catalog.Indexes[n.node.Index]
		if !known && catalog.Indexes == nil {
			unproved = append(unproved, "no retained catalog proof for keyed read "+read)
		} else if index.Relation == partition && infra7302PartitionIndex(index, project, []string{"kind", "id"}, []string{"project_key", "kind", "id"}) {
			through = append(through, read)
		} else {
			others = append(others, read)
		}
	}
	return through, others, unproved
}

func infra7302CodeTopL(nodes []infra7302PlacedNode, graph string, event *infra7302Event) bool {
	value, ok := infra7302Arg(event.SQL, regexp.MustCompile(`limit \$(\d+)\s*\n`), event.Args)
	limit, numeric := infra7302Int(value)
	if !ok || !numeric || limit <= 0 {
		return false
	}
	cte := "CTE meaning_" + graph + "_code"
	for _, n := range nodes {
		if n.node.Subplan != cte || n.node.NodeType != "Limit" || !n.executed() ||
			n.node.ActualRows > float64(limit) || len(n.node.Plans) != 1 {
			continue
		}
		order := n.node.Plans[0]
		if order.NodeType != "Sort" || len(order.SortKeys) != 2 {
			return false
		}
		distance := order.SortKeys[0]
		return strings.Contains(distance, graph+"_bits <~> ") &&
			strings.Contains(distance, "+ '0'::double precision") && !strings.Contains(distance, "DESC") &&
			(order.SortKeys[1] == "v.id" || order.SortKeys[1] == "id")
	}
	return false
}

func infra7302EagerReads(nodes []infra7302PlacedNode, ctes []string, rows int64) []string {
	var eager []string
	for _, n := range nodes {
		if !slices.Contains(ctes, n.under) || !n.executed() {
			continue
		}
		if n.node.NodeType == "Bitmap Index Scan" && (n.relation == "search_items" || n.relation == "issues") &&
			n.node.ActualRows*n.node.ActualLoops > float64(rows) {
			eager = append(eager, fmt.Sprintf("%s read %g index entries above R+1 %d before the output limit", n.node.Index, n.node.ActualRows*n.node.ActualLoops, rows))
		}
		if n.node.NodeType == "Sort" || n.node.NodeType == "Incremental Sort" {
			for _, child := range n.node.Plans {
				if child.ActualRows*child.ActualLoops > float64(rows) {
					eager = append(eager, fmt.Sprintf("%s consumed %g input rows above R+1 %d", n.node.NodeType, child.ActualRows*child.ActualLoops, rows))
				}
			}
		}
	}
	return eager
}

func infra7302BindsProjects(cond string, projects []string, args []any, issueAliases []string) bool {
	if m := infra7302ArrayLiteral.FindStringSubmatch(cond); m != nil {
		named := strings.Split(m[1], ",")
		for i := range named {
			named[i] = strings.Trim(named[i], `"`)
		}
		return slices.Equal(slices.Sorted(slices.Values(named)), slices.Sorted(slices.Values(projects)))
	}
	if len(projects) == 1 && strings.Contains(cond, "project_key = '"+projects[0]+"'::text") {
		return true
	}
	if value, ok := infra7302Arg(cond, infra7302ParamArray, args); ok {
		return slices.Equal(slices.Sorted(slices.Values(infra7302Strings(value))), slices.Sorted(slices.Values(projects)))
	}
	return slices.ContainsFunc(issueAliases, func(alias string) bool {
		return alias != "" && strings.Contains(cond, "project_key = "+alias+".project_key)")
	})
}

func TestInfra7302S2BindingProvenance(t *testing.T) {
	args := []any{[]string{"FFAR"}, []string{"FNEAR"}}
	for _, test := range []struct {
		name, cond string
		aliases    []string
		want       bool
	}{
		{"literal searched scope", "project_key = ANY ('{FFAR}'::text[])", nil, true},
		{"literal wrong scope", "project_key = ANY ('{FNEAR}'::text[])", nil, false},
		{"bound parameter", "project_key = ANY ($1)", nil, true},
		{"wrong parameter", "project_key = ANY ($2)", nil, false},
		{"missing parameter", "project_key = ANY ($3)", nil, false},
		{"bound issue alias", "(project_key = i_2.project_key)", []string{"i_2"}, true},
		{"unproved issue alias", "(project_key = i_2.project_key)", nil, false},
		{"different issue alias", "(project_key = i_3.project_key)", []string{"i_2"}, false},
		{"unbound source", "(kind = 'document'::text)", nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := infra7302BindsProjects(test.cond, []string{"FFAR"}, args, test.aliases); got != test.want {
				t.Errorf("binds searched projects = %t, want %t", got, test.want)
			}
		})
	}
}

func TestInfra7302S2RequiresCatalogShapeKindAndReturnedKeys(t *testing.T) {
	const cte = "CTE meaning_comment_code"
	const partition = "meaning_vectors_p_ffar"
	base := infra7302S2Index{Relation: partition, Method: "btree", Keys: []string{"kind", "id"},
		Valid: true, Ready: true, Live: true, PartitionOf: "meaning_vectors", PartitionBound: "FOR VALUES IN ('FFAR')"}
	for _, test := range []struct {
		name, kind, id string
		keys           []string
		ready          bool
		loops          float64
		wantGood       int
		wantBad        int
	}{
		{"renamed kind-id index", "comment_block", "a", []string{"kind", "id"}, true, 1, 1, 0},
		{"primary shape", "comment_block", "a", []string{"project_key", "kind", "id"}, true, 1, 1, 0},
		{"wrong shape", "comment_block", "a", []string{"id", "kind"}, true, 1, 0, 1},
		{"wrong kind", "document_block", "a", []string{"kind", "id"}, true, 1, 0, 1},
		{"wrong ids", "comment_block", "b", []string{"kind", "id"}, true, 1, 0, 1},
		{"not ready", "comment_block", "a", []string{"kind", "id"}, false, 1, 0, 1},
		{"never executed", "comment_block", "b", []string{"id", "kind"}, false, 0, 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			index := base
			index.Keys, index.Ready = test.keys, test.ready
			catalog := infra7302S2Partitions{Indexes: map[string]infra7302S2Index{"renamed": index}}
			nodes := []infra7302PlacedNode{{under: cte, relation: partition, node: infra7302PlanNode{
				NodeType: "Index Scan", Relation: partition, Index: "renamed", ActualLoops: test.loops,
				IndexCond: "(kind = '" + test.kind + "'::text) AND (id = ANY ('{" + test.id + "}'::text[]))",
			}}}
			good, bad, gaps := infra7302CodeReads(nodes, cte, catalog, "FFAR", "comment", []string{"a"}, nil)
			if len(good) != test.wantGood || len(bad) != test.wantBad || len(gaps) != 0 {
				t.Errorf("reads good/bad/gaps = %v / %v / %v, want %d / %d / 0", good, bad, gaps, test.wantGood, test.wantBad)
			}
		})
	}
	for _, mutate := range []func(*infra7302S2Index){
		func(index *infra7302S2Index) { index.Valid = false },
		func(index *infra7302S2Index) { index.Live = false },
		func(index *infra7302S2Index) { index.Method = "hnsw" },
		func(index *infra7302S2Index) { index.PartitionBound = "FOR VALUES IN ('FNEAR')" },
	} {
		index := base
		mutate(&index)
		if infra7302PartitionIndex(index, "FFAR", []string{"kind", "id"}) {
			t.Errorf("unusable or wrong-partition index accepted: %+v", index)
		}
	}
}

func TestInfra7302S2ProvesUnnestProjectCarrier(t *testing.T) {
	const cte = "CTE meaning_document_pass_items"
	for _, test := range []struct {
		name, alias, call string
		args              []any
		want              int
	}{
		{"traced literal carrier", "p", "unnest('{FFAR}'::text[])", []any{[]string{"FFAR"}}, 1},
		{"renamed carrier", "p_2", "unnest('{FFAR}'::text[])", []any{[]string{"FFAR"}}, 1},
		{"parameter carrier", "p", "unnest($1::text[])", []any{[]string{"FFAR"}}, 1},
		{"wrong traced scope", "p", "unnest('{FFAR}'::text[])", []any{[]string{"FNEAR"}}, 0},
		{"wrong plan scope", "p", "unnest('{FNEAR}'::text[])", []any{[]string{"FFAR"}}, 0},
		{"arbitrary alias", "other", "unnest('{FFAR}'::text[])", []any{[]string{"FFAR"}}, 0},
		{"unrecorded function argument", "p", "", []any{[]string{"FFAR"}}, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			event := &infra7302Event{SQL: "from unnest($1::text[]) as p(project_key)", Args: test.args}
			nodes := []infra7302PlacedNode{{under: cte, node: infra7302PlanNode{
				NodeType: "Function Scan", FunctionName: "unnest", FunctionCall: test.call, Alias: test.alias, ActualLoops: 1,
			}}}
			if got := infra7302ProjectAliases(nodes, cte, event, []string{"FFAR"}); len(got) != test.want {
				t.Errorf("proved aliases = %v, want %d", got, test.want)
			}
		})
	}
}

func TestInfra7302S2KeepsExactTopLAndReportsEagerWork(t *testing.T) {
	event := &infra7302Event{SQL: "limit $1\n", Args: []any{int64(2)}}
	sort := infra7302PlanNode{NodeType: "Sort", SortKeys: []string{
		"((v.comment_bits <~> '1'::bit(1024)) + '0'::double precision)", "v.id",
	}}
	nodes := []infra7302PlacedNode{{node: infra7302PlanNode{
		NodeType: "Limit", Subplan: "CTE meaning_comment_code", ActualLoops: 1, ActualRows: 2,
		Plans: []infra7302PlanNode{sort},
	}}}
	if !infra7302CodeTopL(nodes, "comment", event) {
		t.Fatal("exact nearest top L was rejected")
	}
	nodes[0].node.Plans[0].SortKeys = []string{"v.id"}
	if infra7302CodeTopL(nodes, "comment", event) {
		t.Fatal("a key-only order was accepted as nearest top L")
	}
	eager := []infra7302PlacedNode{{under: "items", relation: "search_items", node: infra7302PlanNode{
		NodeType: "Bitmap Index Scan", Index: "renamed", ActualLoops: 1, ActualRows: 83210,
	}}}
	if len(infra7302EagerReads(eager, []string{"items"}, 32408)) != 1 {
		t.Fatal("the output limit hid eager bitmap work")
	}
	eager[0].node.ActualLoops = 0
	if len(infra7302EagerReads(eager, []string{"items"}, 32408)) != 0 {
		t.Fatal("a bitmap node that never ran was counted as eager work")
	}
}

func TestInfra7302S2AttributesBitmapSourcesAndExecutedWindows(t *testing.T) {
	plan := json.RawMessage(`[{"Plan":{"Node Type":"Result","Plans":[
		{"Node Type":"Limit","Subplan Name":"CTE meaning_document_pass_items","Actual Loops":1,"Plans":[
			{"Node Type":"Bitmap Heap Scan","Relation Name":"search_items","Actual Loops":1,"Plans":[
				{"Node Type":"Bitmap Index Scan","Index Name":"search_items_search","Actual Loops":1}]},
			{"Node Type":"Index Only Scan","Relation Name":"artifacts","Index Name":"artifacts_pkey","Actual Loops":1}]},
		{"Node Type":"Result","Subplan Name":"CTE meaning_document_pass_windows","Actual Loops":1,"Plans":[
			{"Node Type":"Seq Scan","Relation Name":"meaning_vectors_p_ffar","Actual Loops":0},
			{"Node Type":"Seq Scan","Relation Name":"meaning_vectors_p_fnear","Actual Loops":1}]}]}}]`)
	nodes, err := infra7302Nodes(plan)
	if err != nil {
		t.Fatal(err)
	}
	source := slices.IndexFunc(nodes, func(n infra7302PlacedNode) bool { return n.node.Index == "search_items_search" })
	if source < 0 || nodes[source].relation != "search_items" {
		t.Fatal("the bitmap index read lost its heap relation")
	}
	through, others, _ := infra7302OwnerReads(nodes, "CTE meaning_document_pass_windows", infra7302S2Partitions{},
		[]string{"FFAR", "FNEAR"}, "document")
	if len(through) != 0 || len(others) != 1 || !strings.Contains(others[0], "meaning_vectors_p_fnear") {
		t.Errorf("partition reads = %v / %v; want only the executed sequential scan rejected", through, others)
	}
}

func TestInfra7302S2RetainedPlans(t *testing.T) {
	root := os.Getenv("INFRA7302_S2_RETAINED")
	if root == "" {
		t.Skip("INFRA7302_S2_RETAINED names a retained s2 directory")
	}
	var partitions infra7302S2Partitions
	if data, err := os.ReadFile(root + "/catalog.json"); err == nil {
		if err := json.Unmarshal(data, &partitions); err != nil {
			t.Fatal(err)
		}
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	files, err := os.ReadDir(root + "/statements")
	if err != nil {
		t.Fatal(err)
	}
	passes := map[string][]infra7302S2Pass{}
	read := 0
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(root + "/statements/" + file.Name())
		if err != nil {
			t.Fatal(err)
		}
		var retained infra7302S2Record
		if err := json.Unmarshal(data, &retained); err != nil {
			t.Fatal(err)
		}
		if infra7302Hash(retained.Statement.SQL) != retained.SQLSHA256 {
			t.Fatalf("%s: statement hash differs from its record", file.Name())
		}
		event := &infra7302Event{Conn: retained.Conn, SQL: retained.Statement.SQL}
		for _, raw := range retained.Statement.Args {
			var value any
			if err := json.Unmarshal(raw, &value); err != nil {
				t.Fatal(err)
			}
			if number, ok := value.(float64); ok {
				value = int64(number)
			}
			event.Args = append(event.Args, value)
		}
		parts := strings.Split(retained.Request, ", ")
		if len(parts) != 3 {
			t.Fatalf("%s: unknown request label %q", file.Name(), retained.Request)
		}
		filter, _, _ := strings.Cut(parts[1], " ")
		expectedProjects := []string{filteredFar}
		switch parts[2] {
		case "every project":
			expectedProjects = slices.Sorted(slices.Values(filteredReader.Sees))
		case "one project":
		default:
			t.Fatalf("%s: unknown request scope %q", file.Name(), parts[2])
		}
		record := infra7302S2Evaluate(event, retained.Item, filter, expectedProjects, partitions, passes[retained.Request], retained.Reading)
		if retained.Item == "pass" {
			passes[retained.Request] = append(passes[retained.Request], record.pass)
		}
		read++
		t.Logf("%s: %s", file.Name(), infra7302Verdict(record.Problems))
		for _, gap := range record.Gaps {
			t.Errorf("%s: unproved measurement: %s", file.Name(), gap)
		}
		for _, problem := range record.Problems {
			t.Errorf("%s: %s", file.Name(), problem)
		}
	}
	if read == 0 {
		t.Fatal("the retained directory holds no statement records")
	}
}

func infra7302Partitions(projects []string) []string {
	out := make([]string, len(projects))
	for i, project := range projects {
		out[i] = "meaning_vectors_p_" + strings.ToLower(project)
	}
	return out
}

// infra7302S2LimitRows reads the pass's item CTEs (meaning_<kind>_pass_issues and _items): whether
// each is under a Limit, and how many rows they handed up together.
func infra7302S2LimitRows(nodes []infra7302PlacedNode, graph string) (bool, int64) {
	limited := true
	var read int64
	found := false
	for _, cte := range []string{"CTE meaning_" + graph + "_pass_issues", "CTE meaning_" + graph + "_pass_items"} {
		at := slices.IndexFunc(nodes, func(n infra7302PlacedNode) bool { return n.node.Subplan == cte })
		if at < 0 {
			continue
		}
		found = true
		top := nodes[at].node
		if top.NodeType != "Limit" {
			limited = false
		}
		read += int64(top.ActualRows * max(top.ActualLoops, 1))
	}
	return found && limited, read
}

// infra7302S2Expect holds a search's statements to its value: an exact value's pass completes
// within R and a code read follows for each project it counted windows of; a bounded value's pass
// stops at R and no code read follows.
func infra7302S2Expect(expect string, passes []infra7302S2Pass, statements []infra7302S2Summary) []string {
	var problems []string
	if len(passes) != 1 {
		return append(problems, fmt.Sprintf("the search sent %d pass statements of its kind, want 1", len(passes)))
	}
	pass := passes[0]
	var codes []string
	for _, s := range statements {
		if s.Item == "code" {
			codes = append(codes, s.Project)
		}
	}
	switch expect {
	case "exact":
		if pass.Bounded {
			problems = append(problems, fmt.Sprintf("the pass stopped at R %d, want an exact value's complete count", pass.Rows))
		}
		for project, count := range pass.Counts {
			if count > 0 && !slices.Contains(codes, project) {
				problems = append(problems, fmt.Sprintf("the pass counted %d windows of %s and no code read of it followed", count, project))
			}
		}
		if len(codes) == 0 {
			problems = append(problems, "no code read followed the pass, so no exact read's plan is read")
		}
	case "bounded":
		if !pass.Bounded {
			problems = append(problems, fmt.Sprintf("the pass completed within R %d, want a bounded value's stop at R", pass.Rows))
		}
		if len(codes) != 0 {
			problems = append(problems, fmt.Sprintf("code reads of %v followed a pass that stopped at R", codes))
		}
	}
	return problems
}

type infra7302S2Index struct {
	Relation       string   `json:"relation"`
	Method         string   `json:"method"`
	Keys           []string `json:"keys"`
	Valid          bool     `json:"valid"`
	Ready          bool     `json:"ready"`
	Live           bool     `json:"live"`
	Predicate      string   `json:"predicate"`
	PartitionOf    string   `json:"partition_of"`
	PartitionBound string   `json:"partition_bound"`
}

type infra7302S2Partitions struct {
	Indexes map[string]infra7302S2Index `json:"indexes"`
}

func (index infra7302S2Index) leads(columns ...string) bool {
	if !index.Valid || !index.Ready || !index.Live || index.Predicate != "" || len(index.Keys) < len(columns) {
		return false
	}
	for at, column := range columns {
		if infra7302IndexColumn(index.Keys[at]) != infra7302IndexColumn(column) {
			return false
		}
	}
	return true
}

func infra7302IndexColumn(column string) string {
	return strings.Trim(strings.ReplaceAll(column, " ", ""), "()")
}

func infra7302S2PartitionIndexes(t *testing.T, database *store.Store) infra7302S2Partitions {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select i.relname, c.relname, am.amname,
		       array(select pg_get_indexdef(x.indexrelid, n, true) from generate_series(1, x.indnkeyatts) n order by n),
		       x.indisvalid, x.indisready, x.indislive, coalesce(pg_get_expr(x.indpred, x.indrelid), ''),
		       coalesce(p.relname, ''), coalesce(pg_get_expr(c.relpartbound, c.oid), '')
		  from pg_index x
		  join pg_class i on i.oid = x.indexrelid
		  join pg_class c on c.oid = x.indrelid
		  join pg_namespace ns on ns.oid = c.relnamespace
		  join pg_am am on am.oid = i.relam
		  left join pg_inherits h on h.inhrelid = c.oid
		  left join pg_class p on p.oid = h.inhparent
		 where ns.nspname = 'public' and (c.relname in ('search_items', 'issues') or p.oid = to_regclass('public.meaning_vectors'))
		 order by i.relname`)
	if err != nil {
		t.Fatalf("read the source and partition index catalog: %v", err)
	}
	defer rows.Close()
	out := infra7302S2Partitions{Indexes: map[string]infra7302S2Index{}}
	for rows.Next() {
		var name string
		var index infra7302S2Index
		if err := rows.Scan(&name, &index.Relation, &index.Method, &index.Keys, &index.Valid, &index.Ready,
			&index.Live, &index.Predicate, &index.PartitionOf, &index.PartitionBound); err != nil {
			t.Fatalf("read an index's catalog shape: %v", err)
		}
		out.Indexes[name] = index
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the index catalog: %v", err)
	}
	return out
}

// The synthetic rows, as fixture.sql draws them: infra7302_hash is fixture_hash, so a database
// built twice holds the same rows. Every synthetic author, status and written time is one a filter
// value of infra7302S2Values passes or fails as that list says: one percent bob, twenty carol;
// one percent of the issues backlog, twenty todo; one percent written in 2001, the rest in 2000.
// Each synthetic window has a copy in its project's partition and an embeddings row with no vector,
// so a pass probes it as it probes a production window and counts none of them: the counted windows
// are the fixture's own.
const infra7302S2Setup = `
create function public.infra7302_hash(p_salt int, p_n bigint) returns int language sql immutable parallel safe
  as $$ select hashint8(p_n * 1000003 + p_salt) & 2147483647 $$;
create table public.infra7302_pool as
  select n, (select ('[' || string_agg(case when hashint8(n * 7919 + d) & 1 = 0 then '0.03' else '-0.03' end, ',') || ']')
               from generate_series(1, 1536) d)::halfvec(1536) as embedding
    from generate_series(0, 63) n;
create table public.infra7302_docs as
  select s.project, g::bigint as n, md5('infra7302-doc-' || s.project || '-' || g)::uuid as id,
         s.project || '-' || (100000 + 1 + public.infra7302_hash(3, g + s.salt) % s.issues) as issue_key,
         case when public.infra7302_hash(4, g + s.salt) % 100 < 1 then 'bob'
              when public.infra7302_hash(4, g + s.salt) % 100 < 21 then 'carol'
              else 'author-' || public.infra7302_hash(5, g + s.salt) % 400 end as author,
         case when public.infra7302_hash(6, g + s.salt) % 100 < 1
              then timestamptz '2001-06-01T00:00:00Z' + (public.infra7302_hash(7, g + s.salt) % 86400) * interval '1 second'
              else timestamptz '2000-01-02T00:00:00Z' + (public.infra7302_hash(7, g + s.salt) % (360 * 86400)) * interval '1 second' end as written,
         1 + public.infra7302_hash(8, g + s.salt) % s.doc_max + (public.infra7302_hash(9, g + s.salt) % 100 < s.doc_extra)::int as windows
    from public.infra7302_shape s, generate_series(1, s.documents) g;
create table public.infra7302_comments as
  select s.project, g::bigint as n, md5('infra7302-comment-' || s.project || '-' || g)::uuid as id,
         s.project || '-' || (100000 + 1 + public.infra7302_hash(13, g + s.salt) % s.issues) as issue_key,
         case when public.infra7302_hash(14, g + s.salt) % 100 < 1 then 'bob'
              when public.infra7302_hash(14, g + s.salt) % 100 < 21 then 'carol'
              else 'author-' || public.infra7302_hash(15, g + s.salt) % 400 end as author,
         case when public.infra7302_hash(16, g + s.salt) % 100 < 1
              then timestamptz '2001-06-01T00:00:00Z' + (public.infra7302_hash(17, g + s.salt) % 86400) * interval '1 second'
              else timestamptz '2000-01-02T00:00:00Z' + (public.infra7302_hash(17, g + s.salt) % (360 * 86400)) * interval '1 second' end as written,
         1 + public.infra7302_hash(18, g + s.salt) % s.comment_max + (public.infra7302_hash(19, g + s.salt) % 100 < s.comment_extra)::int as windows
    from public.infra7302_shape s, generate_series(1, s.comments) g;
`

const infra7302S2Owners = `
insert into issues (key, project_key, number, title, status, created_by, created_at, updated_at, rank)
select s.project || '-' || (100000 + g), s.project, 100000 + g, 'Background issue ' || g,
       case when public.infra7302_hash(1, g + s.salt) % 100 < 1 then 'backlog'
            when public.infra7302_hash(1, g + s.salt) % 100 < 21 then 'todo'
            else (array['in_progress', 'testing', 'done', 'retro', 'triage'])[1 + public.infra7302_hash(2, g + s.salt) % 5] end,
       '{"kind":"user","id":"alice"}', timestamptz '2000-01-01T00:00:00Z', timestamptz '2000-01-01T00:00:00Z', 'U' || lpad(g::text, 8, '0')
  from public.infra7302_shape s, generate_series(1, s.issues) g;
insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at, ref_key)
select id, issue_key, project, 'bg-' || n || '.md', 'bg-' || n || '.md', 'doc', jsonb_build_object('kind', 'user', 'id', author), written,
       issue_key || '/bg-' || n || '.md'
  from public.infra7302_docs;
insert into document_search (artifact_id, number, created_at, search)
select id, 1, written, to_tsvector('simple', 'background document') from public.infra7302_docs;
insert into comments (id, issue_key, author, body, created_at)
select id, issue_key, jsonb_build_object('kind', 'user', 'id', author), 'background comment', written from public.infra7302_comments;
insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
select 'document', id::text, project, issue_key, jsonb_build_object('kind', 'user', 'id', author), written,
       'artifact', issue_key || '/bg-' || n || '.md', 'bg-' || n || '.md', 'background document', to_tsvector('simple', 'background document')
  from public.infra7302_docs;
insert into search_items (kind, id, project_key, issue_key, author, written_at, node_kind, node_id, name, text, search)
select 'comment', id::text, project, issue_key, jsonb_build_object('kind', 'user', 'id', author), written,
       'comment', id::text, '', 'background comment', to_tsvector('simple', 'background comment')
  from public.infra7302_comments;
`

// infra7302S2Windows writes the windows of the owners whose number is $1 modulo $2, of model $3.
const infra7302S2Windows = `
insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
select d.project, 'document_block', d.id::text || '#bg' || w, d.id::text, 'user', $3, p.embedding
  from public.infra7302_docs d cross join generate_series(1, d.windows) w
  join public.infra7302_pool p on p.n = public.infra7302_hash(20, d.n * 100 + w) % 64
 where d.n % $2 = $1;
insert into embeddings (kind, id, text_snapshot, content_hash, model, dead, dead_model, covers, project_key)
select 'document_block', d.id::text || '#bg' || w, '', 'h', null, true, $3, '{}', d.project
  from public.infra7302_docs d cross join generate_series(1, d.windows) w
 where d.n % $2 = $1;
insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
select c.project, 'comment_block', 'comment/' || c.id::text || '#bg' || w, c.id::text, 'user', $3, p.embedding
  from public.infra7302_comments c cross join generate_series(1, c.windows) w
  join public.infra7302_pool p on p.n = public.infra7302_hash(21, c.n * 100 + w) % 64
 where c.n % $2 = $1;
insert into embeddings (kind, id, text_snapshot, content_hash, model, dead, dead_model, covers, project_key)
select 'comment_block', 'comment/' || c.id::text || '#bg' || w, '', 'h', null, true, $3, '{}', c.project
  from public.infra7302_comments c cross join generate_series(1, c.windows) w
 where c.n % $2 = $1;
`

const infra7302S2Cleanup = `
drop table public.infra7302_pool, public.infra7302_docs, public.infra7302_comments, public.infra7302_shape;
drop function public.infra7302_hash(int, bigint);
`

// infra7302S2FillSessions is how many sessions write the windows at once.
const infra7302S2FillSessions = 4

// infra7302S2Fill writes shapes' synthetic rows beside the fixture's own. It writes with the
// replication role, so no trigger queues a row, copies a vector or counts a word, and drops first
// the search indexes BuildSearchIndexes builds (which it builds again after, as a boot does) and
// the document and comment graphs of the shapes' partitions (which no reading here walks: a pass and
// its code read read no graph, and a bounded value's walk is left out, marked graph_missing).
func infra7302S2Fill(t *testing.T, database *store.Store, shapes []infra7302S2Shape) {
	t.Helper()
	ctx := t.Context()
	session := func(name string) *infra7302Session {
		conn, err := database.Pool.Dedicated(ctx, name)
		if err != nil {
			t.Fatalf("open a fill session: %v", err)
		}
		s := &infra7302Session{t: t, conn: conn}
		s.exec("the replication role", `set session_replication_role = replica`)
		s.exec("no statement bound", `set statement_timeout = 0`)
		return s
	}
	main := session("infra7302-s2-fill")
	defer main.close()
	var model string
	if err := main.conn.QueryRow(ctx, `select model from meaning_vectors limit 1`).Scan(&model); err != nil {
		t.Fatalf("read the fixture's model: %v", err)
	}
	for _, index := range store.SearchIndexes() {
		main.exec("drop "+index.Name, `drop index if exists public.`+index.Name)
	}
	for _, shape := range shapes {
		for _, kind := range []string{"document", "comment"} {
			main.exec("drop a graph", `drop index if exists public.`+store.MeaningGraphName("meaning_vectors_p_"+strings.ToLower(shape.project), kind))
		}
	}
	main.exec("the shapes", `create table public.infra7302_shape (project text, issues int, documents int, comments int,
		doc_max int, doc_extra int, comment_max int, comment_extra int, salt int)`)
	for _, s := range shapes {
		main.exec("a shape", `insert into public.infra7302_shape values ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
			s.project, s.issues, s.documents, s.comments, s.docMax, s.docExtra, s.commentMax, s.commentExtra, s.salt)
	}
	main.exec("the synthetic owners' draw", infra7302S2Setup)
	main.exec("the synthetic owners and items", infra7302S2Owners)
	group, groupCtx := errgroup.WithContext(ctx)
	for k := range infra7302S2FillSessions {
		group.Go(func() error {
			conn, err := database.Pool.Dedicated(groupCtx, fmt.Sprintf("infra7302-s2-windows-%d", k))
			if err != nil {
				return err
			}
			defer func() { _ = conn.Close(context.WithoutCancel(groupCtx)) }()
			for _, statement := range []string{`set session_replication_role = replica`, `set statement_timeout = 0`} {
				if _, err := conn.Exec(groupCtx, statement); err != nil {
					return err
				}
			}
			for _, statement := range strings.Split(strings.TrimSpace(infra7302S2Windows), ";\n") {
				if _, err := conn.Exec(groupCtx, statement, k, infra7302S2FillSessions, model); err != nil {
					return fmt.Errorf("windows %d of %d: %w", k, infra7302S2FillSessions, err)
				}
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		t.Fatalf("write the synthetic windows: %v", err)
	}
	main.exec("drop the draw", infra7302S2Cleanup)
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("build the search indexes again: %v", err)
	}
	for _, table := range []string{"issues", "artifacts", "document_search", "comments", "search_items", "embeddings", "meaning_vectors"} {
		main.exec("vacuum analyze "+table, `vacuum analyze public.`+table)
	}
}

// infra7302Session is one fill connection of its own, outside the pool.
type infra7302Session struct {
	t    *testing.T
	conn *pgx.Conn
}

func (s *infra7302Session) exec(what, sql string, args ...any) {
	s.t.Helper()
	if _, err := s.conn.Exec(s.t.Context(), sql, args...); err != nil {
		s.t.Fatalf("%s: %v", what, err)
	}
}

func (s *infra7302Session) close() {
	_ = s.conn.Close(context.WithoutCancel(s.t.Context()))
}

// infra7302S2Census is the fixture as the post shows it: the rows of each table the statements
// read, by project and kind where they hold one, and, for each value of infra7302S2Values, the
// items of each kind and project it passes, which R is set against.
func infra7302S2Census(t *testing.T, database *store.Store, scale string, built time.Duration) map[string]any {
	t.Helper()
	census := map[string]any{"scale": scale, "built_seconds": built.Seconds()}
	read := func(name, sql string, args ...any) {
		var text string
		if err := database.Pool.QueryRow(t.Context(), sql, args...).Scan(&text); err != nil {
			t.Fatalf("census %s: %v", name, err)
		}
		census[name] = json.RawMessage(text)
	}
	read("meaning_vectors", `select coalesce(jsonb_object_agg(project_key || ' ' || kind, n), '{}')::text
		from (select project_key, kind, count(*) as n from meaning_vectors group by 1, 2) c`)
	read("search_items", `select coalesce(jsonb_object_agg(coalesce(project_key, '') || ' ' || kind, n), '{}')::text
		from (select project_key, kind, count(*) as n from search_items group by 1, 2) c`)
	read("tables", `select jsonb_object_agg(relname, jsonb_build_object('rows', n_live_tup, 'bytes', pg_total_relation_size(relid)))::text
		from pg_stat_user_tables where relname in ('issues', 'artifacts', 'document_search', 'comments', 'search_items', 'embeddings')
		   or relname like 'meaning_vectors_p_%'`)
	for _, value := range infra7302S2Values {
		for _, side := range []string{value.exact, value.bounded} {
			var test string
			switch value.filter {
			case "author":
				test = `s.author ->> 'id' = $1`
			case "status":
				test = `exists (select 1 from issues i where i.key = s.issue_key and i.status = $1)`
			default:
				test = `s.written_at >= $1::timestamptz`
			}
			read(value.filter+"="+side, `select coalesce(jsonb_object_agg(project_key || ' ' || kind, n), '{}')::text
				from (select s.project_key, s.kind, count(*) as n from search_items s
				       where s.kind in ('document', 'comment') and `+test+` group by 1, 2) c`, side)
		}
	}
	return census
}

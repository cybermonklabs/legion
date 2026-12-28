//go:build measure && speed

package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	// speedListSet names the fixed list among the sets of answers (speed_answers.py's LIST).
	speedListSet = "list"
	// speedListBound is each limit of a server's own on the list's requests, whose answers are
	// compared and not timed: main's search at a past time, or its related check, can be over the
	// limit it serves with on the full seed, and a cut answer compares with nothing.
	speedListBound = 5 * time.Minute
	// speedListAsks is how often main is asked a request that it answers failed or degraded.
	speedListAsks = 3
)

// speedWindow is a stored window whose vector a text is given.
type speedWindow struct {
	Kind string `json:"window_kind"`
	ID   string `json:"window_id"`
}

// speedList is what the driver chose on the seed for the fixed list (speed-list.sql): the largest
// project and a small one, the value of each filter, the past time, the texts of the searches, and
// the items of the related check.
type speedList struct {
	Projects []string `json:"projects"`
	Status   string   `json:"status"`
	Author   string   `json:"author"`
	Since    string   `json:"since"`
	Until    string   `json:"until"`
	AsOf     string   `json:"as_of"`
	Texts    []struct {
		Text     string `json:"text"`
		Wordless bool   `json:"wordless"`
		speedWindow
	} `json:"texts"`
	Related []struct {
		Project string `json:"project"`
		Text    string `json:"text"`
		speedWindow
	} `json:"related"`
}

func readSpeedList(t *testing.T) speedList {
	t.Helper()
	var list speedList
	readSpeedFile(t, speedListEnv, &list)
	if len(list.Projects) != 2 || list.Status == "" || list.Author == "" || list.Since == "" || list.Until == "" || list.AsOf == "" ||
		len(list.Texts) == 0 || len(list.Related) == 0 {
		t.Fatalf("%s names no two projects, value of each filter, past time, text or item: %+v", speedListEnv, list)
	}
	return list
}

// speedListForm is one form of the list's searches: what the judge calls it, its request without
// the text, and the shape that main's record of it names, which shows that main sent the statement
// the form is there for.
type speedListForm struct {
	speedForm
	path  string
	query url.Values
	shape string
}

func (f speedListForm) target(text string) string {
	query := url.Values{"q": {text}}
	for name, values := range f.query {
		query[name] = values
	}
	return f.path + "?" + query.Encode()
}

// forms is each form of the list, which between them send every statement that main's search by
// meaning can choose once the indexes and the project keys' fill are done: in every project, one and
// several; with no filter and with each; for all kinds and for each kind alone; and at a past time,
// for which main has no several projects and no end of a date window. The keyword search has the
// same forms but those of a kind alone. A search of the present goes to v2's route, which alone
// takes several projects and that end, and one of the past to v1's, which alone takes a past time.
func (l speedList) forms() []speedListForm {
	type narrowing struct{ name, present, past, value, shape string }
	narrowings := []narrowing{
		{},
		{name: "status", present: "status", past: "status", value: l.Status, shape: searchShapeMeaningJoined},
		{name: "author", present: "author", past: "author", value: l.Author, shape: searchShapeMeaningJoined},
		{name: "since", present: "from", past: "updated_since", value: l.Since, shape: searchShapeMeaningJoined},
		{name: "until", present: "to", value: l.Until, shape: searchShapeMeaningJoined},
	}
	for _, kind := range searchIndexedKinds {
		narrowings = append(narrowings, narrowing{name: "kind " + kind, present: "kind", past: "kind", value: kind})
	}
	scopes := []struct {
		name          string
		projects      []string
		present, past string
	}{
		{"every project", nil, searchShapeMeaningEvery, searchShapeMeaningAsOf},
		{"one project", l.Projects[:1], searchShapeMeaningScoped, searchShapeMeaningAsOfScoped},
		{"several projects", l.Projects, searchShapeMeaningScoped, ""},
	}
	var forms []speedListForm
	for _, keywords := range []bool{false, true} {
		for _, scope := range scopes {
			for _, narrowed := range narrowings {
				alone := narrowed.present == "kind"
				if keywords && alone {
					continue
				}
				add := func(name, path, parameter, shape string, query url.Values) {
					if parameter != "" {
						name += ", " + narrowed.name
						query.Set(parameter, narrowed.value)
					}
					if keywords {
						query.Set("keywords_only", "true")
						shape = searchShapeKeyword
					}
					if len(scope.projects) > 0 {
						query["project"] = scope.projects
					}
					forms = append(forms, speedListForm{speedForm{keywords, presentIndexScope{Name: name}}, path, query, shape})
				}
				shape := scope.present
				if narrowed.shape != "" {
					shape = narrowed.shape
				}
				add(scope.name, "/api/v2/search-results", narrowed.present, shape, url.Values{})
				if scope.past == "" || narrowed.present != "" && narrowed.past == "" {
					continue
				}
				shape = scope.past
				if alone && (narrowed.value == "document" || narrowed.value == "comment") {
					shape = searchShapeKeyword
				}
				add(scope.name+" at a past time", "/api/v1/search/results", narrowed.past, shape, url.Values{"as_of": {l.AsOf}})
			}
		}
	}
	return forms
}

// texts is the texts form is sent with: every one, but for the keyword search those that an item
// holds a word of.
func (l speedList) texts(form speedListForm) []speedGiven {
	var texts []speedGiven
	for _, one := range l.Texts {
		if !form.keywords || !one.Wordless {
			texts = append(texts, speedGiven{Text: one.Text, Wordless: one.Wordless})
		}
	}
	return texts
}

// requests is every request of the list in the order an arm is sent them, and each window whose
// vector a text is given.
func (l speedList) requests() []string {
	var requests []string
	for _, form := range l.forms() {
		for _, text := range l.texts(form) {
			requests = append(requests, form.target(text.Text))
		}
	}
	for _, item := range l.Related {
		requests = append(requests, fmt.Sprintf("the related check of %q in %s with the vector of %s", item.Text, item.Project, item.ID))
	}
	for _, text := range l.Texts {
		if text.ID != "" {
			requests = append(requests, fmt.Sprintf("%q has the vector of %s", text.Text, text.ID))
		}
	}
	return requests
}

// vectors gives each text of the list the vector of the window it names, or one of its own among the
// stored ones (speedStoredVectors).
func (l speedList) vectors(t *testing.T, conn *pgx.Conn, model string) map[string][]float32 {
	t.Helper()
	var without []string
	windows := map[string]speedWindow{}
	for _, text := range l.Texts {
		if text.ID == "" {
			without = append(without, text.Text)
			continue
		}
		windows[text.Text] = text.speedWindow
	}
	for _, item := range l.Related {
		windows[strings.TrimSpace(item.Text)] = item.speedWindow
	}
	vectors := speedStoredVectors(t, context.Background(), conn, model, without)
	for text, window := range windows {
		vectors[text] = speedWindowVector(t, conn, model, window)
	}
	return vectors
}

func speedWindowVector(t *testing.T, conn *pgx.Conn, model string, window speedWindow) []float32 {
	t.Helper()
	var vector []float32
	if err := conn.QueryRow(context.Background(), `select embedding::real[] from embeddings where kind = $1 and id = $2 and model = $3`,
		window.Kind, window.ID, model).Scan(&vector); err != nil {
		t.Fatalf("read the vector of the %s %s: %v", window.Kind, window.ID, err)
	}
	return vector
}

// TestSearchSpeedAnswersTheList sends one arm the fixed list and writes its answers, which
// speed_answers.py compares with main's. Each build answers through its own routes, so each runs its
// own page statement. The embedder does not wait, and the server's own limits are speedListBound,
// since nothing is timed; main is asked again where it answers failed or degraded. It fails where a
// record of main's names another shape than the form's, since the list would then lack a statement.
//
// Each request is sent alone and names how often it scanned the graph of each of the three kinds
// that main's statement can walk, since equal answers show main's statement only where it walked.
//
// The related check's keyword half differs between the builds on purpose, so its statements are
// compared and not its answer: the ones the server sent are run again on the same rows, with the
// values it bound and the settings of its transaction (speedServer.related).
func TestSearchSpeedAnswersTheList(t *testing.T) {
	benchtime.Timing(t, os.Getenv(benchtime.TimingEnv))
	subjects, list := readPresentIndexSubjects(t, os.Getenv(presentIndexSubjectsEnv)), readSpeedList(t)
	databaseURL := os.Getenv(benchtime.DatabaseURLEnv)
	runner := benchtime.Open(t, databaseURL)
	tracer := &presentIndexTracer{settings: map[*pgx.Conn][]presentIndexSent{}}
	database := storetest.Reopened(t, benchtime.OpenStore(t, databaseURL), func(config *pgxpool.Config) {
		tracer.next = config.ConnConfig.Tracer
		config.ConnConfig.Tracer = tracer
	})
	embedder := speedEmbedder{identity: runner.Subjects().EmbeddingModel, waits: &atomic.Bool{}}
	embedder.vectors = list.vectors(t, runner.Conn(), embedder.identity)
	server := newSpeedServer(t, database, subjects, embedder, embedder)
	server.served.searchBound, server.served.suggestionTimeout = speedListBound, speedListBound
	server.served.meaningBound, server.served.crossProjectWait = speedListBound, speedListBound
	conn := presentIndexExplainer(t, context.Background(), databaseURL)
	scans := speedScans{database: database, conn: runner.Conn(), rerun: conn}
	scans.sees(t)
	scansBefore := speedIndexScans(t, runner.Conn())

	write, requestsSHA256 := openSpeedAnswers(t, speedListSet, server.arm), presentIndexHash(strings.Join(list.requests(), "\n"))
	for _, form := range list.forms() {
		t.Logf("PHASE %s in %s", form.name(), form.scope.Name)
		answers := speedAnswers{Arm: server.arm, Set: speedListSet, Search: form.name(), Scope: form.scope.Name, RequestsSHA256: requestsSHA256}
		for _, text := range list.texts(form) {
			target := form.target(text.Text)
			var answer speedAnswer
			ask := func() { answer = server.ask(t, target) }
			graphs := scans.walked(t, ask)
			for asked := 1; answer.mark != "" && server.arm == speedArmMain && asked < speedListAsks; asked++ {
				t.Logf("main answered %s %s; asking again", target, answer.mark)
				graphs = scans.walked(t, ask)
			}
			if server.arm == speedArmMain && answer.mark == "" && answer.record.Shape != form.shape {
				t.Errorf("%s in %s: main's record of %s names the shape %q, not %q, so the list lacks the statement this form is there for",
					form.name(), form.scope.Name, target, answer.record.Shape, form.shape)
			}
			given := answer.given(text.Text, text.Wordless)
			given.Graphs = graphs
			answers.Answers = append(answers.Answers, given)
			t.Logf("PROGRESS %q: %d hits of %d in %v, shape %q, graphs' scans %v %s", text.Text, len(answer.page.hits()), answer.page.Total, answer.took.Round(time.Millisecond), answer.record.Shape, graphs, answer.mark)
		}
		write(answers)
	}
	arms := speedAnswers{Arm: server.arm, Set: speedListSet, Search: "related", Scope: "the three meaning arms' candidate rows", RequestsSHA256: requestsSHA256}
	cross := arms
	cross.Scope = "the statement to other projects"
	for _, item := range list.Related {
		t.Logf("PHASE the related check of %q in %s", item.Text, item.Project)
		armRows, crossRows := server.related(t, conn, tracer, scans, item.Project, item.Text)
		arms.Answers, cross.Answers = append(arms.Answers, armRows), append(cross.Answers, crossRows)
		t.Logf("PROGRESS the arms have %d candidate rows %s, the statement to other projects %d %s", len(armRows.Hits), armRows.Mark, len(crossRows.Hits), crossRows.Mark)
	}
	write(arms)
	write(cross)
	writeSpeedScans(t, runner.Conn(), speedListSet, server.arm, scansBefore)
}

// related sends the related check of text for a new item of project, and answers what the two
// statements by meaning that the server sent for it find when run again: the candidate rows of the
// issue, ask and message arms, in the order the page ranks them, and every row and column of the
// statement to other projects. Each answer's walks are those of its statement's second run.
func (s speedServer) related(t *testing.T, conn *pgx.Conn, tracer *presentIndexTracer, scans speedScans, project, text string) (arms, cross speedGiven) {
	t.Helper()
	tracer.begin()
	response := dispatchRequest(t, s.handler, http.MethodPost, "/api/v1/projects/"+project+"/related", map[string]any{"text": text}, s.reader)
	tracer.awaitQuiet(presentIndexQuiet)
	sent := tracer.end()
	given := func(run func(*pgx.Conn, []presentIndexSent) ([][]any, error)) speedGiven {
		var rows [][]any
		var err error
		graphs := scans.walked(t, func() { rows, err = run(conn, sent) })
		answer := speedGiven{Graphs: graphs, Text: project + ": " + text, Total: len(rows), Reachable: len(rows), Hits: append([][]any{}, rows...)}
		switch {
		case response.Code != http.StatusOK:
			answer.Mark = fmt.Sprintf("failed %d", response.Code)
		case err != nil:
			answer.Mark = "failed: " + err.Error()
		}
		return answer
	}
	return given(speedArmRows), given(speedCrossRows)
}

// speedArmsPage begins the page in each build's statement, after its arms.
const speedArmsPage = "kinds as (select * from ("

var speedParameter = regexp.MustCompile(`\$\d+`)

// speedArmRows runs the part of the related check's statement that finds the three arms' candidates.
// PostgreSQL refuses a parameter that no part of a statement names, so the ones the page alone names
// are left out and the others numbered again.
func speedArmRows(conn *pgx.Conn, sent []presentIndexSent) ([][]any, error) {
	statement, err := speedSent(sent, speedArmsPage, "meaning_issue as (", "meaning_ask as (", "meaning_message as (")
	if err != nil {
		return nil, err
	}
	head, _, _ := strings.Cut(statement.sql, speedArmsPage)
	var args []any
	numbered := map[string]string{}
	head = speedParameter.ReplaceAllStringFunc(head, func(parameter string) string {
		if numbered[parameter] == "" {
			at, _ := strconv.Atoi(parameter[1:])
			if at > len(statement.args) {
				err = fmt.Errorf("the statement names %s and was sent %d values", parameter, len(statement.args))
				return parameter
			}
			args = append(args, statement.args[at-1])
			numbered[parameter] = "$" + strconv.Itoa(len(args))
		}
		return numbered[parameter]
	})
	if err != nil {
		return nil, err
	}
	return speedRows(conn, statement, head+`speed_arms as (
  select * from meaning_issue union all select * from meaning_ask union all select * from meaning_message
)
select kind, id, r, window_id, block_id, issue_key, artifact_id::text, covers::text
  from speed_arms a(kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers,
                    issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r)
 order by kind, r desc, id`, args)
}

// speedCrossRows runs the statement to other projects whole. Its columns end with the question's id,
// its block and its score.
func speedCrossRows(conn *pgx.Conn, sent []presentIndexSent) ([][]any, error) {
	statement, err := speedSent(sent, "other_project", "left join artifacts ar on ar.id = b.artifact_id")
	if err != nil {
		return nil, err
	}
	rows, err := speedRows(conn, statement, statement.sql, statement.args)
	for index, row := range rows {
		if len(row) != 13 {
			return nil, fmt.Errorf("the statement to other projects has %d columns, not 13", len(row))
		}
		rows[index] = slices.Concat([]any{"ask", row[10], row[12]}, row[:10], row[11:12])
	}
	return rows, err
}

// speedSent is the one statement of sent that holds each of marks.
func speedSent(sent []presentIndexSent, marks ...string) (presentIndexSent, error) {
	found := slices.DeleteFunc(slices.Clone(sent), func(one presentIndexSent) bool {
		return slices.ContainsFunc(marks, func(mark string) bool { return !strings.Contains(one.sql, mark) })
	})
	if len(found) != 1 {
		return presentIndexSent{}, fmt.Errorf("the server sent %d statements that hold %q, not one", len(found), marks)
	}
	return found[0], nil
}

// speedRows is the rows of sql in a transaction like sent's.
func speedRows(conn *pgx.Conn, sent presentIndexSent, sql string, args []any) ([][]any, error) {
	var found [][]any
	err := presentIndexReplay(context.Background(), conn, sent, func() error {
		rows, err := conn.Query(context.Background(), sql, presentIndexArguments(args)...)
		if err != nil {
			return err
		}
		found, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]any, error) { return row.Values() })
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("run the statement again: %w", err)
	}
	return found, nil
}

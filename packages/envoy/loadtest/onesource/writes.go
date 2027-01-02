package onesource

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Write is one write of the check. Alone names the place of a request that no hour of the load sends: a stage of its
// own measures it, after all others, so it changes neither a counted hour nor what the other writes find.
type Write struct {
	Name  Word
	Once  bool
	Table string
	Alone string
	Make  func(ctx context.Context, shop *Shop, n int) ([]Call, error)
}

// Shop makes what the writes change. Its people and its sessions are its own, so no list of the
// check gets a row by it but those of the issue and the document that it writes to.
type Shop struct {
	Client    *Client
	Issues    []string
	Documents []string
	Person    string
	People    []string
	Session   string
	Marked    string

	Single

	of     *Shop
	mu     sync.Mutex
	turn   int
	agents int
	undo   []Call
}

// As gives the shop to another agent, whose name begins with that of the shop. What this agent makes,
// the shop takes away with the rest.
func (s *Shop) As(name string) *Shop {
	s = s.whole()
	return &Shop{Client: s.Client, Documents: s.Documents, Person: s.Person, People: s.People, Session: s.Session + "-" + name, Marked: s.Marked, of: s}
}

// Newcomer is the shop for an agent that has written nothing yet. An agent's write reads the questions
// that it has asked before, so one agent for all of them would make each later write read more.
func (s *Shop) Newcomer() *Shop { return s.As(strconv.Itoa(s.nextAgent())) }

func (s *Shop) beside(ctx context.Context, write Write) (Timed, error) {
	s = s.As("load-" + strconv.Itoa(s.nextAgent()%ownPeople))
	calls, err := write.Make(ctx, s, 1)
	if err != nil {
		return nil, leftOut(err)
	}
	return func(ctx context.Context) (time.Duration, error) {
		answer, err := s.Client.Do(ctx, calls[0])
		if err != nil {
			return 0, leftOut(err)
		}
		s.Made(calls[0], answer)
		return answer.Took, nil
	}, nil
}

func (s *Shop) whole() *Shop {
	if s.of != nil {
		return s.of
	}
	return s
}

func (s *Shop) nextAgent() int {
	s = s.whole()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agents++
	return s.agents
}

const (
	ownSession = "measures-10253"
	markedName = "measures-10253.md"
	manyMarks  = 500
	uploaded   = 40
	ownPeople  = 60
	probed     = "PROBEA"
	inTheLoad  = 40
)

// Places are issues or documents by size, with the comments and questions of the first one and those
// of the largest one that there is.
type Places struct {
	IDs           []string
	Rows, Largest int64
}

func (p Places) smaller() *Met { return met(p.Rows, p.Largest) }

func (a Alike) rows() int64 { return a.Comments + a.Questions }

func met(rows, largest int64) *Met {
	if float64(rows) < sizeAtLeast*float64(largest) {
		return &Met{rows, largest}
	}
	return nil
}

// Alike are issues of about one size for the writes that are measured alone, with the most comments and
// questions that one of them holds. Place is that of the one that the others are like.
type Alike struct {
	Place     int      `json:"place"`
	IDs       []string `json:"ids"`
	Comments  int64    `json:"comments"`
	Questions int64    `json:"questions"`
}

// Stock is where the writes go. Beside the load, each build of a clone takes the same issues. Alone, each
// pass takes another issue of one size: a write leaves rows behind, and the next pass would read them.
type Stock struct {
	Issues, Documents Places
	Alone             []Alike
	Most              Stand
	Follower          Follower
}

// Stand is an issue with the comments and questions that it holds.
type Stand struct {
	Issue     string `json:"issue"`
	Comments  int64  `json:"comments"`
	Questions int64  `json:"questions"`
}

const passesAlone = 10

type sized struct {
	id                  string
	comments, questions int64
}

const bySize = `select i.key, coalesce(c.rows, 0), coalesce(a.rows, 0) from issues i join projects p on p.key = i.project_key
	left join (select issue_key, count(*) as rows from comments group by 1) c on c.issue_key = i.key
	left join (select issue_key, count(*) as rows from asks group by 1) a on a.issue_key = i.key
	where i.status in ('todo', 'in_progress') and p.visibility = 'public' and coalesce(c.rows, a.rows) is not null
	order by coalesce(c.rows, 0) + coalesce(a.rows, 0) desc, i.key limit 2000`

func alike(all []sized, at, many int) (Alike, []sized) {
	like := all[at]
	far := func(one sized) float64 {
		return math.Abs(float64(one.comments-like.comments))/float64(like.comments+10) + math.Abs(float64(one.questions-like.questions))/float64(like.questions+10)
	}
	near := slices.Concat([]sized{like}, all[:at], all[at+1:])
	slices.SortStableFunc(near[1:], func(a, b sized) int { return cmp.Compare(far(a), far(b)) })
	var group Alike
	for _, one := range near[:many] {
		group.IDs = append(group.IDs, one.id)
		group.Comments, group.Questions = max(group.Comments, one.comments), max(group.Questions, one.questions)
	}
	return group, slices.DeleteFunc(slices.Clone(all), func(one sized) bool { return slices.Contains(group.IDs, one.id) })
}

func (s *Stock) forThePasses(ctx context.Context, db *pgx.Conn, taken []string) error {
	rows, err := db.Query(ctx, bySize)
	if err != nil {
		return err
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (one sized, err error) {
		return one, row.Scan(&one.id, &one.comments, &one.questions)
	})
	if err != nil || len(all) == 0 {
		return err
	}
	s.Most = Stand{all[0].id, all[0].comments, all[0].questions}
	if all = slices.DeleteFunc(all, func(one sized) bool { return slices.Contains(taken, one.id) }); len(all) == 0 {
		return nil
	}
	many := min(max(len(all)/3, 1), passesAlone)
	first, left := alike(all, 0, many)
	first.Place = 1
	if s.Alone = []Alike{first}; len(left) < 2 {
		return nil
	}
	middle := left[min(len(left), inTheLoad)/2]
	second, _ := alike(left, slices.Index(left, middle), many)
	second.Place = slices.Index(all, middle) + 1
	s.Alone = append(s.Alone, second)
	return nil
}

func (s Stock) every() []string {
	all := slices.Clone(s.Issues.IDs)
	for _, group := range s.Alone {
		all = append(all, group.IDs...)
	}
	return all
}

const inStock = `with counted as materialized (select %[1]s as id, count(*) as rows from (select %[1]s from comments union all select %[1]s from asks) x where %[1]s is not null group by 1),
	sized as materialized (select n.id::text as id, n.rows from counted n %[2]s)
	select coalesce(s.id, ''), coalesce(s.rows, 0), coalesce(l.most, 0) from (select max(rows) as most from sized) l
	left join lateral (select id, rows from sized where id <> all($1) order by rows desc, id limit %[3]d) s on true order by 2 desc, 1`

// Stocked finds the issues and the documents for the writes: open ones that everybody sees, and never
// one of taken, the items of the lists. A write leaves rows behind, so it would change the list that the
// next build is asked for.
func Stocked(ctx context.Context, db *pgx.Conn, taken []string) (stock Stock, err error) {
	taken = append([]string{""}, taken...)
	if err = stock.forThePasses(ctx, db, taken); err != nil {
		return stock, Fail("the issues for the writes alone", err)
	}
	if stock.Follower, err = mostFollows(ctx, db); err != nil {
		return stock, err
	}
	for _, group := range stock.Alone {
		taken = append(taken, group.IDs...)
	}
	for _, one := range []struct {
		to   *Places
		what Word
		sql  string
	}{
		{&stock.Issues, "the issues for the writes", fmt.Sprintf(inStock, "issue_key", `join issues i on i.key = n.id join projects p on p.key = i.project_key
			where i.status in ('todo', 'in_progress') and p.visibility = 'public'`, inTheLoad)},
		{&stock.Documents, "the documents for the writes", fmt.Sprintf(inStock, "artifact_id", `join artifacts a on a.id = n.id join projects p on p.key = a.project_key
			where a.issue_key is null and p.visibility = 'public' and a.name <> '`+markedName+`'`, 10)},
	} {
		rows, err := db.Query(ctx, one.sql, taken)
		if err != nil {
			return stock, Fail(one.what, err)
		}
		var id string
		var many int64
		if _, err := pgx.ForEachRow(rows, []any{&id, &many, &one.to.Largest}, func() error {
			if len(one.to.IDs) == 0 {
				one.to.Rows = many
			}
			if id != "" {
				one.to.IDs = append(one.to.IDs, id)
			}
			return nil
		}); err != nil {
			return stock, Fail(one.what, err)
		}
	}
	if len(stock.Alone) == 0 {
		return stock, Refuse("no open issue for the writes")
	}
	if len(stock.Issues.IDs) == 0 {
		stock.Issues.IDs, stock.Issues.Rows = stock.Alone[0].IDs, stock.Alone[0].rows()
	}
	return stock, nil
}

// OpenShop makes ready what the writes need. The people and the session are the program's own, in the
// domain of a person of the copy. It opens an issue again that somebody has closed.
func OpenShop(ctx context.Context, db *pgx.Conn, client *Client, reader string, stock Stock) (*Shop, error) {
	domain := reader[strings.LastIndexByte(reader, '@')+1:]
	if domain == reader {
		domain = "measures.invalid"
	}
	s := &Shop{Client: client, Person: "measures-10253@" + domain, Session: ownSession + "-" + uuid.NewString()[:8]}
	for i := range ownPeople {
		s.People = append(s.People, fmt.Sprintf("measures-10253-%d@%s", i, domain))
	}
	closed, err := column(ctx, db, `select key from issues where key = any($1) and status not in ('todo', 'in_progress')`, stock.every())
	if err != nil {
		return nil, Fail("the issues for the writes", err)
	}
	for _, key := range closed {
		if _, err := client.Do(ctx, Call{Method: http.MethodPatch, Path: "/api/v1/issues/" + key, Person: s.Person, Body: map[string]string{"status": "todo"}}); err != nil {
			return nil, Fail("opening an issue for the writes again", err)
		}
	}
	s.Issues, s.Documents = slices.Clone(stock.Issues.IDs), slices.Clone(stock.Documents.IDs)
	if s.Marked, err = s.marked(ctx, db); err != nil {
		return nil, Fail("the document with many marks", err)
	}
	if len(s.Documents) == 0 {
		s.Documents = []string{s.Marked}
	}
	return s, nil
}

func column(ctx context.Context, db *pgx.Conn, sql string, args ...any) ([]string, error) {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Shop) marked(ctx context.Context, db *pgx.Conn) (string, error) {
	found, err := column(ctx, db, `select id::text from artifacts where name = $1 and issue_key is null order by created_at limit 1`, markedName)
	if err != nil {
		return "", err
	}
	if len(found) == 0 {
		projects, err := column(ctx, db, `select p.key from projects p where p.visibility = 'public' order by p.key <> $1, (select count(*) from issues i where i.project_key = p.key) desc limit 1`, probed)
		if err != nil || len(projects) == 0 {
			return "", errors.Join(err, Refuse("no public project for the document"))
		}
		answer, err := s.Client.Do(ctx, post(s.Person, "/api/v1/projects/"+projects[0]+"/artifacts", map[string]string{"name": markedName, "content": markedText(manyMarks)}))
		if err != nil {
			return "", err
		}
		var made struct {
			Artifact json.RawMessage `json:"artifact"`
		}
		if err := json.Unmarshal(answer.Body, &made); err != nil {
			return "", Refuse("the answer to an upload is no object")
		}
		id, err := idIn(made.Artifact)
		if err != nil {
			return "", err
		}
		found = []string{id}
	}
	var have int
	if err := db.QueryRow(ctx, `select count(*) from comments where artifact_id = $1::uuid`, found[0]).Scan(&have); err != nil {
		return "", err
	}
	for i := have; i < manyMarks; i++ {
		note := body()
		note["anchor"] = map[string]string{"artifact": found[0], "quote": markedLine(i)}
		if _, err := s.Client.Do(ctx, post(s.Person, onDocument(found[0], "comments"), note)); err != nil {
			return "", err
		}
	}
	return found[0], nil
}

// Answered asks for short answers and gives those that have ended, each for the person who asked.
func (s *Shop) Answered(ctx context.Context, n int) ([]Target, error) {
	var targets []Target
	for i := range n {
		id, person, err := s.going(ctx)
		if err != nil {
			return nil, err
		}
		if _, err := s.Client.Do(ctx, get(person, "/api/v2/going-requests/"+id+"/stream")); err != nil {
			return nil, Fail("the stream of a short answer", err)
		}
		targets = append(targets, Target{Place: fmt.Sprintf("#%d", i+1), ID: "", run: id, Who: person, Largest: i == 0})
	}
	return targets, nil
}

func (s *Shop) going(ctx context.Context) (id, person string, err error) {
	person = s.someone()
	if id, err = s.made(ctx, post(person, "/api/v2/going-requests", map[string]string{"words": plainWords})); err != nil {
		return "", "", Fail("a short answer", err)
	}
	return id, person, nil
}

const (
	plainWords = "INFRA-10253 measures a write"
	markWord   = "alpha"
	otherWord  = "omega"
	undone     = "INFRA-10253 has measured it"
)

func (s *Shop) agent(body map[string]any) map[string]any {
	body["actor"] = map[string]string{"kind": "session", "id": s.Session}
	return body
}

func (s *Shop) next() int {
	s = s.whole()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turn++
	return s.turn
}

func (s *Shop) later(undo Call) {
	s = s.whole()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.undo = append(s.undo, undo)
}

func (s *Shop) issue() string {
	turn := s.next()
	s = s.whole()
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Issues[turn%len(s.Issues)]
}

// StillOpen leaves out the issues that somebody has closed since the shop opened.
func (s *Shop) StillOpen(ctx context.Context, db *pgx.Conn) error {
	open, err := column(ctx, db, `select key from unnest($1::text[]) with ordinality x(key, place) join issues i using (key) where i.status in ('todo', 'in_progress') order by place`, s.Issues)
	if err != nil {
		return Fail("the issues for the writes", err)
	}
	if len(open) == 0 {
		return Refuse("no issue for the writes is open any more")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Issues = open
	return nil
}

// Level gives the issue of a group that holds the fewest rows beyond those of the group, and fills it up
// to as many comments and questions. So each pass of the writes finds as many as the one before it, or more
// where the issues differ.
func (s *Shop) Level(ctx context.Context, log *Log, db *pgx.Conn, group Alike) (Stand, error) {
	const step = "the issue for the writes alone"
	rows, err := db.Query(ctx, `select x.key, (select count(*) from comments c where c.issue_key = x.key), (select count(*) from asks a where a.issue_key = x.key)
		from unnest($1::text[]) with ordinality x(key, place) order by x.place`, group.IDs)
	if err != nil {
		return Stand{}, Fail(step, err)
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (one sized, err error) {
		return one, row.Scan(&one.id, &one.comments, &one.questions)
	})
	if err != nil {
		return Stand{}, Fail(step, err)
	}
	beyond := func(one sized) int64 {
		return max(0, one.comments-group.Comments) + max(0, one.questions-group.Questions)
	}
	one := slices.MinFunc(all, func(a, b sized) int { return cmp.Compare(beyond(a), beyond(b)) })
	filler := s.As("fill")
	for range group.Comments - one.comments {
		if _, err := s.made(ctx, post(s.Person, onIssue(one.id, "comments"), body())); err != nil {
			return Stand{}, Fail(step, err)
		}
	}
	for range group.Questions - one.questions {
		id, err := s.made(ctx, post("", onIssue(one.id, "asks"), filler.agent(map[string]any{"question": plainWords})))
		if err == nil {
			_, err = s.Client.Do(ctx, filler.closing(id))
		}
		if err != nil {
			return Stand{}, Fail(step, err)
		}
	}
	stand := Stand{one.id, max(one.comments, group.Comments), max(one.questions, group.Questions)}
	log.Say("where a pass of the writes goes", Count("place", group.Place), ID("issue", stand.Issue), Count("comments", stand.Comments), Count("questions", stand.Questions),
		Count("filled_up", max(0, group.Comments-one.comments)+max(0, group.Questions-one.questions)), Count("more_than_the_group", beyond(one)))
	return stand, nil
}

func (s *Shop) document() string { return s.Documents[s.next()%len(s.Documents)] }

func (s *Shop) someone() string { return s.People[s.next()%len(s.People)] }

func post(person, path string, body any) Call {
	return Call{Method: http.MethodPost, Path: path, Person: person, Body: body}
}

func onIssue(key, what string) string { return "/api/v1/issues/" + key + "/" + what }

func onDocument(id, what string) string { return "/api/v1/artifacts/" + id + "/" + what }

func onComment(id string, more ...string) string {
	return "/api/v1/comments/" + id + strings.Join(append([]string{""}, more...), "/")
}

func onAsk(id string, more ...string) string {
	return "/api/v1/asks/" + id + strings.Join(append([]string{""}, more...), "/")
}

func body(more ...string) map[string]any {
	out := map[string]any{"body": plainWords}
	for i := 0; i+1 < len(more); i += 2 {
		out[more[i]] = more[i+1]
	}
	return out
}

func (s *Shop) made(ctx context.Context, call Call) (string, error) {
	answer, err := s.Client.Do(ctx, call)
	if err != nil {
		return "", err
	}
	return idOf(answer.Body)
}

func idIn(raw []byte) (string, error) {
	var got struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &got) != nil || uuid.Validate(got.ID) != nil {
		return "", Refuse("the answer to a write holds no id")
	}
	return got.ID, nil
}

func (s *Shop) comment(ctx context.Context) (string, error) {
	id, err := s.made(ctx, post(s.Person, onIssue(s.issue(), "comments"), body()))
	if err != nil {
		return "", Fail("a comment to change", err)
	}
	s.later(s.gone(id))
	return id, nil
}

func (s *Shop) gone(comment string) Call {
	return Call{Method: http.MethodDelete, Path: onComment(comment), Person: s.Person}
}

func (s *Shop) question(ctx context.Context) (string, error) {
	id, err := s.made(ctx, post("", onIssue(s.issue(), "asks"), s.agent(map[string]any{"question": plainWords})))
	if err != nil {
		return "", Fail("a question to change", err)
	}
	s.later(s.closing(id))
	return id, nil
}

func (s *Shop) replacing(from, to string) Call {
	return post(s.Person, onDocument(s.Marked, "edits"), map[string]any{"ops": []map[string]string{{"op": "replace", "find": from, "with": to}}})
}

func (s *Shop) closing(ask string) Call {
	return post("", onAsk(ask, "resolve"), s.agent(map[string]any{"kind": "retracted", "reason": undone}))
}

// Made takes note of what a measured request made, so that Clean takes it away.
func (s *Shop) Made(call Call, answer Answer) {
	id, err := idOf(answer.Body)
	if err != nil {
		return
	}
	switch {
	case call.Method != http.MethodPost:
	case strings.HasSuffix(call.Path, "/reply"):
		s.later(Call{Method: http.MethodDelete, Path: onMessage(id), Token: call.Token, By: call.By})
	case strings.HasSuffix(call.Path, "/comments") && call.Person != "":
		s.later(s.gone(id))
	case strings.HasSuffix(call.Path, "/comments"):
		said, _ := call.Body.(map[string]any)
		s.later(Call{Method: http.MethodDelete, Path: onComment(id), Body: map[string]any{"actor": said["actor"]}})
	case strings.HasSuffix(call.Path, "/asks"):
		s.later(s.closing(id))
	case strings.HasSuffix(call.Path, "/going-runs"):
		s.later(stopped(call.Person, id))
	}
}

// Clean takes away what the writes left: it deletes the comments and closes the questions and the
// runs. An uploaded document stays, since the server removes only one that nobody has written in. A comment that a measured write has deleted already, or a run that has ended, is no failure.
func (s *Shop) Clean(ctx context.Context) (left int, err error) {
	s = s.whole()
	s.mu.Lock()
	undo := s.undo
	s.undo = nil
	s.mu.Unlock()
	for _, call := range undo {
		call.Wants = []int{http.StatusOK, http.StatusNoContent, http.StatusNotFound, http.StatusConflict, http.StatusGone}
		if _, err = s.Client.Do(ctx, call); err != nil {
			left++
		}
	}
	if left > 0 {
		return left, Fail("taking away what the writes made", err)
	}
	return 0, nil
}

func stopped(person, run string) Call {
	return Call{Method: http.MethodPut, Path: "/api/v2/going-runs/" + run + "/state", Person: person, Body: map[string]string{"state": "stopped"}}
}

func each(one func(ctx context.Context, s *Shop) (Call, error)) func(context.Context, *Shop, int) ([]Call, error) {
	return func(ctx context.Context, s *Shop, n int) ([]Call, error) {
		calls := make([]Call, n)
		for i := range calls {
			var err error
			if calls[i], err = one(ctx, s); err != nil {
				return nil, err
			}
		}
		return calls, nil
	}
}

func always(one func(s *Shop) Call) func(context.Context, *Shop, int) ([]Call, error) {
	return each(func(_ context.Context, s *Shop) (Call, error) { return one(s), nil })
}

func onOne(make func(*Shop, context.Context) (string, error), one func(s *Shop, id string) Call) func(context.Context, *Shop, int) ([]Call, error) {
	return each(func(ctx context.Context, s *Shop) (Call, error) {
		id, err := make(s, ctx)
		return one(s, id), err
	})
}

func after(make func(*Shop, context.Context) (string, error), first, then func(s *Shop, id string) Call) func(context.Context, *Shop, int) ([]Call, error) {
	return each(func(ctx context.Context, s *Shop) (Call, error) {
		id, err := make(s, ctx)
		if err == nil {
			_, err = s.Client.Do(ctx, first(s, id))
		}
		return then(s, id), err
	})
}

const (
	writeShortAnswer Word = "a short answer that is asked for"
	writeOnDocument  Word = "a comment on a document"
	writeSave        Word = "the save of a document with many marks"
)

// Writes are the writes of the check.
func Writes() []Write {
	resolve := func(s *Shop, id string) Call { return post(s.Person, onComment(id, "resolve"), nil) }
	follow := func(s *Shop, id string) Call {
		return Call{Method: http.MethodPut, Path: onAsk(id, "followers", url.PathEscape(s.Session+"-follows")), Person: s.Person}
	}
	return append([]Write{
		{"a comment by a person", false, "", "", always(func(s *Shop) Call { return post(s.Person, onIssue(s.issue(), "comments"), body()) })},
		{"a comment by an agent", false, "", "", always(func(s *Shop) Call { return post("", onIssue(s.issue(), "comments"), s.agent(body())) })},
		{writeOnDocument, true, "", "", always(func(s *Shop) Call { return post(s.Person, onDocument(s.document(), "comments"), body()) })},
		{"an uploaded document", false, "", "", always(func(s *Shop) Call {
			return post(s.Person, onIssue(s.issue(), "artifacts"), map[string]string{"name": "measures-10253-" + uuid.NewString() + ".md", "content": markedText(uploaded)})
		})},
		{"a reply to a comment", false, "", "", each(func(ctx context.Context, s *Shop) (Call, error) {
			key := s.issue()
			id, err := s.made(ctx, post(s.Person, onIssue(key, "comments"), body()))
			s.later(s.gone(id))
			return post(s.Person, onIssue(key, "comments"), body("reply_to", id)), err
		})},
		{"a reply to a question", false, "", "", each(func(ctx context.Context, s *Shop) (Call, error) {
			key := s.issue()
			id, err := s.made(ctx, post("", onIssue(key, "asks"), s.agent(map[string]any{"question": plainWords})))
			s.later(s.closing(id))
			return post(s.Person, onIssue(key, "comments"), body("ask_id", id)), err
		})},
		{"a changed comment", false, "", "", onOne((*Shop).comment, func(s *Shop, id string) Call {
			return Call{Method: http.MethodPatch, Path: onComment(id), Person: s.Person, Body: map[string]string{"body": undone}}
		})},
		{"a resolved comment", false, "", "", onOne((*Shop).comment, resolve)},
		{"a reopened comment", false, "", "", after((*Shop).comment, resolve, func(s *Shop, id string) Call { return post(s.Person, onComment(id, "reopen"), nil) })},
		{"a deleted comment", false, "", "", onOne((*Shop).comment, (*Shop).gone)},
		{"a question by an agent", false, "", "", always(func(s *Shop) Call {
			return post("", onIssue(s.issue(), "asks"), s.agent(map[string]any{"question": plainWords}))
		})},
		{"an answered question", false, "", "", onOne((*Shop).question, func(s *Shop, id string) Call {
			return post(s.Person, onAsk(id, "answer"), map[string]any{"text": plainWords, "expected_edited_at": nil})
		})},
		{"a changed question", false, "", "", onOne((*Shop).question, func(s *Shop, id string) Call {
			return Call{Method: http.MethodPatch, Path: onAsk(id), Body: s.agent(map[string]any{"question": undone})}
		})},
		{"a closed question", false, "", "", onOne((*Shop).question, (*Shop).closing)},
		{"a follow", false, "", "", each(func(ctx context.Context, s *Shop) (Call, error) {
			id, err := s.question(ctx)
			return follow(s, id), err
		})},
		{"an unfollow", false, "", "", each(func(ctx context.Context, s *Shop) (Call, error) {
			id, err := s.question(ctx)
			if err == nil {
				_, err = s.Client.Do(ctx, follow(s, id))
			}
			call := follow(s, id)
			call.Method = http.MethodDelete
			return call, err
		})},
		{writeShortAnswer, true, runsTable, "", always(func(s *Shop) Call {
			return post(s.someone(), "/api/v2/going-requests", map[string]string{"words": plainWords})
		})},
		{"a queued run", true, queueTable, "", always(func(s *Shop) Call {
			return post(s.someone(), "/api/v2/going-runs", map[string]string{"words": plainWords})
		})},
		{"a stopped run", true, queueTable, "", each(func(ctx context.Context, s *Shop) (Call, error) {
			person := s.someone()
			id, err := s.made(ctx, post(person, "/api/v2/going-runs", map[string]string{"words": plainWords}))
			return stopped(person, id), err
		})},
		{writeSave, true, "", "", func(ctx context.Context, s *Shop, n int) ([]Call, error) {
			calls := make([]Call, n)
			for i := range calls {
				if calls[i] = s.replacing(markWord, otherWord); i%2 == 1 {
					calls[i] = s.replacing(otherWord, markWord)
				}
			}
			back := s.replacing(otherWord, markWord)
			back.Wants = []int{http.StatusOK, http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity}
			_, err := s.Client.Do(ctx, back)
			return calls, err
		}},
	}, requestsAlone()...)
}

func besideLoad(writes []Write) []Write {
	return slices.DeleteFunc(writes, func(w Write) bool { return w.Alone != "" })
}

func markedLine(i int) string { return fmt.Sprintf("Paragraph %04d has a mark on these words.", i) }

func markedText(count int) string {
	var text strings.Builder
	text.WriteString("# A document with many marks\n\nThe save changes this word: " + markWord + ".\n")
	for i := range count {
		text.WriteString("\n" + markedLine(i) + "\n")
	}
	return text.String()
}

package storedrowstest

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sync/errgroup"
)

const (
	ClosedRepo = "acme/closed"
	SharedRepo = "acme/shared"
	OpenedRepo = "acme/opened"
	FreeRepo   = "acme/free"

	// OldName is the name that an issue of HUSH links a repository by, which GitHub gives as NewName since.
	OldName = "acme/old-name"
	NewName = "acme/new-name"

	readThroughRepo = "acme/named-by-read-through"
	openedByIssue   = "acme/opened-by-issue"

	// FirstNumber starts a row of digits that no other value of the rows or of an answer holds. Each number, commit, batch
	// and run of the world ends with its own, so that an answer shows which rows it was made from.
	FirstNumber = 77710001
	LastNumber  = FirstNumber + 998

	// sharedProgram has the deploy of NoPullRequest and after it the one of ShipsHidden. It holds no number, since an answer
	// with one of the two would otherwise name the other.
	sharedProgram = "web"

	// OpenIssue is the issue of OPEN that its issue events stand on.
	OpenIssue = Open + "-1"
)

// issuesOf are the issues of a project in a repository.
var issuesOf = map[string]map[string][]string{
	Open: {
		OpenedRepo: {Open + "-1", Open + "-3"}, SharedRepo: {Open + "-2", Open + "-4"}, openedByIssue: {Open + "-5"},
	},
	Hidden: {
		ClosedRepo: {Hidden + "-1", Hidden + "-3"}, SharedRepo: {Hidden + "-2", Hidden + "-4"}, "acme/named-by-issue": {Hidden + "-5"},
	},
}

// hiddenLink is an issue of HUSH whose own repository none of the links names.
const hiddenLink = Hidden + "-5"

// Subject is what one row of each relation is about.
type Subject struct {
	Number      int       `json:"n"`
	Repo        string    `json:"repo"`
	Kind        Kind      `json:"kind"`
	PullRequest bool      `json:"pull"`
	Commit      string    `json:"commit"`
	Batch       string    `json:"batch"`
	Title       string    `json:"title"`
	Branch      string    `json:"branch"`
	URL         string    `json:"url"`
	At          time.Time `json:"at"`

	TitleKeys  []string `json:"title_keys"`
	BodyKeys   []string `json:"body_keys"`
	BranchKeys []string `json:"branch_keys"`
	Cites      []string `json:"cites"`
	Unread     bool     `json:"unread"`
	Merged     bool     `json:"merged"`
	// Program is the program of the deploy of this subject alone, but for sharedProgram.
	Program string `json:"program"`

	// Headless says that only the record of the merge is stored, and Unrecorded that only the head is.
	Headless    bool   `json:"headless"`
	Unrecorded  bool   `json:"unrecorded"`
	ReadThrough string `json:"read_through"`
	// Attributed is an attribution that is stored since before the issue left the repository.
	Attributed string `json:"attributed"`
	// Issue is the stored attribution.
	Issue string `json:"issue"`

	FormerHeadOf []int `json:"former_head_of"`
	Members      []int `json:"listed"`
	LeftOut      []int `json:"left_out"`

	Lender      int    `json:"lender"`
	LowerIssue  string `json:"lower_issue"`
	LenderIssue string `json:"lender_issue"`

	// DepartureOwed names the issue of a departure that is not told yet, and StagingOwed that of a staging's member.
	DepartureOwed string `json:"departure_owed"`
	StagingOwed   string `json:"staging_owed"`
}

// World is what Seed stored.
type World struct {
	Subjects     []*Subject
	Repositories map[string]Standing
	// NamedBy gives each repository that HUSH names by one link alone the kind of that link, and OpenedBy each repository
	// that OPEN opens in one way alone, beside a link of HUSH, that way.
	NamedBy, OpenedBy map[string]string

	links   []link
	numbers int
}

type link struct {
	Issue string `json:"issue"`
	URL   string `json:"url"`
}

// DB is a pool of connections as the owner of the tables.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func (w *World) next() int {
	w.numbers++
	return FirstNumber + w.numbers - 1
}

func pullRequestURL(repo string, number int) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
}

func (w *World) add(repo string, kind Kind) *Subject {
	number := w.next()
	subject := &Subject{
		Number: number, Repo: repo, Kind: kind,
		Commit: fmt.Sprintf("%040d", number), Batch: fmt.Sprintf("00000000-0000-4000-8000-%012d", number),
		Title: fmt.Sprintf("Title %d", number), Branch: fmt.Sprintf("branch-%d", number), URL: pullRequestURL(repo, number),
		Program:   fmt.Sprintf("web-%d", number),
		At:        time.Date(2026, 12, 1, 0, 0, number-FirstNumber, 0, time.UTC),
		TitleKeys: []string{}, BodyKeys: []string{}, BranchKeys: []string{}, Cites: []string{},
		FormerHeadOf: []int{}, Members: []int{}, LeftOut: []int{},
	}
	w.Subjects = append(w.Subjects, subject)
	return subject
}

func (w *World) link(issue, url string) { w.links = append(w.links, link{issue, url}) }

func (s *Subject) names(issue string) {
	s.TitleKeys, s.Title = []string{issue}, fmt.Sprintf("%s: title %d", issue, s.Number)
}

// issue answers an issue of project in repo, or one in another repository of the project where it has none there.
func issue(project, repo string, place int) string {
	if held := issuesOf[project][repo]; len(held) > place {
		return held[place]
	}
	if project == Open {
		return issuesOf[Open][OpenedRepo][place]
	}
	return issuesOf[Hidden][ClosedRepo][place]
}

// openKinds are pull requests that are not merged. Both the merged and the open ones hold some that a reader outside HUSH
// gets and some that it does not.
var openKinds = []Kind{LinkedByOpen, BranchOpenBodyHidden, UnreadLinkedByOpen, Unread, Unclaimed, AttributedToHidden}

func (w *World) pullRequest(repo string, kind Kind) *Subject {
	s := w.add(repo, kind)
	s.PullRequest, s.Members, s.Merged = true, []int{s.Number}, !slices.Contains(openKinds, kind)
	open, hidden := issue(Open, repo, 0), issue(Hidden, repo, 0)
	switch kind {
	case ClaimsHidden:
		s.names(hidden)
	case ClaimsOpen:
		s.names(open)
	case LinkedByOpen:
		w.link(open, s.URL)
	case ClaimsOpenLinkedByOpen:
		s.names(issue(Open, repo, 1))
		w.link(issue(Open, repo, 1), s.URL)
	case ClaimsOpenLinkedByHidden:
		s.names(open)
		w.link(hidden, s.URL+"/files")
	case BranchOpenBodyHidden:
		s.BranchKeys, s.Branch, s.BodyKeys = []string{open}, strings.ToLower(open)+"-"+s.Branch, []string{hidden}
	case ClaimsHiddenElsewhere:
		elsewhere := issue(Hidden, SharedRepo, 0)
		if repo == SharedRepo {
			elsewhere = issue(Hidden, ClosedRepo, 0)
		}
		s.names(elsewhere)
	case ClaimsHiddenLinkedByOpen:
		s.names(hidden)
		w.link(open, s.URL)
	case CitesWhatBothLink:
		cited := fmt.Sprintf("https://github.com/%s/issues/%d", repo, w.next())
		s.Cites = []string{cited}
		w.link(open, cited)
		// One issue alone holds an address, in each of its spellings.
		w.link(hidden, strings.Replace(cited, "acme/", "Acme/", 1))
	case UnreadLinkedByOpen:
		s.Unread = true
		w.link(open, s.URL)
	case Unread:
		s.Unread = true
	}
	return s
}

func (w *World) list(repo string, kind Kind, members, leftOut []int) *Subject {
	s := w.add(repo, kind)
	s.Members, s.LeftOut = members, leftOut
	return s
}

// repository stores every kind of row that readersOf has for the standing of repo.
func (w *World) repository(repo string, standing Standing) {
	w.Repositories[repo] = standing
	pulls := map[Kind]*Subject{}
	for _, kind := range pullRequestKinds {
		if kind != AttributedToHidden && readersOf[kind][standing] != nil {
			pulls[kind] = w.pullRequest(repo, kind)
		}
	}
	if lower, lender := pulls[ClaimsOpen], pulls[ClaimsOpenLinkedByOpen]; standing != Closed && lower != nil {
		lower.Lender, lower.LowerIssue, lower.LenderIssue = lender.Number, lower.TitleKeys[0], lender.TitleKeys[0]
	}
	if hidden := pulls[ClaimsHidden]; hidden != nil {
		second, open := w.pullRequest(repo, ClaimsHidden), pulls[ClaimsOpen]
		second.names(issue(Hidden, repo, 1))
		hidden.Lender, hidden.LowerIssue, hidden.LenderIssue = second.Number, hidden.TitleKeys[0], second.TitleKeys[0]
		w.add(repo, FormerHeadOfHidden).FormerHeadOf = []int{hidden.Number}
		w.add(repo, FormerHeadOfBoth).FormerHeadOf = []int{open.Number, hidden.Number}
		both := w.list(repo, ListsBothHoldsHidden, []int{open.Number, hidden.Number}, []int{})
		if standing == Shared {
			both.Lender, both.LowerIssue, both.LenderIssue = hidden.Number, open.TitleKeys[0], hidden.TitleKeys[0]
		}
		w.list(repo, ListsBothLeavesHiddenOut, []int{open.Number}, []int{hidden.Number})
	}
	unstored := w.list(repo, ListsUnstored, nil, []int{})
	unstored.Members = []int{unstored.Number}
	w.add(repo, NoPullRequest)
	w.add(repo, UnknownCommit)
}

// Share is a part of the world that holds rows in every relation, so that two tests can divide the repositories.
type Share string

const (
	OpenRepositories   Share = "the repositories that OPEN opens or that no project names"
	ClosedRepositories Share = "the repositories that HUSH names and that OPEN does not open"
)

var Shares = []Share{OpenRepositories, ClosedRepositories}

func build(shares []Share) *World {
	w := &World{Repositories: map[string]Standing{}, NamedBy: map[string]string{}, OpenedBy: map[string]string{}}
	if slices.Contains(shares, OpenRepositories) {
		w.openRepositories()
	}
	if slices.Contains(shares, ClosedRepositories) {
		w.closedRepositories()
	}
	return w
}

func (w *World) openRepositories() {
	w.repository(SharedRepo, Shared)
	w.repository(OpenedRepo, Opened)
	w.repository(FreeRepo, Free)
	w.Of(SharedRepo, NoPullRequest).Program, w.add(SharedRepo, ShipsHidden).Program = sharedProgram, sharedProgram
	w.list(SharedRepo, NamesHiddenBeside, []int{w.Of(SharedRepo, ClaimsOpen).Number, w.Of(SharedRepo, ClaimsHidden).Number}, []int{})
	w.repository(NewName, Free)
	for _, opened := range []struct{ repo, way string }{
		{"acme/opened-by-default", "its default repository"},
		{"acme/opened-by-architecture", "an architecture source"},
		{"acme/opened-by-spec", "a spec source"},
		{openedByIssue, "the repository of an issue"},
	} {
		w.OpenedBy[opened.repo], w.Repositories[opened.repo] = opened.way, Shared
		w.add(opened.repo, NoPullRequest)
		w.link(hiddenLink, "https://github.com/"+opened.repo)
	}
}

func (w *World) closedRepositories() {
	w.repository(ClosedRepo, Closed)
	w.named(OldName, "a link of an issue to a pull request")
	w.link(hiddenLink, pullRequestURL(OldName, w.next()))
	w.named("acme/named-by-address", "a link of an issue to an address in the repository")
	w.link(hiddenLink, "https://github.com/Acme/Named-By-Address/tree/main")
	w.named("acme/named-by-default", "the default repository of a project")
	w.named("acme/named-by-architecture", "an architecture source")
	w.named("acme/named-by-spec", "a spec source")
	w.named("acme/named-by-issue", "the repository of an issue")
	w.named("acme/named-by-result", "the commit of a check's result")
	w.named("acme/named-by-head", "the attribution of a pull request's head")
	head := w.pullRequest("acme/named-by-head", AttributedToHidden)
	head.Attributed, head.Unrecorded = hiddenLink, true
	w.named(readThroughRepo, "the repository that an attributed head is read through")
	through := w.pullRequest(ClosedRepo, AttributedToHidden)
	through.Attributed, through.ReadThrough = hiddenLink, readThroughRepo
	w.named("acme/named-by-merge", "the attribution of a merged pull request")
	merged := w.pullRequest("acme/named-by-merge", AttributedToHidden)
	merged.Attributed, merged.Headless, merged.Merged = hiddenLink, true, true
	w.named("acme/named-by-close", "an unfinished close of a pull request")
	w.pullRequest("acme/named-by-close", Unclaimed)
	w.named("acme/named-by-lending", "a stack that lends its rank")
	lower, lender := w.pullRequest("acme/named-by-lending", Unclaimed), w.pullRequest("acme/named-by-lending", Unclaimed)
	lower.Lender, lower.LowerIssue, lower.LenderIssue = lender.Number, OpenIssue, hiddenLink
	w.named("acme/named-by-departure", "a departure from a staging that is not told")
	w.pullRequest("acme/named-by-departure", Unclaimed).DepartureOwed = hiddenLink
	w.named("acme/named-by-staging", "a member of a staging whose end is not told")
	w.pullRequest("acme/named-by-staging", Unclaimed).StagingOwed = hiddenLink
}

func (w *World) named(repo, by string) {
	w.NamedBy[repo], w.Repositories[repo] = by, Closed
	w.add(repo, NoPullRequest)
}

func (w *World) holds(repo string) bool {
	_, found := w.Repositories[repo]
	return found
}

// Of answers the first subject of kind in repo.
func (w *World) Of(repo string, kind Kind) *Subject {
	for _, subject := range w.Subjects {
		if subject.Repo == repo && subject.Kind == kind {
			return subject
		}
	}
	panic(fmt.Sprintf("storedrowstest: %s has no row of %q", repo, kind))
}

// Subject answers what number is of.
func (w *World) Subject(number int) *Subject {
	for _, subject := range w.Subjects {
		if subject.Number == number {
			return subject
		}
	}
	return nil
}

// As answers a world in which each named subject is of another kind, or its repository of another standing.
func (w *World) As(kinds map[int]Kind, standings map[string]Standing) *World {
	changed := &World{Repositories: map[string]Standing{}, NamedBy: w.NamedBy, OpenedBy: w.OpenedBy}
	for repo, standing := range w.Repositories {
		changed.Repositories[repo] = standing
	}
	for repo, standing := range standings {
		changed.Repositories[repo] = standing
	}
	for _, subject := range w.Subjects {
		copied := *subject
		if kind, found := kinds[subject.Number]; found {
			copied.Kind = kind
		}
		changed.Subjects = append(changed.Subjects, &copied)
	}
	return changed
}

// SettleClaims gives the pull requests that a statement marked their claims, as the end of a request does.
var SettleClaims = settleClaims("")

func settleClaims(where string) string {
	return `with marked as materialized (select distinct repo, number from public.pull_request_item_claim_marks ` + where + ` order by repo, number)
		select public.settle_pull_request_item_claim_marks(repo, number) from marked`
}

const projectsSQL = `
	insert into projects (key, name, default_assignee, owner, visibility, default_repo) values
		('` + Open + `', 'The open project', 'carol', 'carol', 'public', 'acme/opened-by-default'),
		('` + Hidden + `', 'The hidden project', 'carol', 'carol', 'private', 'acme/named-by-default');
	insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by, created_at) values
		('` + Open + `', 'acme/opened-by-architecture', 'main', true, 1, '{"kind":"user","id":"carol"}', now()),
		('` + Hidden + `', 'acme/named-by-architecture', 'main', true, 1, '{"kind":"user","id":"carol"}', now());
	insert into spec_sources (project_key, repo, branch, enabled, created_by, created_at, updated_at) values
		('` + Open + `', 'acme/opened-by-spec', 'main', true, '{"kind":"user","id":"carol"}', now(), now()),
		('` + Hidden + `', 'acme/named-by-spec', 'main', true, '{"kind":"user","id":"carol"}', now(), now())`

const issuesSQL = `
	insert into issues (key, project_key, number, title, rank, created_by, repo)
	select key, split_part(key, '-', 1), split_part(key, '-', 2)::integer, 'Issue ' || key, lpad(split_part(key, '-', 2), 8, '0'),
		'{"kind":"user","id":"carol"}', repo
	from jsonb_to_recordset($1::jsonb) named(key text, repo text) order by key`

const linksSQL = `insert into issue_external_links (issue_key, url, kind)
	select issue, url, 'url' from jsonb_to_recordset($1::jsonb) linked(issue text, url text)`

// Two of the links of HUSH stand on rows of other relations than the ones of this package.
const linkRowsSQL = `
	insert into artifacts (id, project_key, issue_key, slug, name, kind, is_primary, created_by)
		values ('77710000-0000-4000-8000-000000000001', '` + Hidden + `', '` + hiddenLink + `', 'verification', 'verification.md', 'doc', false, '{"kind":"user","id":"carol"}');
	insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha,
			verdict, actor, commit_repo)
		values ('` + hiddenLink + `', '` + hiddenLink + `', '77710000-0000-4000-8000-000000000001', 'live', 1, repeat('1', 64), 'tester', repeat('a', 40),
			'pass', '{"kind":"user","id":"carol"}', 'acme/named-by-result');
	insert into pull_request_closes (repo, number, issue_key, rule, status, idle_since, entered_at)
		select repo, number, '` + hiddenLink + `', 'idle', 'todo', now(), now() from pull_request_heads where repo = 'acme/named-by-close'`

// The merge of a pull request of HUSH went out with a later commit of the default branch.
const shippedSQL = `
	update delivery_pull_requests set deploy_id = (select id from deploys where repo = '` + SharedRepo + `' and commit_sha = $2)
	where repo = '` + SharedRepo + `' and number = $1`

// storedAtOnce is how many connections Seed takes.
const storedAtOnce = 4

func atOnce(ctx context.Context, count int, do func(ctx context.Context, place int) error) error {
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(storedAtOnce)
	for place := range count {
		group.Go(func() error { return do(ctx, place) })
	}
	return group.Wait()
}

// Seed stores shares of the world in a database that holds none of its projects and repositories.
func Seed(ctx context.Context, db DB, shares ...Share) (*World, error) {
	w := build(shares)
	run := func(what, sql string, args ...any) error {
		if _, err := db.Exec(ctx, sql, args...); err != nil {
			return fmt.Errorf("store %s: %w", what, err)
		}
		return nil
	}
	var issues []map[string]string
	for _, project := range []string{Open, Hidden} {
		for repo, keys := range issuesOf[project] {
			for _, key := range keys {
				issues = append(issues, map[string]string{"key": key, "repo": repo})
			}
		}
	}
	if err := run("the projects", projectsSQL); err != nil {
		return nil, err
	}
	if err := run("the issues", issuesSQL, encode(issues)); err != nil {
		return nil, err
	}
	if err := run("the links", linksSQL, encode(w.links)); err != nil {
		return nil, err
	}
	for _, name := range storedPullRequests {
		if err := w.store(ctx, db, name); err != nil {
			return nil, err
		}
	}
	if err := w.readAttributions(ctx, db); err != nil {
		return nil, err
	}
	if err := run("the links of other rows", linkRowsSQL); err != nil {
		return nil, err
	}
	if err := atOnce(ctx, storedAtOnce, func(ctx context.Context, share int) error {
		_, err := db.Exec(ctx, settleClaims("where number % $1 = $2"), storedAtOnce, share)
		return err
	}); err != nil {
		return nil, fmt.Errorf("store the claims: %w", err)
	}
	for _, names := range storedAfterClaims {
		if err := atOnce(ctx, len(names), func(ctx context.Context, place int) error { return w.store(ctx, db, names[place]) }); err != nil {
			return nil, err
		}
	}
	if w.holds(SharedRepo) {
		if err := run("the shipped pull request", shippedSQL, w.Of(SharedRepo, ClaimsHidden).Lender, w.Of(SharedRepo, ShipsHidden).Commit); err != nil {
			return nil, err
		}
		if err := run("the claims", SettleClaims); err != nil {
			return nil, err
		}
	}
	for _, event := range events {
		if err := run("the events "+event.name, event.insert, encode(w.held(event.Place))); err != nil {
			return nil, err
		}
	}
	return w, run("the ends of the logs", `
		update issues i set last_seq = (select max(e.seq) from events e where e.issue_key = i.key)
			where i.project_key in ('`+Open+`', '`+Hidden+`') and exists (select from events e where e.issue_key = i.key);
		update projects p set last_seq = (select max(e.seq) from events e where e.project_key = p.key)
			where p.key in ('`+Open+`', '`+Hidden+`') and exists (select from events e where e.project_key = p.key)`)
}

func encode(value any) []byte {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return encoded
}

// readAttributions reads the pull requests of the world's repositories alone, since the database can hold others.
func (w *World) readAttributions(ctx context.Context, db DB) error {
	rows, err := db.Query(ctx, `select repo, number, coalesce(issue_key, '') from (select repo, number, issue_key from delivery_pull_requests
		union select repo, number, issue_key from pull_request_heads) stored where repo = any($1)`, slices.Collect(maps.Keys(w.Repositories)))
	if err != nil {
		return fmt.Errorf("read the attributions: %w", err)
	}
	var repo, issue string
	var number int
	if _, err := pgx.ForEachRow(rows, []any{&repo, &number, &issue}, func() error {
		subject := w.Subject(number)
		if subject == nil || subject.Repo != repo {
			return fmt.Errorf("%s holds pull request %d, which is no subject of it", repo, number)
		}
		subject.Issue = issue
		return nil
	}); err != nil {
		return fmt.Errorf("read the attributions: %w", err)
	}
	return nil
}

func (w *World) store(ctx context.Context, db DB, name string) error {
	relation := relations[name]
	if relation.insert == "" {
		return nil
	}
	held := w.held(relation.Place)
	if name == "pull_request_former_heads" {
		held = w.Subjects
	}
	if _, err := db.Exec(ctx, subjectsSQL+relation.insert, encode(held)); err != nil {
		return fmt.Errorf("store the rows of %s: %w", name, err)
	}
	return nil
}

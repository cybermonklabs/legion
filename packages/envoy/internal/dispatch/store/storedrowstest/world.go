package storedrowstest

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/attributiontext"
)

const (
	closedRepo = "acme/closed"
	sharedRepo = "acme/shared"
	openedRepo = "acme/opened"
	freeRepo   = "acme/free"

	// oldName is the name that an issue of HUSH links a repository by, which GitHub gives as newName since.
	oldName = "acme/old-name"
	newName = "acme/new-name"

	readThroughRepo = "acme/named-by-read-through"
	openedByIssue   = "acme/opened-by-issue"

	firstNumber = 77710001
)

var issuesOf = map[string]map[string][]string{
	Open: {
		openedRepo: {Open + "-1", Open + "-3"}, sharedRepo: {Open + "-2", Open + "-4"}, openedByIssue: {Open + "-5"},
	},
	Hidden: {
		closedRepo: {Hidden + "-1", Hidden + "-3"}, sharedRepo: {Hidden + "-2", Hidden + "-4"}, "acme/named-by-issue": {Hidden + "-5"},
	},
}

const (
	openIssue  = Open + "-1"
	hiddenLink = Hidden + "-5"
)

// Subject is a pull request. Where a pull request lends it its rank, it is what the row of that stack is about too, whose
// number of the stack is Number.
type Subject struct {
	Number int    `json:"n"`
	Repo   string `json:"repo"`
	Kind   Kind   `json:"kind"`
	Commit string `json:"commit"`
	Title  string `json:"title"`
	Branch string `json:"branch"`
	URL    string `json:"url"`

	TitleKeys  []string `json:"title_keys"`
	BodyKeys   []string `json:"body_keys"`
	BranchKeys []string `json:"branch_keys"`
	Cites      []string `json:"cites"`
	Unread     bool     `json:"unread"`
	Merged     bool     `json:"merged"`

	OnlyLent    bool   `json:"only_lent"`
	Headless    bool   `json:"headless"`
	Unrecorded  bool   `json:"unrecorded"`
	ReadThrough string `json:"read_through"`
	Attributed  string `json:"attributed"`

	Lower       int    `json:"lower"`
	Lender      int    `json:"lender"`
	LowerIssue  string `json:"lower_issue"`
	LenderIssue string `json:"lender_issue"`

	DepartureOwed string `json:"departure_owed"`
	StagingOwed   string `json:"staging_owed"`
}

// World is what Seed stored. NamedBy holds the repositories that HUSH alone names, each by one link.
type World struct {
	NamedBy map[string]string

	subjects  []*Subject
	standings map[string]Standing
	links     []link
	numbers   int
}

type link struct {
	Issue string `json:"issue"`
	URL   string `json:"url"`
}

// DB is a pool of connections as the owner of the tables.
type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func (w *World) next() int {
	w.numbers++
	return firstNumber + w.numbers - 1
}

func pullRequestURL(repo string, number int) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
}

func (w *World) add(repo string, kind Kind) *Subject {
	number := w.next()
	subject := &Subject{
		Number: number, Repo: repo, Kind: kind, Commit: fmt.Sprintf("%040d", number),
		Title: fmt.Sprintf("Title %d", number), Branch: fmt.Sprintf("branch-%d", number), URL: pullRequestURL(repo, number),
		TitleKeys: []string{}, BodyKeys: []string{}, BranchKeys: []string{}, Cites: []string{},
	}
	w.subjects = append(w.subjects, subject)
	return subject
}

func (w *World) link(issue, url string) { w.links = append(w.links, link{issue, url}) }

func (s *Subject) names(issue string) {
	s.TitleKeys, s.Title = []string{issue}, fmt.Sprintf("%s: title %d", issue, s.Number)
}

func (s *Subject) lentBy(lower, lender *Subject, lowerIssue, lenderIssue string) {
	s.Lower, s.Lender, s.LowerIssue, s.LenderIssue = lower.Number, lender.Number, lowerIssue, lenderIssue
}

func issue(project, repo string, place int) string {
	if held := issuesOf[project][repo]; len(held) > place {
		return held[place]
	}
	if project == Open {
		return issuesOf[Open][openedRepo][place]
	}
	return issuesOf[Hidden][closedRepo][place]
}

var openKinds = []Kind{LinkedByOpen, BranchOpenBodyHidden, UnreadLinkedByOpen, Unread, Unclaimed, AttributedToHidden}

func (w *World) pullRequest(repo string, kind Kind) *Subject {
	s := w.add(repo, kind)
	s.Merged = !slices.Contains(openKinds, kind)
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
		elsewhere := issue(Hidden, sharedRepo, 0)
		if repo == sharedRepo {
			elsewhere = issue(Hidden, closedRepo, 0)
		}
		s.names(elsewhere)
	case ClaimsHiddenLinkedByOpen:
		s.names(hidden)
		w.link(open, s.URL)
	case CitesWhatBothLink:
		cited := fmt.Sprintf("https://github.com/%s/issues/%d", repo, w.next())
		s.Cites = []string{cited}
		w.link(open, cited)
		w.link(hidden, strings.Replace(cited, "acme/", "Acme/", 1))
	case UnreadLinkedByOpen:
		s.Unread = true
		w.link(open, s.URL)
	case Unread:
		s.Unread = true
	}
	return s
}

func (w *World) repository(repo string, standing Standing) {
	w.standings[repo] = standing
	pulls := map[Kind]*Subject{}
	for _, kind := range pullRequestKinds {
		if readersOf[kind][standing] != nil {
			pulls[kind] = w.pullRequest(repo, kind)
		}
	}
	lower, lender := pulls[ClaimsOpen], pulls[ClaimsOpenLinkedByOpen]
	if standing != Closed && lower != nil {
		lower.lentBy(lower, lender, lower.TitleKeys[0], lender.TitleKeys[0])
	}
	if hidden := pulls[ClaimsHidden]; hidden != nil {
		second := w.pullRequest(repo, ClaimsHidden)
		second.names(issue(Hidden, repo, 1))
		hidden.lentBy(hidden, second, hidden.TitleKeys[0], second.TitleKeys[0])
		if standing == Shared {
			both := w.add(repo, LentByHidden)
			both.OnlyLent = true
			both.lentBy(lower, hidden, lower.TitleKeys[0], hidden.TitleKeys[0])
		}
	}
}

// Share is a part of the world, so that two tests can divide the repositories.
type Share string

const (
	OpenRepositories   Share = "the repositories that OPEN opens or that no project names"
	ClosedRepositories Share = "the repositories that HUSH names and that OPEN does not open"
)

func build(shares []Share) *World {
	w := &World{standings: map[string]Standing{}, NamedBy: map[string]string{}}
	if slices.Contains(shares, OpenRepositories) {
		w.openRepositories()
	}
	if slices.Contains(shares, ClosedRepositories) {
		w.closedRepositories()
	}
	return w
}

func (w *World) openRepositories() {
	w.repository(sharedRepo, Shared)
	w.repository(openedRepo, Opened)
	w.repository(freeRepo, Free)
	w.repository(newName, Free)
	for _, opened := range []string{"acme/opened-by-default", "acme/opened-by-architecture", "acme/opened-by-spec", openedByIssue} {
		w.standings[opened] = Shared
		w.pullRequest(opened, Unclaimed)
		w.link(hiddenLink, "https://github.com/"+opened)
	}
}

func (w *World) closedRepositories() {
	w.repository(closedRepo, Closed)
	w.named(oldName, "a link of an issue to a pull request")
	w.link(hiddenLink, pullRequestURL(oldName, w.next()))
	w.named("acme/named-by-address", "a link of an issue to an address in the repository")
	w.link(hiddenLink, "https://github.com/Acme/Named-By-Address/tree/main")
	w.named("acme/named-by-default", "the default repository of a project")
	w.named("acme/named-by-architecture", "an architecture source")
	w.named("acme/named-by-spec", "a spec source")
	w.named("acme/named-by-issue", "the repository of an issue")
	w.named("acme/named-by-result", "the commit of a check's result")
	head := w.named("acme/named-by-head", "the attribution of a pull request's head")
	head.Kind, head.Attributed, head.Unrecorded = AttributedToHidden, hiddenLink, true
	w.named(readThroughRepo, "the repository that an attributed head is read through")
	through := w.pullRequest(closedRepo, AttributedToHidden)
	through.Attributed, through.ReadThrough = hiddenLink, readThroughRepo
	merged := w.named("acme/named-by-merge", "the attribution of a merged pull request")
	merged.Kind, merged.Attributed, merged.Headless, merged.Merged = AttributedToHidden, hiddenLink, true, true
	w.named("acme/named-by-close", "an unfinished close of a pull request")
	lower := w.named("acme/named-by-lending", "a stack that lends its rank")
	lower.lentBy(lower, w.pullRequest("acme/named-by-lending", Unclaimed), openIssue, hiddenLink)
	w.named("acme/named-by-departure", "a departure from a staging that is not told").DepartureOwed = hiddenLink
	w.named("acme/named-by-staging", "a member of a staging whose end is not told").StagingOwed = hiddenLink
}

func (w *World) named(repo, by string) *Subject {
	w.NamedBy[repo], w.standings[repo] = by, Closed
	return w.pullRequest(repo, Unclaimed)
}

// Subject answers what number is of.
func (w *World) Subject(number int) *Subject {
	for _, subject := range w.subjects {
		if subject.Number == number {
			return subject
		}
	}
	panic(fmt.Sprintf("storedrowstest: no row is of %d", number))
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

const linkRowsSQL = `
	insert into artifacts (id, project_key, issue_key, slug, name, kind, is_primary, created_by)
		values ('77710000-0000-4000-8000-000000000001', '` + Hidden + `', '` + hiddenLink + `', 'verification', 'verification.md', 'doc', false, '{"kind":"user","id":"carol"}');
	insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha,
			verdict, actor, commit_repo)
		values ('` + hiddenLink + `', '` + hiddenLink + `', '77710000-0000-4000-8000-000000000001', 'live', 1, repeat('1', 64), 'tester', repeat('a', 40),
			'pass', '{"kind":"user","id":"carol"}', 'acme/named-by-result');
	insert into pull_request_closes (repo, number, issue_key, rule, status, idle_since, entered_at)
		select repo, number, '` + hiddenLink + `', 'idle', 'todo', now(), now() from pull_request_heads where repo = 'acme/named-by-close'`

const settleClaimsSQL = `with marked as materialized (select distinct repo, number from public.pull_request_item_claim_marks order by repo, number)
	select public.settle_pull_request_item_claim_marks(repo, number) from marked`

const subjectsSQL = `
	with s as materialized (
		select *, ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid as batch
		from jsonb_to_recordset($1::jsonb) as given(n integer, repo text, commit text, title text, branch text, url text,
			title_keys text[], body_keys text[], branch_keys text[], cites text[], unread boolean, merged boolean,
			only_lent boolean, headless boolean, unrecorded boolean, read_through text, attributed text,
			lower integer, lender integer, lower_issue text, lender_issue text, departure_owed text, staging_owed text)
	)
`

const pickedSQL = `left join lateral public.pull_request_item_pick(s.url, s.title_keys || s.body_keys, s.cites, s.branch_keys, '{}', s.repo, '{}', '{}', s.title_keys) picked on true`

const headsSQL = subjectsSQL + `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url,
		event_at, checked_at, opened_at, merged_at, merge_commit_sha, read_via)
	select s.repo, s.n, s.commit, s.branch, 'main', case when s.merged then 'merged' else 'open' end, coalesce(nullif(s.attributed, ''), picked.issue_key),
		case when s.attributed <> '' then 'external_link' else coalesce(picked.source, 'none') end, s.title, s.url, now(), now(), now(),
		case when s.merged then now() end, case when s.merged then 'e' || right(s.commit, 39) else '' end, nullif(s.read_through, '')
	from s ` + pickedSQL + ` where not s.headless and not s.only_lent`

const deliveriesSQL = subjectsSQL + `insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, merge_commit_sha, issue_key,
		attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys, attribution_body_trailer_keys,
		attribution_commit_trailer_keys, attribution_title_only_keys, attribution_head_repo)
	select s.repo, s.n, s.title, s.url, 'octocat', now(), case when s.merged then now() end, case when s.merged then 'e' || right(s.commit, 39) end,
		coalesce(nullif(s.attributed, ''), picked.issue_key), words.title_keys, words.cites, words.branch_keys, words.none, words.none, words.none,
		words.title_only, words.head_repo
	from s ` + pickedSQL + `
		left join lateral (select s.title_keys || s.body_keys as title_keys, s.title_keys as title_only, s.cites, s.branch_keys, '{}'::text[] as none, s.repo as head_repo
			where not s.unread) words on true
	where not s.unrecorded and not s.only_lent`

const readWordsSQL = subjectsSQL + `insert into pull_request_items (repo, number, own_inputs)
	select s.repo, s.n, jsonb_build_object('version', $2::integer, 'url', s.url, 'head_sha', h.head_sha, 'base_ref', h.base_ref, 'head_ref', h.head_ref,
		'title', h.title, 'read_inputs_digest', h.read_inputs_digest, 'inputs', jsonb_build_object('TitleKeys', s.title_keys || s.body_keys,
			'TitleOnlyKeys', s.title_keys, 'BranchKeys', s.branch_keys, 'CitedIssues', s.cites, 'CommitKeys', '{}'::text[], 'CommitTrailerKeys', '{}'::text[],
			'BodyTrailerKeys', '{}'::text[], 'HeadRepo', s.repo))
	from s join pull_request_heads h on h.repo = s.repo and h.number = s.n where not s.unread`

const departuresSQL = subjectsSQL + `insert into merge_bot_staging_left (repo, staging, number, head, issue_key, reason, run, test)
	select repo, batch, n, commit, departure_owed, 'own_failure', n, 'test' from s where departure_owed <> ''`

const stagingsSQL = subjectsSQL + `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, sha, commits, verdict, started_at, ended_at, told_members)
	select repo, batch, batch, 'base', jsonb_build_array(jsonb_build_object('number', n, 'head', commit, 'position', 1,
			'rank', jsonb_build_object('known', true, 'has_issue', true, 'issue_key', staging_owed))), commit, '[]', 'unknown', now(), now() + interval '1 second', '{}'
	from s where staging_owed <> ''`

const lendingsSQL = subjectsSQL + `insert into merge_window_stack_lending (repo, lower_pr, lower_issue, lender_pr, lender_issue, stack_number, stack_trunk, pass_at)
	select repo, lower, lower_issue, lender, lender_issue, n, 'main', now() from s where lender <> 0`

// Seed stores shares of the world in a database that holds none of its projects and repositories.
func Seed(ctx context.Context, db DB, shares ...Share) (*World, error) {
	w := build(shares)
	var issues []map[string]string
	for _, held := range issuesOf {
		for repo, keys := range held {
			for _, key := range keys {
				issues = append(issues, map[string]string{"key": key, "repo": repo})
			}
		}
	}
	subjects := encode(w.subjects)
	for _, rows := range []struct {
		what, sql string
		args      []any
	}{
		{"the projects", projectsSQL, nil},
		{"the issues", issuesSQL, []any{encode(issues)}},
		{"the links", linksSQL, []any{encode(w.links)}},
		{"the heads", headsSQL, []any{subjects}},
		{"the deliveries", deliveriesSQL, []any{subjects}},
		{"the links of other rows", linkRowsSQL, nil},
		{"the words that were read", readWordsSQL, []any{subjects, attributiontext.Version}},
		{"the claims", settleClaimsSQL, nil},
		{"the departures", departuresSQL, []any{subjects}},
		{"the stagings", stagingsSQL, []any{subjects}},
		{"the lendings", lendingsSQL, []any{subjects}},
	} {
		if _, err := db.Exec(ctx, rows.sql, rows.args...); err != nil {
			return nil, fmt.Errorf("store %s: %w", rows.what, err)
		}
	}
	return w, nil
}

func encode(value any) []byte {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return encoded
}

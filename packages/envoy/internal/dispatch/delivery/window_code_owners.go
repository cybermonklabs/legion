package delivery

// The merge window's read of the code owners of each pull request's change, for a repository
// whose rules require a code owner's review (window_reconcile.go's complete pass): the base's
// CODEOWNERS file, the members of each team it names, and each pull request's changed files, and
// the snapshot's reading of them into each pull request's sets of owners (mergewindow.CodeOwners).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowCodeOwnersPaths are where GitHub looks for a repository's CODEOWNERS file, in its order:
// it reads the first that exists.
var windowCodeOwnersPaths = [3]string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}

// windowTeamPages bounds a read of one team's members, 100 to a page: a team of more members is
// none the window can read whole, and leaves the code owners unread.
const windowTeamPages = 50

// WindowCodeOwners is the reconcile's last read of a repository's code owners
// (merge_window_code_owners): the CODEOWNERS file it found at the base's head, Path "" and Content
// "" where none exists, and the members of each team the file names, by org/team lower-cased. Unread
// says why it is no read, "" where it is one.
type WindowCodeOwners struct {
	Path, Content string
	Teams         map[string][]string
	Unread        string
}

// readCodeOwners reads, for a repository whose rules require a code owner's review in review mode,
// the CODEOWNERS file at base, the base's head this pass read, and the members of each team it
// names, and records them whole or as unread; then each changed file of each pull request the
// window reads (ReadWindow) that has none recorded at its head and base (readPullFiles). A rate
// limit, or the pass's deadline, ends the repository's read; any other failure leaves what it
// could not read unread and goes on. It first forgets the files of each pull request that is no
// longer open, whatever the rules.
func (r *WindowReconcile) readCodeOwners(ctx context.Context, repo windowRepo, base string, rules windowRulesRead, cost *windowPassCost) error {
	if _, err := r.pool.Exec(ctx, `
		delete from pull_request_window_files f where f.repo = $1
			and not exists (select from pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open')`,
		repo.full); err != nil {
		return err
	}
	if !rules.reviews.CodeOwners || r.approvalCheck.CheckMode(rules.required) {
		return nil
	}
	owners, err := r.readCodeOwnersFile(ctx, repo, base, cost)
	if windowReadEnds(ctx, err) {
		return err
	}
	if err != nil {
		r.logger.Warn("dispatch: merge window: read the CODEOWNERS file", "repo", repo.full, "base", base, "error", err)
		owners = WindowCodeOwners{Teams: map[string][]string{}, Unread: err.Error()}
	}
	if _, err := r.pool.Exec(ctx, `
		insert into merge_window_code_owners (repo, base_sha, path, content, teams, unread, read_at)
		values ($1, $2, $3, $4, $5, $6, clock_timestamp())
		on conflict (repo) do update set base_sha = excluded.base_sha, path = excluded.path, content = excluded.content,
			teams = excluded.teams, unread = excluded.unread, read_at = excluded.read_at`,
		repo.full, base, owners.Path, owners.Content, owners.Teams, owners.Unread); err != nil {
		return err
	}
	read, err := ReadWindow(ctx, r.pool, repo.full)
	if err != nil {
		return err
	}
	for _, p := range read.PullRequests {
		if p.filesRead {
			continue
		}
		if err := r.readPullFiles(ctx, repo, p.Head); windowReadEnds(ctx, err) {
			return err
		} else if err != nil {
			r.logger.Warn("dispatch: merge window: read a pull request's files", "repo", repo.full, "number", p.Head.Number, "head", p.Head.HeadSHA, "error", err)
		}
	}
	return nil
}

// windowReadEnds is whether err ends the repository's read: a rate limit, which the reads after
// it would meet too, or the end of ctx.
func windowReadEnds(ctx context.Context, err error) bool {
	var limited *githubapp.RateLimitError
	return err != nil && (errors.As(err, &limited) || ctx.Err() != nil)
}

// windowBlob is a CODEOWNERS path's object as GitHub answers it: null where the base holds nothing
// there, an object with no text where it holds something other than a file.
type windowBlob struct {
	Text        *string `json:"text"`
	IsTruncated bool    `json:"isTruncated"`
	IsBinary    bool    `json:"isBinary"`
}

// readCodeOwnersFile reads the first of windowCodeOwnersPaths that holds a file at base, in one
// query, as GitHub reads the file, and the members of each team that file names. A file GitHub
// answers truncated or binary is none the window can read.
func (r *WindowReconcile) readCodeOwnersFile(ctx context.Context, repo windowRepo, base string, cost *windowPassCost) (WindowCodeOwners, error) {
	const blob = `...on Blob{text isTruncated isBinary}`
	query := `query($owner:String!,$name:String!,$a:String!,$b:String!,$c:String!){repository(owner:$owner,name:$name){` +
		`a:object(expression:$a){` + blob + `} b:object(expression:$b){` + blob + `} c:object(expression:$c){` + blob + `}}rateLimit{cost}}`
	vars := map[string]any{"owner": repo.owner, "name": repo.name}
	for i, path := range windowCodeOwnersPaths {
		vars[string(rune('a'+i))] = base + ":" + path
	}
	var data struct {
		Repository *struct {
			A, B, C *windowBlob
		} `json:"repository"`
	}
	if _, err := r.query(ctx, repo, query, vars, &data, cost); err != nil {
		return WindowCodeOwners{}, err
	}
	if data.Repository == nil {
		return WindowCodeOwners{}, fmt.Errorf("GitHub answered no repository %s", repo.gitHubName())
	}
	owners := WindowCodeOwners{Teams: map[string][]string{}}
	for i, found := range []*windowBlob{data.Repository.A, data.Repository.B, data.Repository.C} {
		if found == nil || found.Text == nil && !found.IsBinary {
			continue
		}
		if found.IsTruncated || found.IsBinary || found.Text == nil {
			return WindowCodeOwners{}, fmt.Errorf("%s at %s is binary or too large to read", windowCodeOwnersPaths[i], base)
		}
		owners.Path, owners.Content = windowCodeOwnersPaths[i], *found.Text
		break
	}
	for _, team := range mergewindow.ParseCodeOwners(owners.Content).Teams() {
		members, err := r.readTeamMembers(ctx, repo, team, cost)
		if err != nil {
			return WindowCodeOwners{}, fmt.Errorf("read the members of @%s: %w", team, err)
		}
		owners.Teams[team] = members
	}
	return owners, nil
}

// readTeamMembers reads the logins of team's members, org/team, child teams' members among them,
// as GitHub counts them for a code owner team, at most windowTeamPages pages.
func (r *WindowReconcile) readTeamMembers(ctx context.Context, repo windowRepo, team string, cost *windowPassCost) ([]string, error) {
	org, slug, _ := strings.Cut(team, "/")
	const query = `query($org:String!,$team:String!,$cursor:String){organization(login:$org){team(slug:$team){members(first:100,after:$cursor,membership:ALL){pageInfo{hasNextPage endCursor} nodes{login}}}}rateLimit{cost}}`
	members := []string{}
	var cursor *string
	for page := 1; ; page++ {
		var data struct {
			Organization *struct {
				Team *struct {
					Members struct {
						PageInfo windowPage `json:"pageInfo"`
						Nodes    []struct {
							Login string `json:"login"`
						} `json:"nodes"`
					} `json:"members"`
				} `json:"team"`
			} `json:"organization"`
		}
		if _, err := r.query(ctx, repo, query, map[string]any{"org": org, "team": slug, "cursor": cursor}, &data, cost); err != nil {
			return nil, err
		}
		if data.Organization == nil || data.Organization.Team == nil {
			return nil, errors.New("GitHub answered no such team")
		}
		for _, node := range data.Organization.Team.Members.Nodes {
			members = append(members, strings.ToLower(node.Login))
		}
		if !data.Organization.Team.Members.PageInfo.HasNextPage {
			return members, nil
		}
		if page == windowTeamPages {
			return nil, fmt.Errorf("more than %d pages of members", windowTeamPages)
		}
		next, err := nextWindowCursor(cursor, data.Organization.Team.Members.PageInfo)
		if err != nil {
			return nil, err
		}
		cursor = next
	}
}

// readPullFiles reads head's changed files (ListPullRequestFiles) and records them at its head and
// base, a renamed file under both its paths, since its change touches both: or as unread where
// GitHub lists as many as it lists at most (PullRequestFilesMost), which may be a list it cut
// short. A failed read records nothing, so the next pass reads the files again.
func (r *WindowReconcile) readPullFiles(ctx context.Context, repo windowRepo, head PullRequestHead) error {
	listed, err := ListPullRequestFiles(ctx, r.clock, r.github, repo.owner, repo.name, head.Number)
	if err != nil {
		return err
	}
	var files []string
	unread := ""
	if len(listed) >= PullRequestFilesMost {
		unread = fmt.Sprintf("GitHub lists %d files, the most it lists", len(listed))
	} else {
		for _, f := range listed {
			files = append(files, f.Filename)
			if f.PreviousFilename != "" {
				files = append(files, f.PreviousFilename)
			}
		}
		slices.Sort(files)
		files = slices.Compact(files)
	}
	_, err = r.pool.Exec(ctx, `
		insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
		values ($1, $2, $3, $4, $5, $6, clock_timestamp())
		on conflict (repo, number) do update set head_sha = excluded.head_sha, base_ref = excluded.base_ref,
			files = excluded.files, unread = excluded.unread, read_at = excluded.read_at`,
		repo.full, head.Number, head.HeadSHA, head.BaseRef, append([]string{}, files...), unread)
	return err
}

// readWindowCodeOwners adds to read, readWindow's answer for repo, the reconcile's last read of
// repo's code owners (WindowRead.CodeOwners, nil where none is recorded) and, to each of its pull
// requests, the files recorded at its head row's head and base (WindowPullRequest.files), each in
// a statement of its own, so it works on a transaction too.
func readWindowCodeOwners(ctx context.Context, q store.Queryer, read *WindowRead, repo string) error {
	var owners WindowCodeOwners
	switch err := q.QueryRow(ctx, `select path, content, teams, unread from merge_window_code_owners where repo = $1`, repo).
		Scan(&owners.Path, &owners.Content, &owners.Teams, &owners.Unread); {
	case err == nil:
		read.CodeOwners = &owners
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	byNumber := make(map[int]int, len(read.PullRequests))
	for i, p := range read.PullRequests {
		byNumber[p.Head.Number] = i
	}
	rows, err := q.Query(ctx, `
		select f.number, f.files, f.unread from pull_request_window_files f
		join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
			and h.head_sha = f.head_sha and h.base_ref = f.base_ref
		where f.repo = $1`, repo)
	if err != nil {
		return err
	}
	var number int
	var files []string
	var unread string
	_, err = pgx.ForEachRow(rows, []any{&number, &files, &unread}, func() error {
		if i, ok := byNumber[number]; ok {
			p := &read.PullRequests[i]
			p.files, p.filesUnread, p.filesRead = slices.Clone(files), unread, true
		}
		return nil
	})
	return err
}

// windowReviewsOf answers, for read, what each pull request's base requires of its reviews: the
// rules its repository's last complete read recorded (WindowRepository.Reviews), and, where they
// require a code owner's review in review mode, its sets of owners from the recorded CODEOWNERS
// file, its team members and the pull request's recorded files (mergewindow.CodeOwners.Sets), or
// mergewindow.UnreadCodeOwners where any of them is not read: no record, an unread record, files
// not read at its head and base or unread, or a team the record holds no members of. In check mode
// no owner is read (mergewindow.Ready reads no review there).
func windowReviewsOf(read WindowRead) func(mergewindow.PullRequest, WindowPullRequest) mergewindow.PullRequest {
	var rules mergewindow.ReviewRules
	var required []string
	if read.Repository != nil {
		rules, required = read.Repository.Reviews, read.Repository.RequiredChecks
	}
	if !rules.CodeOwners || read.ApprovalCheck.CheckMode(required) {
		return func(pr mergewindow.PullRequest, _ WindowPullRequest) mergewindow.PullRequest {
			pr.ReviewRules = rules
			return pr
		}
	}
	recorded := read.CodeOwners != nil && read.CodeOwners.Unread == ""
	var owners mergewindow.CodeOwners
	if recorded {
		owners = mergewindow.ParseCodeOwners(read.CodeOwners.Content)
	}
	return func(pr mergewindow.PullRequest, p WindowPullRequest) mergewindow.PullRequest {
		pr.ReviewRules = rules
		if recorded && p.filesRead && p.filesUnread == "" {
			if sets, missing := owners.Sets(p.files, read.CodeOwners.Teams); missing == "" {
				pr.CodeOwners = sets
				return pr
			}
		}
		pr.Unread = append(slices.Clone(pr.Unread), mergewindow.UnreadCodeOwners)
		slices.Sort(pr.Unread)
		return pr
	}
}

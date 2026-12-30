package delivery

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const (
	windowPullsPerQuery    = 20
	windowFileNamesPage    = 100
	windowFileNamesTimeout = 10 * time.Second
	windowRewrittenBaseAge = time.Hour
)

const (
	windowRESTRenamed     = "renamed"
	windowRESTCursor      = "cursor"
	windowRESTCounts      = "counts"
	windowRESTMoved       = "moved"
	windowRESTRefused     = "refused"
	windowRESTQueryFailed = "query_failed"
	windowRESTLimit       = "limit"
	windowRESTBaseMoved   = "base_moved"
	windowRESTForcePushed = "force_pushed"
)

type windowFileNode struct {
	Path       string `json:"path"`
	ChangeType string `json:"changeType"`
}

type windowFilesAnswer struct {
	TotalCount int               `json:"totalCount"`
	PageInfo   windowPage        `json:"pageInfo"`
	Nodes      []*windowFileNode `json:"nodes"`
}

type windowSavedFiles struct {
	asked            time.Time
	readAt           *time.Time
	counts           []*int64
	catchUp, rewrote bool
}

func (s windowSavedFiles) due(aged bool) bool {
	if aged {
		return s.readAt != nil && s.asked.Sub(*s.readAt) >= windowFileMaxAge
	}
	return s.readAt == nil
}

func (s windowSavedFiles) byGraphQL(aged bool) bool {
	return s.due(aged) && !s.catchUp && !s.rewrote
}

type windowFileList struct {
	saved                         windowSavedFiles
	started                       time.Time
	open                          bool
	files                         []string
	unread                        string
	changed, additions, deletions int
}

type windowFileNames struct {
	saved   windowSavedFiles
	started time.Time
	first   *windowGitHubPull
	names   []string
	byREST  string
}

func windowFilesSelection(offset int) string {
	after := ""
	if offset > 0 {
		after = `,after:"` + windowFilesCursor(offset) + `"`
	}
	return `changedFiles additions deletions files(first:` + strconv.Itoa(windowFileNamesPage) + after + `){totalCount pageInfo{hasNextPage endCursor} nodes{path changeType}}`
}

func windowFilesCursor(offset int) string {
	return base64.RawStdEncoding.EncodeToString([]byte(strconv.Itoa(offset)))
}

func windowFilesUnlisted(changed int) string {
	return fmt.Sprintf("GitHub lists %d of its %d files, the most it lists", PullRequestFilesMost, changed)
}

func windowPullsQuery(repo windowRepo, numbers []int, selection func(i int) string) (string, map[string]any) {
	vars := map[string]any{"owner": repo.owner, "name": repo.name}
	var declared, fields strings.Builder
	for i, number := range numbers {
		fmt.Fprintf(&declared, ",$n%d:Int!", i)
		fmt.Fprintf(&fields, " p%d:pullRequest(number:$n%d){%s}", i, i, selection(i))
		vars["n"+strconv.Itoa(i)] = number
	}
	return `query($owner:String!,$name:String!` + declared.String() + `){repository(owner:$owner,name:$name){nameWithOwner` + fields.String() + `}rateLimit{cost}}`, vars
}

func (n *windowFileNames) take(head PullRequestHead, pull *windowGitHubPull, offset int) {
	if n.byREST == "" {
		n.byREST = n.refusal(head, pull, offset)
	}
	if n.byREST == "" {
		for _, node := range pull.Files.Nodes {
			n.names = append(n.names, node.Path)
		}
	}
}

func (n *windowFileNames) refusal(head PullRequestHead, pull *windowGitHubPull, offset int) string {
	if pull == nil || pull.Files == nil || slices.ContainsFunc(pull.Files.Nodes, func(node *windowFileNode) bool {
		return node == nil || node.Path == "" || node.ChangeType == ""
	}) {
		return windowRESTRefused
	}
	total := pull.Files.TotalCount
	switch {
	case pull.Number != head.Number || pull.Head != head.HeadSHA || pull.BaseRef != head.BaseRef:
		return windowRESTMoved
	case total != min(pull.ChangedFiles, PullRequestFilesMost) || pull.State != n.first.State || pull.ChangedFiles != n.first.ChangedFiles ||
		pull.Additions != n.first.Additions || pull.Deletions != n.first.Deletions:
		return windowRESTCounts
	case pull.ChangedFiles > PullRequestFilesMost:
		return ""
	}
	for _, node := range pull.Files.Nodes {
		if node.ChangeType == "RENAMED" || node.ChangeType == "COPIED" {
			return windowRESTRenamed
		}
	}
	next := offset + windowFileNamesPage
	if page := pull.Files.PageInfo; page.HasNextPage != (next < total) || page.HasNextPage && page.EndCursor != windowFilesCursor(next) {
		return windowRESTCursor
	}
	return ""
}

func (n *windowFileNames) whole() bool {
	return n != nil && n.byREST == "" && n.first != nil &&
		(n.first.ChangedFiles > PullRequestFilesMost || len(n.names) == n.first.Files.TotalCount)
}

func (n *windowFileNames) list() (*windowFileList, string) {
	switch {
	case n == nil:
		return nil, windowRESTQueryFailed
	case n.byREST != "":
		return nil, n.byREST
	}
	list := &windowFileList{saved: n.saved, started: n.started, open: n.first.State == "OPEN",
		changed: n.first.ChangedFiles, additions: n.first.Additions, deletions: n.first.Deletions}
	if list.changed > PullRequestFilesMost {
		list.unread = windowFilesUnlisted(list.changed)
		return list, ""
	}
	list.files = append([]string{}, n.names...)
	slices.Sort(list.files)
	if list.files = slices.Compact(list.files); len(list.files) != list.changed {
		return nil, windowRESTCounts
	}
	return list, ""
}

func (r *WindowReconcile) savedFileLists(ctx context.Context, repo windowRepo, heads []PullRequestHead, counts bool) ([]windowSavedFiles, error) {
	numbers, shas, bases := make([]int, len(heads)), make([]string, len(heads)), make([]string, len(heads))
	for i, head := range heads {
		numbers[i], shas[i], bases[i] = head.Number, head.HeadSHA, head.BaseRef
	}
	rows, err := r.pool.Query(ctx, `
		select clock_timestamp(), saved.read_at, saved.counts,
			exists (select from (`+windowCatchUpFileLists+`) b
				where b.number = asked.number and b.head_sha = asked.head_sha and b.base_ref = asked.base_ref),
			exists (select from merge_window_base_force_pushes p
				where p.repo = $1 and p.base_ref = asked.base_ref and p.invalidated_at > clock_timestamp() - $6::interval)
		from unnest($2::integer[], $3::text[], $4::text[]) with ordinality asked(number, head_sha, base_ref, place)
		left join lateral (
			select f.read_at, case when $5 then array[w.changed_files, w.additions, w.deletions] end as counts
			from `+windowCurrentFiles+`
			where c.repo = $1 and c.number = asked.number and c.head_sha = asked.head_sha and c.base_ref = asked.base_ref and `+windowFilesCounted+`
		) saved on true
		order by asked.place`, repo.full, numbers, shas, bases, counts, windowRewrittenBaseAge)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (windowSavedFiles, error) {
		var saved windowSavedFiles
		return saved, row.Scan(&saved.asked, &saved.readAt, &saved.counts, &saved.catchUp, &saved.rewrote)
	})
}

func (r *WindowReconcile) approvalFileNames(ctx context.Context, repo windowRepo, numbers []int) (map[int]*windowFileNames, error) {
	if required, err := r.codeOwnersRequired(ctx, repo.full); err != nil || !required {
		return nil, err
	}
	rows, err := r.pool.Query(ctx, `
		select number, head_sha, base_ref from pull_request_heads
		where lower(repo) = lower($1) and number = any($2) and state = 'open'`, repo.full, numbers)
	if err != nil {
		return nil, err
	}
	heads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (PullRequestHead, error) {
		var head PullRequestHead
		return head, row.Scan(&head.Number, &head.HeadSHA, &head.BaseRef)
	})
	if err != nil {
		return nil, err
	}
	saved, err := r.savedFileLists(ctx, repo, heads, false)
	if err != nil {
		return nil, err
	}
	names := map[int]*windowFileNames{}
	for i, head := range heads {
		if saved[i].byGraphQL(false) {
			names[head.Number] = &windowFileNames{}
		}
	}
	return names, nil
}

func (r *WindowReconcile) queryDirect(ctx context.Context, repo windowRepo, numbers []int, names map[int]*windowFileNames, data *windowDirectRead, cost *windowPassCost) (time.Time, error) {
	if slices.ContainsFunc(numbers, func(number int) bool { return names[number] != nil }) {
		query, vars := windowPullsQuery(repo, numbers, func(i int) string {
			if names[numbers[i]] == nil {
				return r.selection
			}
			return r.selection + " " + windowFilesSelection(0)
		})
		started, err := r.queryFileNames(ctx, repo, query, vars, data, cost)
		if _, limited := githubapp.AsRateLimit(err); limited || ctx.Err() != nil {
			return started, err
		}
		if err == nil {
			err = errors.Join(slices.Collect(maps.Values(data.Repository.failures))...)
		}
		for i, number := range numbers {
			switch n := names[number]; {
			case n == nil:
			case err != nil:
				n.byREST = windowRESTQueryFailed
			default:
				n.first, n.started = data.Repository.Pulls["p"+strconv.Itoa(i)], started
			}
		}
		if err == nil {
			return started, nil
		}
		r.logger.Warn("dispatch: merge window: the direct read with names of changed files failed; it is sent again without them",
			"repo", repo.full, "pull_requests", numbers, "error", err)
		*data = windowDirectRead{}
	}
	query, vars := windowPullsQuery(repo, numbers, func(int) string { return r.selection })
	return r.query(ctx, repo, query, vars, data, cost)
}

func (r *WindowReconcile) queryFileNames(outer context.Context, repo windowRepo, query string, vars map[string]any, data *windowDirectRead, cost *windowPassCost) (time.Time, error) {
	ctx, cancel := r.clock.WithTimeout(outer, windowFileNamesTimeout)
	defer cancel()
	started, err := r.send(ctx, repo, query, vars, data, cost, false)
	if err == nil && data.Repository == nil {
		err = errors.New("the read of names of changed files answered no repository")
	}
	return started, err
}

func (r *WindowReconcile) askFileNames(ctx context.Context, repo windowRepo, heads []PullRequestHead, names map[int]*windowFileNames, aged bool, cost *windowPassCost) {
	unasked := slices.DeleteFunc(slices.Clone(heads), func(head PullRequestHead) bool { return names[head.Number] != nil })
	if len(unasked) > 0 {
		saved, err := r.savedFileLists(ctx, repo, unasked, aged)
		if err != nil {
			r.logger.Warn("dispatch: merge window: choose the names of changed files to ask for", "repo", repo.full, "error", err)
		}
		var pages []windowFileNamesPageOf
		for i, list := range saved {
			if head := unasked[i]; list.byGraphQL(aged) {
				names[head.Number] = &windowFileNames{saved: list}
				pages = append(pages, windowFileNamesPageOf{head: head, of: names[head.Number]})
			}
		}
		r.askFileNamesPages(ctx, repo, pages, cost)
	}
	for _, head := range heads {
		if n := names[head.Number]; n != nil {
			n.take(head, n.first, 0)
		}
	}
}

func (r *WindowReconcile) askFurtherFileNames(ctx context.Context, repo windowRepo, heads []PullRequestHead, names map[int]*windowFileNames, cost *windowPassCost) {
	var pages []windowFileNamesPageOf
	for _, head := range heads {
		n := names[head.Number]
		if n == nil || n.byREST != "" {
			continue
		}
		for offset := windowFileNamesPage; offset < n.first.Files.TotalCount; offset += windowFileNamesPage {
			pages = append(pages, windowFileNamesPageOf{head: head, of: n, offset: offset})
		}
	}
	r.askFileNamesPages(ctx, repo, pages, cost)
}

type windowFileNamesPageOf struct {
	head   PullRequestHead
	of     *windowFileNames
	offset int
}

func (r *WindowReconcile) askFileNamesPages(ctx context.Context, repo windowRepo, pages []windowFileNamesPageOf, cost *windowPassCost) {
	for ctx.Err() == nil {
		pages = slices.DeleteFunc(pages, func(page windowFileNamesPageOf) bool { return page.of.byREST != "" })
		if len(pages) == 0 {
			return
		}
		asked := pages[:min(windowPullsPerQuery, len(pages))]
		pages = pages[len(asked):]
		numbers := make([]int, len(asked))
		for i, page := range asked {
			numbers[i] = page.head.Number
		}
		query, vars := windowPullsQuery(repo, numbers, func(i int) string {
			return "number state headRefOid baseRefName " + windowFilesSelection(asked[i].offset)
		})
		var data windowDirectRead
		started, err := r.queryFileNames(ctx, repo, query, vars, &data, cost)
		if err != nil {
			reason := windowRESTQueryFailed
			if _, limited := githubapp.AsRateLimit(err); limited {
				reason = windowRESTLimit
			}
			for _, page := range asked {
				page.of.byREST = cmp.Or(page.of.byREST, reason)
			}
			r.logger.Warn("dispatch: merge window: the names of changed files are not read by GraphQL; these lists go by REST",
				"repo", repo.full, "pull_requests", numbers, "error", err)
			continue
		}
		for i, page := range asked {
			pull := data.Repository.Pulls["p"+strconv.Itoa(i)]
			if page.offset == 0 {
				page.of.first, page.of.started = pull, started
			} else {
				page.of.take(page.head, pull, page.offset)
			}
		}
	}
}

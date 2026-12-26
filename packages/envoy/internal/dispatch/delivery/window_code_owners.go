package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var windowCodeOwnersPaths = [3]string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}

const (
	windowFileReads             = 100
	windowFileBootstrapRequests = 360
	windowFileReadTimeout       = 30 * time.Second
	windowAgedFileReads         = 10
	windowFileMaxAge            = 6 * time.Hour
)

var errWindowFileBootstrapBudgetSpent = errors.New("merge window file-list catch-up request allowance spent")

func (r *WindowReconcile) permitBootstrapFileRequest(ctx context.Context) error {
	permitted, err := deliverystore.PermitWindowFileBootstrap(ctx, r.pool, windowFileBootstrapRequests)
	if err == nil && !permitted {
		return errWindowFileBootstrapBudgetSpent
	}
	return err
}

func (r *WindowReconcile) readCodeOwners(ctx context.Context, repo windowRepo, base string, rules windowRulesRead, readFile bool, cost *windowPassCost) (fileRead bool, err error) {
	if !rules.reviews.CodeOwners || r.approvalCheck.CheckMode(rules.required) || !readFile {
		return readFile, nil
	}
	owners, err := r.readCodeOwnersFile(ctx, repo, base, cost)
	if windowReadEnds(ctx, err) {
		return false, err
	}
	if err != nil {
		r.logger.Warn("dispatch: merge window: read the CODEOWNERS file", "repo", repo.full, "base", base, "error", err)
		owners = deliverydata.WindowCodeOwners{Unread: err.Error()}
	}
	if err := deliverystore.WriteWindowCodeOwners(ctx, r.pool, repo.full, base, owners); err != nil {
		return false, err
	}
	return owners.Unread == "", nil
}

func (r *WindowReconcile) pruneWindowFiles(ctx context.Context, repo windowRepo) error {
	return deliverystore.PruneWindowFiles(ctx, r.pool, repo.full, windowReplayHorizon)
}

type windowFileBatch struct {
	repo  windowRepo
	heads []PullRequestHead
}

func (r *WindowReconcile) readPassFiles(outer context.Context, passEnd time.Time, repos []string, cost *windowPassCost) []error {
	if len(repos) == 0 {
		return nil
	}
	var waitingBatches, restBatches []windowFileBatch
	var errs []error
	start := r.clock.Now()
	choose, cancelChoose := r.clock.WithTimeout(outer, windowFileChooseTimeout)
	var unchosen []string
	chosen := make([]string, 0, len(repos))
	for _, full := range repos {
		if r.fileChoosing != nil {
			r.fileChoosing()
		}
		repo, heads, waiting, err := r.passFileHeads(choose, full)
		if err != nil {
			if choose.Err() == nil {
				errs = append(errs, fmt.Errorf("merge window %s: changed files: %w", full, err))
			} else {
				unchosen = append(unchosen, full)
			}
			continue
		}
		chosen = append(chosen, full)
		if waiting > 0 {
			waitingBatches = append(waitingBatches, windowFileBatch{repo, heads[:waiting]})
		}
		if waiting < len(heads) {
			restBatches = append(restBatches, windowFileBatch{repo, heads[waiting:]})
		}
	}
	if len(unchosen) > 0 && outer.Err() == nil {
		r.logger.Warn("dispatch: merge window: the choosing of the file reads ran out of its time; these repositories' files wait for the next pass",
			"repositories", unchosen, "bound", windowFileChooseTimeout)
	}
	cancelChoose()
	now := r.clock.Now()
	cost.filesChoosing = now.Sub(start)
	end := passEnd
	if least := now.Add(windowFileReadsLeast); least.After(end) {
		end = least
	}
	ctx, cancel := r.clock.WithDeadline(outer, end)
	defer cancel()
	var catchUp []windowFileBatch
	limited := make(map[string]bool)
	errs = append(errs, r.readFileBatches(ctx, append(waitingBatches, restBatches...), &catchUp, false, limited, cost)...)
	errs = append(errs, r.readFileBatches(ctx, catchUp, nil, false, limited, cost)...)
	r.readAgedPassFiles(ctx, chosen, limited, cost)
	return errs
}

func (r *WindowReconcile) readFileBatches(ctx context.Context, batches []windowFileBatch, catchUp *[]windowFileBatch, aged bool, limited map[string]bool, cost *windowPassCost) []error {
	var errs []error
	for _, batch := range batches {
		full := batch.repo.full
		if ctx.Err() != nil || limited[full] {
			cost.filesLeft += len(batch.heads)
			continue
		}
		var deferred []PullRequestHead
		var postpone *[]PullRequestHead
		if catchUp != nil {
			postpone = &deferred
		}
		err := r.readHeadsFiles(cost.requests.Observe(ctx, full), batch.repo, batch.heads, postpone, aged, cost)
		if _, ok := githubapp.AsRateLimit(err); ok {
			limited[full] = true
		}
		if err != nil {
			cost.filesLeft += len(deferred)
			if ctx.Err() == nil {
				errs = append(errs, fmt.Errorf("merge window %s: changed files: %w", full, err))
			}
		} else if len(deferred) != 0 {
			*catchUp = append(*catchUp, windowFileBatch{batch.repo, deferred})
		}
	}
	if catchUp != nil && len(limited) != 0 {
		*catchUp = slices.DeleteFunc(*catchUp, func(batch windowFileBatch) bool {
			if !limited[batch.repo.full] {
				return false
			}
			cost.filesLeft += len(batch.heads)
			return true
		})
	}
	return errs
}

func (r *WindowReconcile) readAgedPassFiles(ctx context.Context, repos []string, limited map[string]bool, cost *windowPassCost) {
	repos = slices.DeleteFunc(repos, func(repo string) bool { return limited[repo] })
	if len(repos) == 0 || ctx.Err() != nil {
		return
	}
	heads, err := deliverystore.ReadAgedWindowFiles(ctx, r.pool, repos, r.approvalCheck.Name, windowFileMaxAge, windowAgedFileReads)
	if err != nil {
		if ctx.Err() == nil {
			r.logger.Warn("dispatch: merge window: choose old file lists", "error", err)
		}
		return
	}
	var batches []windowFileBatch
	for _, record := range heads {
		head := PullRequestHeadFromRecord(record)
		if len(batches) == 0 || batches[len(batches)-1].repo.full != head.Repo {
			repo, err := settingRepo(head.Repo)
			if err != nil {
				if ctx.Err() == nil {
					r.logger.Warn("dispatch: merge window: choose old file lists", "error", err)
				}
				return
			}
			batches = append(batches, windowFileBatch{repo: repo})
		}
		batch := &batches[len(batches)-1]
		batch.heads = append(batch.heads, head)
	}
	if len(batches) != 0 {
		read, failed := cost.filesRead, cost.filesFailed
		errs := r.readFileBatches(ctx, batches, nil, true, limited, cost)
		r.logger.Info("dispatch: merge window old file listings",
			"files_read", cost.filesRead-read, "files_failed", cost.filesFailed-failed, "error", errors.Join(errs...))
	}
}

func (r *WindowReconcile) passFileHeads(ctx context.Context, full string) (windowRepo, []PullRequestHead, int, error) {
	repo, err := settingRepo(full)
	if err != nil {
		return repo, nil, 0, err
	}
	if required, err := r.codeOwnersRequired(ctx, full); err != nil || !required {
		return repo, nil, 0, err
	}
	read, err := ReadWindow(ctx, r.pool, full)
	if err != nil {
		return repo, nil, 0, err
	}
	failures, err := deliverystore.ReadWindowFileFailures(ctx, r.pool, full)
	if err != nil {
		return repo, nil, 0, err
	}
	type at struct {
		number     int
		head, base string
	}
	failed := map[at]time.Time{}
	catchingUp := map[at]bool{}
	for _, failure := range failures {
		key, when := at{failure.Number, failure.Head, failure.Base}, failure.FailedAt
		if when == nil {
			catchingUp[key] = true
		} else {
			failed[key] = *when
		}
	}
	reviews := windowReviewsOf(read)
	var required []string
	if read.Repository != nil {
		required = read.Repository.RequiredChecks
	}
	const (
		ordinaryWaiting = iota
		ordinaryRest
		catchUpWaiting
		catchUpRest
	)
	var groups [4][]PullRequestHead
	for _, p := range read.PullRequests {
		if p.FilesRead {
			continue
		}
		group := ordinaryWaiting
		if mergewindow.Ready(reviews(windowPullRequest(p), p), required, read.ApprovalCheck).Fact != mergewindow.UnreadCodeOwners {
			group = ordinaryRest
		}
		if catchingUp[at{p.Head.Number, p.Head.HeadSHA, p.Head.BaseRef}] {
			group += catchUpWaiting
		}
		groups[group] = append(groups[group], PullRequestHeadFromRecord(p.Head))
	}
	byFailure := func(a, b PullRequestHead) int {
		return failed[at{a.Number, a.HeadSHA, a.BaseRef}].Compare(failed[at{b.Number, b.HeadSHA, b.BaseRef}])
	}
	left := windowFileReads
	for i, group := range groups {
		slices.SortStableFunc(group, byFailure)
		groups[i] = group[:min(left, len(group))]
		left -= len(groups[i])
	}
	waiting := len(groups[ordinaryWaiting]) + len(groups[catchUpWaiting])
	heads := make([]PullRequestHead, 0, windowFileReads-left)
	for _, group := range [...]int{ordinaryWaiting, catchUpWaiting, ordinaryRest, catchUpRest} {
		heads = append(heads, groups[group]...)
	}
	return repo, heads, waiting, nil
}

func (r *WindowReconcile) readApprovedFiles(ctx context.Context, repo windowRepo, numbers []int, postpone *[]PullRequestHead, cost *windowPassCost) error {
	if required, err := r.codeOwnersRequired(ctx, repo.full); err != nil || !required {
		return err
	}
	records, err := deliverystore.ReadApprovedWindowFileHeads(ctx, r.pool, repo.full, numbers)
	if err != nil {
		return err
	}
	heads := make([]PullRequestHead, len(records))
	for i, record := range records {
		heads[i] = PullRequestHeadFromRecord(record)
	}
	return r.readHeadsFiles(ctx, repo, heads, postpone, false, cost)
}

func (r *WindowReconcile) codeOwnersRequired(ctx context.Context, full string) (bool, error) {
	found, codeOwners, required, err := deliverystore.ReadWindowCodeOwnersRequirement(ctx, r.pool, full)
	if err != nil || !found {
		return false, err
	}
	return codeOwners && !r.approvalCheck.CheckMode(required), nil
}

func (r *WindowReconcile) readHeadsFiles(ctx context.Context, repo windowRepo, heads []PullRequestHead, postpone *[]PullRequestHead, aged bool, cost *windowPassCost) error {
	recorded := false
	var stop error
	for i, head := range heads {
		begin := r.clock.Now()
		stored, capped, err := r.readPullFiles(ctx, repo, head, postpone, aged)
		if windowReadEnds(ctx, err) {
			cost.filesLeft += len(heads) - i
			stop = err
			break
		}
		if errors.Is(err, errWindowFileBootstrapBudgetSpent) {
			cost.filesLeft++
			continue
		}
		if err != nil {
			cost.filesFailed++
			r.logger.Warn("dispatch: merge window: read a pull request's files", "repo", repo.full, "number", head.Number, "head", head.HeadSHA, "error", err)
			continue
		}
		if !stored {
			continue
		}
		if capped {
			cost.filesCapped++
		} else {
			cost.filesRead++
		}
		cost.filesLongest = max(cost.filesLongest, r.clock.Now().Sub(begin))
		recorded = true
	}
	if recorded {
		writeCtx, cancel := r.clock.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		if err := deliverystore.NotifyWindow(writeCtx, r.pool, mergewindow.MergeWindowChannel, repo.full); err != nil {
			r.logger.Warn("dispatch: merge window: wake the evaluator after the file reads", "repo", repo.full, "error", err)
			stop = errors.Join(stop, err)
		}
	}
	return stop
}

func windowReadEnds(ctx context.Context, err error) bool {
	_, limited := githubapp.AsRateLimit(err)
	return err != nil && (limited || ctx.Err() != nil)
}

type windowBlob struct {
	Typename    string  `json:"__typename"`
	Text        *string `json:"text"`
	IsTruncated bool    `json:"isTruncated"`
	IsBinary    bool    `json:"isBinary"`
}

func (r *WindowReconcile) readCodeOwnersFile(ctx context.Context, repo windowRepo, base string, cost *windowPassCost) (deliverydata.WindowCodeOwners, error) {
	const blob = `__typename ...on Blob{text isTruncated isBinary}`
	query := `query($owner:String!,$name:String!,$root:String!,$a:String!,$b:String!,$c:String!){repository(owner:$owner,name:$name){` +
		`root:object(expression:$root){oid} a:object(expression:$a){` + blob + `} b:object(expression:$b){` + blob + `} c:object(expression:$c){` + blob + `}}rateLimit{cost}}`
	vars := map[string]any{"owner": repo.owner, "name": repo.name, "root": base}
	for i, path := range windowCodeOwnersPaths {
		vars[string(rune('a'+i))] = base + ":" + path
	}
	var data struct {
		Repository *struct {
			Root    *struct{ Oid string } `json:"root"`
			A, B, C *windowBlob
		} `json:"repository"`
	}
	if _, err := r.query(ctx, repo, query, vars, &data, cost); err != nil {
		return deliverydata.WindowCodeOwners{}, err
	}
	if data.Repository == nil {
		return deliverydata.WindowCodeOwners{}, fmt.Errorf("GitHub answered no repository %s", repo.gitHubName())
	}
	if data.Repository.Root == nil {
		return deliverydata.WindowCodeOwners{}, fmt.Errorf("GitHub answered no commit %s in %s", base, repo.gitHubName())
	}
	for i, found := range []*windowBlob{data.Repository.A, data.Repository.B, data.Repository.C} {
		if found == nil || found.Typename != "Blob" {
			continue
		}
		if found.IsTruncated || found.IsBinary || found.Text == nil {
			return deliverydata.WindowCodeOwners{}, fmt.Errorf("%s at %s is binary or too large to read", windowCodeOwnersPaths[i], base)
		}
		return deliverydata.WindowCodeOwners{Path: windowCodeOwnersPaths[i], Content: *found.Text}, nil
	}
	return deliverydata.WindowCodeOwners{}, nil
}

func (r *WindowReconcile) readPullFiles(outer context.Context, repo windowRepo, head PullRequestHead, postpone *[]PullRequestHead, aged bool) (stored, capped bool, err error) {
	ctx, cancel := r.clock.WithTimeout(outer, windowFileReadTimeout)
	defer cancel()
	defer func() {
		if err != nil && !windowReadEnds(outer, err) && !errors.Is(err, errWindowFileBootstrapBudgetSpent) {
			if failureErr := deliverystore.RecordWindowFileFailure(outer, r.pool, repo.full, head.Number, head.HeadSHA, head.BaseRef); failureErr != nil {
				err = errors.Join(err, fmt.Errorf("record the failed read: %w", failureErr))
			}
		}
	}()
	read, err := deliverystore.ReadWindowFileState(ctx, r.pool, repo.full, head.Number, head.HeadSHA, head.BaseRef, aged)
	if err != nil {
		return false, false, err
	}
	started, current, counts, catchUp := read.Started, read.Current, read.Counts, read.CatchUp
	if aged {
		if current == nil || started.Sub(*current) < windowFileMaxAge {
			return false, false, nil
		}
	} else if current != nil {
		return false, false, nil
	}
	if catchUp {
		if postpone != nil {
			*postpone = append(*postpone, head)
			return false, false, nil
		}
		ctx = githubapp.WithRESTRequestPermit(ctx, r.permitBootstrapFileRequest)
	}
	listed, err := ListPullRequestFiles(ctx, r.clock, r.github, repo.owner, repo.name, head.Number)
	var tooLarge *githubapp.PullRequestFilesPageTooLargeError
	pageTooLarge := errors.As(err, &tooLarge)
	if err != nil && !pageTooLarge {
		return false, false, err
	}
	token, err := r.github.RepositoryToken(ctx, repo.owner, repo.name)
	if err != nil {
		return false, false, err
	}
	pull, err := fetchPullRequestPayload(ctx, r.clock, r.github, token, repo.owner, repo.name, head.Number)
	if err != nil {
		return false, false, err
	}
	if pull.Head.SHA != head.HeadSHA || pull.Base.Ref != head.BaseRef {
		return false, false, fmt.Errorf("GitHub's #%d is at %s on %s after its files were listed, not at %s on %s", head.Number, pull.Head.SHA, pull.Base.Ref, head.HeadSHA, head.BaseRef)
	}
	unread := ""
	var files []string
	switch {
	case pageTooLarge:
		unread = fmt.Sprintf("a page of GitHub's file list passes the %d-byte bound", tooLarge.Limit)
	case len(listed) >= PullRequestFilesMost && pull.ChangedFiles > PullRequestFilesMost:
		unread = fmt.Sprintf("GitHub lists %d of its %d files, the most it lists", len(listed), pull.ChangedFiles)
	default:
		files = make([]string, 0, len(listed))
		for _, f := range listed {
			files = append(files, f.Filename)
		}
		slices.Sort(files)
		files = slices.Compact(files)
		if pull.ChangedFiles != len(files) {
			return false, false, fmt.Errorf("GitHub lists %d entries of #%d naming %d files, but counts %d", len(listed), head.Number, len(files), pull.ChangedFiles)
		}
		named := len(files)
		for _, f := range listed {
			if f.PreviousFilename != "" {
				files = append(files, f.PreviousFilename)
			}
		}
		if len(files) > named {
			slices.Sort(files)
			files = slices.Compact(files)
		}
	}
	if aged {
		if unread != "" {
			return false, false, errors.New(unread)
		}
		if pull.State != "open" {
			return false, false, nil
		}
		stored, err := r.replaceAgedFileList(ctx, head, pull, files, *current, started, counts)
		return stored, false, err
	}
	err = deliverystore.WriteWindowFiles(ctx, r.pool,
		repo.full, head.Number, head.HeadSHA, head.BaseRef, append([]string{}, files...), unread, started, pull.ChangedFiles, pull.Additions, pull.Deletions)
	return err == nil, unread != "", err
}

func (r *WindowReconcile) replaceAgedFileList(ctx context.Context, head PullRequestHead, pull pullRequestPayload, files []string, previous, started time.Time, counts []*int64) (bool, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := lockWindowBase(ctx, tx, head.Repo); err != nil {
		return false, err
	}
	if err := lockWindowFacts(ctx, tx, head.Repo, head.Number); err != nil {
		return false, err
	}
	wrote, err := deliverystore.ReplaceAgedWindowFiles(ctx, tx,
		head.Repo, head.Number, head.HeadSHA, head.BaseRef, files, started, pull.ChangedFiles, pull.Additions, pull.Deletions, previous, counts)
	if err != nil || !wrote {
		return false, err
	}
	err = tx.Commit(ctx)
	return err == nil, err
}

func readWindowCodeOwners(ctx context.Context, q store.Queryer, read *deliverydata.WindowRead, repo string) error {
	owners, files, err := deliverystore.ReadWindowCodeOwners(ctx, q, repo)
	if err != nil {
		return err
	}
	read.CodeOwners = owners
	byNumber := make(map[int]int, len(read.PullRequests))
	for i, p := range read.PullRequests {
		byNumber[p.Head.Number] = i
	}
	for _, file := range files {
		if i, ok := byNumber[file.Number]; ok {
			p := &read.PullRequests[i]
			if p.Head.HeadSHA != file.Head || p.Head.BaseRef != file.Base {
				continue
			}
			p.Files, p.FilesUnread, p.FilesRead = file.Files, file.Unread, true
		}
	}
	return nil
}

func windowReviewsOf(read deliverydata.WindowRead) func(mergewindow.PullRequest, deliverydata.WindowPullRequest) mergewindow.PullRequest {
	var rules mergewindow.ReviewRules
	var required []string
	if read.Repository != nil {
		rules, required = read.Repository.Reviews, read.Repository.RequiredChecks
	}
	if read.Repository != nil && !read.Repository.ReviewsRead {
		return func(pr mergewindow.PullRequest, _ deliverydata.WindowPullRequest) mergewindow.PullRequest {
			pr.ReviewRules = rules
			pr.Unread = append(slices.Clone(pr.Unread), mergewindow.UnreadReviewRules)
			slices.Sort(pr.Unread)
			return pr
		}
	}
	if !rules.CodeOwners || read.ApprovalCheck.CheckMode(required) {
		return func(pr mergewindow.PullRequest, _ deliverydata.WindowPullRequest) mergewindow.PullRequest {
			pr.ReviewRules = rules
			return pr
		}
	}
	recorded := read.CodeOwners != nil && read.CodeOwners.Unread == ""
	var owners mergewindow.CodeOwners
	if recorded {
		owners = mergewindow.ParseCodeOwners(read.CodeOwners.Content)
	}
	return func(pr mergewindow.PullRequest, p deliverydata.WindowPullRequest) mergewindow.PullRequest {
		pr.ReviewRules = rules
		if recorded && p.FilesRead && p.FilesUnread == "" {
			pr.CodeOwners = owners.Sets(p.Files)
			return pr
		}
		pr.Unread = append(slices.Clone(pr.Unread), mergewindow.UnreadCodeOwners)
		slices.Sort(pr.Unread)
		return pr
	}
}

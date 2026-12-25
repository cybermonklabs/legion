package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
)

const loopSeedFileName = "loopseed.seed.json"

const loopThreadSample = 128

type loopSeed struct {
	Plan               string             `json:"plan"`
	PlanID             string             `json:"plan_id"`
	Source             string             `json:"source"`
	SourceSHA256       string             `json:"source_sha256"`
	Seed               uint64             `json:"seed"`
	Project            string             `json:"project"`
	ThreadsPerProposal int                `json:"threads_per_proposal"`
	SearchTerms        []string           `json:"search_terms"`
	StatusTerms        []string           `json:"status_terms"`
	Proposals          []loopSeedProposal `json:"proposals"`
	Missing            loopSeedMissing    `json:"missing"`

	picks                [loopNeedCount]loopPicks
	searchEsc, statusEsc []string
}

type loopSeedProposal struct {
	Index           int            `json:"index"`
	Name            string         `json:"name"`
	Key             string         `json:"key"`
	LiveInDriver    bool           `json:"live_in_driver"`
	IDs             int            `json:"ids"`
	Parts           []loopSeedPart `json:"parts"`
	LastPart        int            `json:"last_part"`
	SpareQuotes     []string       `json:"spare_quotes"`
	ReviewPages     []loopSeedPage `json:"review_pages"`
	ReviewIndex     string         `json:"review_index_artifact_id"`
	OpenThreads     []string       `json:"open_thread_ids"`
	ResolvedThreads []string       `json:"resolved_thread_ids"`
}

type loopSeedPart struct {
	Index      int    `json:"index"`
	ArtifactID string `json:"artifact_id"`
	Slug       string `json:"slug"`
}

type loopSeedPage struct {
	Index      int    `json:"index"`
	ArtifactID string `json:"artifact_id"`
	Bytes      int64  `json:"bytes"`
}

type loopSeedMissing struct {
	Issues                         int `json:"issues"`
	Parts                          int `json:"parts"`
	LastParts                      int `json:"last_parts"`
	Threads                        int `json:"threads"`
	Resolves                       int `json:"resolves"`
	ReviewPages                    int `json:"review_pages"`
	ReviewIndexes                  int `json:"review_indexes"`
	ProposalsWithoutPart           int `json:"proposals_without_part"`
	ProposalsWithoutReviewPage     int `json:"proposals_without_review_page"`
	ProposalsWithoutReviewIndex    int `json:"proposals_without_review_index"`
	ProposalsWithoutOpenThread     int `json:"proposals_without_open_thread"`
	ProposalsWithoutResolvedThread int `json:"proposals_without_resolved_thread"`
}

type loopNeed int

const (
	loopNeedAny loopNeed = iota
	loopNeedPart
	loopNeedLastPart
	loopNeedReviewPage
	loopNeedReviewIndex
	loopNeedOpenThread
	loopNeedResolvedThread
	loopNeedCount
)

var loopNeedNames = [loopNeedCount]string{
	"an issue key",
	"a part document",
	"a spare quote row on its last part document",
	"a review page",
	"a review index",
	"an open thread",
	"a resolved thread",
}

func (pr *loopSeedProposal) serves(need loopNeed) bool {
	switch need {
	case loopNeedPart:
		return len(pr.Parts) > 0
	case loopNeedLastPart:
		return pr.LastPart >= 0 && len(pr.SpareQuotes) > 0
	case loopNeedReviewPage:
		return len(pr.ReviewPages) > 0
	case loopNeedReviewIndex:
		return pr.ReviewIndex != ""
	case loopNeedOpenThread:
		return len(pr.OpenThreads) > 0
	case loopNeedResolvedThread:
		return len(pr.ResolvedThreads) > 0
	}
	return true
}

type loopPicks struct {
	at    []int
	cum   []float64
	total float64
}

type loopIDRows interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func readLoopIDs(ctx context.Context, q loopIDRows, planID string) (map[string]string, error) {
	rows, err := q.Query(ctx, `select path, local_id from public.loadtest_loop_ids where plan = $1 and kind <> $2`,
		planID, loopKindReply)
	if err != nil {
		return nil, fmt.Errorf("read public.loadtest_loop_ids: %w", err)
	}
	defer rows.Close()
	ids := map[string]string{}
	var path, local string
	for rows.Next() {
		if err := rows.Scan(&path, &local); err != nil {
			return nil, fmt.Errorf("read public.loadtest_loop_ids: %w", err)
		}
		ids[path] = local
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read public.loadtest_loop_ids: %w", err)
	}
	return ids, nil
}

func loopPlanRow(pr *loopProposal) loopRow {
	return loopRow{IDs: pr.IDs, LiveIDs: pr.LiveIDs, Met: pr.Met, Rejected: pr.Rejected,
		Parked: pr.Parked, Withdrawn: pr.Withdrawn, Other: pr.Other,
		ThreadBytes: pr.ThreadBytes, ReplyLines: pr.ReplyLines}
}

func loopSample(ids []string, n int) []string {
	if len(ids) <= n {
		return ids
	}
	out := make([]string, n)
	for i := range out {
		out[i] = ids[i*len(ids)/n]
	}
	return out
}

func buildLoopSeed(plan string, p *loopPlan, ids map[string]string, threadsPer int) (*loopSeed, error) {
	planID := loopPlanID(p)
	project, ok := ids[loopKindProject]
	if !ok {
		return nil, fmt.Errorf("the id map holds no project of plan %s: write the seed first (loadgen loop-seed-write)", planID)
	}
	ls := &loopSeed{
		Plan: plan, PlanID: planID, Source: p.Source, SourceSHA256: p.SourceSHA256, Seed: p.Seed,
		Project: project, ThreadsPerProposal: threadsPer,
		SearchTerms: make([]string, 0, len(p.Proposals)),
		StatusTerms: loopStatusNames[:],
		Proposals:   make([]loopSeedProposal, 0, len(p.Proposals)),
	}
	pages := map[int][]loopReviewPage{}
	for _, page := range p.ReviewPages {
		pages[page.Proposal] = append(pages[page.Proposal], page)
	}
	indexes := map[int]bool{}
	for _, ix := range p.ReviewIndexes {
		indexes[ix.Proposal] = true
	}
	for i := range p.Proposals {
		pr := &p.Proposals[i]
		ls.SearchTerms = append(ls.SearchTerms, pr.Name)
		sp := loopSeedProposal{
			Index: i, Name: pr.Name, Key: ids[loopIssuePath(i)], LiveInDriver: pr.LiveInDriver,
			IDs: pr.IDs, LastPart: -1,
		}
		if sp.Key == "" {
			ls.Missing.Issues++
		}
		ls.exportParts(pr, &sp, ids)
		ls.exportThreads(p.Seed, pr, &sp, ids)
		ls.exportReview(pr, &sp, pages[i], indexes[i], ids)
		ls.Proposals = append(ls.Proposals, sp)
	}
	return ls, nil
}

func (ls *loopSeed) exportParts(pr *loopProposal, sp *loopSeedProposal, ids map[string]string) {
	for part := range pr.Parts {
		id, ok := ids[loopPartPath(sp.Index, part)]
		if !ok {
			ls.Missing.Parts++
			continue
		}
		if part == len(pr.Parts)-1 {
			sp.LastPart = len(sp.Parts)
		}
		sp.Parts = append(sp.Parts, loopSeedPart{Index: part, ArtifactID: id, Slug: loopPartName(part)})
	}
	if len(pr.Parts) > 0 && len(sp.Parts) == 0 {
		ls.Missing.ProposalsWithoutPart++
	}
	if sp.LastPart < 0 {
		ls.Missing.LastParts++
		return
	}
	for s := range pr.Parts[len(pr.Parts)-1].SpareQuotes {
		sp.SpareQuotes = append(sp.SpareQuotes, loopSpareRow(sp.Index, s))
	}
}

func (ls *loopSeed) exportThreads(seed uint64, pr *loopProposal, sp *loopSeedProposal, ids map[string]string) {
	if pr.IDs == 0 {
		return
	}
	statuses := loopStatuses(seed, sp.Index, loopPlanRow(pr))
	var open, resolved []string
	for part := range pr.Parts {
		pt := &pr.Parts[part]
		for j := pt.FirstThread; j < pt.FirstThread+pt.Threads; j++ {
			id, ok := ids[loopThreadPath(sp.Index, part, j)]
			if !ok {
				ls.Missing.Threads++
				continue
			}
			if statuses[j] == loopStatusLive {
				open = append(open, id)
				continue
			}
			if _, ok := ids[loopResolvePath(sp.Index, part, j)]; !ok {
				ls.Missing.Resolves++
				continue
			}
			resolved = append(resolved, id)
		}
	}
	sp.OpenThreads = loopSample(open, ls.ThreadsPerProposal)
	sp.ResolvedThreads = loopSample(resolved, ls.ThreadsPerProposal)
	if pr.LiveIDs > 0 && len(open) == 0 {
		ls.Missing.ProposalsWithoutOpenThread++
	}
	if pr.IDs > pr.LiveIDs && len(resolved) == 0 {
		ls.Missing.ProposalsWithoutResolvedThread++
	}
}

func (ls *loopSeed) exportReview(pr *loopProposal, sp *loopSeedProposal, pages []loopReviewPage, hasIndex bool, ids map[string]string) {
	for _, page := range pages {
		id, ok := ids[loopPagePath(sp.Index, page.Index)]
		if !ok {
			ls.Missing.ReviewPages++
			continue
		}
		sp.ReviewPages = append(sp.ReviewPages,
			loopSeedPage{Index: page.Index, ArtifactID: id, Bytes: page.Bytes})
	}
	if len(pages) > 0 && len(sp.ReviewPages) == 0 {
		ls.Missing.ProposalsWithoutReviewPage++
	}
	if !hasIndex {
		return
	}
	if id, ok := ids[loopIndexPath(sp.Index)]; ok {
		sp.ReviewIndex = id
		return
	}
	ls.Missing.ReviewIndexes++
	ls.Missing.ProposalsWithoutReviewIndex++
}

func readLoopSeed(path string) (*loopSeed, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read loop seed: %w", err)
	}
	var ls loopSeed
	if err := json.Unmarshal(b, &ls); err != nil {
		return nil, fmt.Errorf("loop seed %s: %w", path, err)
	}
	if ls.Project == "" {
		return nil, fmt.Errorf("loop seed %s names no project", path)
	}
	if len(ls.Proposals) == 0 {
		return nil, fmt.Errorf("loop seed %s holds no proposal", path)
	}
	if len(ls.SearchTerms) == 0 || len(ls.StatusTerms) == 0 {
		return nil, fmt.Errorf("loop seed %s holds no search term or no status term", path)
	}
	return &ls, nil
}

func (ls *loopSeed) prepare() int {
	before := len(ls.Proposals)
	ls.Proposals = slices.DeleteFunc(ls.Proposals, func(pr loopSeedProposal) bool { return pr.Key == "" })
	ls.picks = [loopNeedCount]loopPicks{}
	for need := loopNeedAny; need < loopNeedCount; need++ {
		p := &ls.picks[need]
		for i := range ls.Proposals {
			if !ls.Proposals[i].serves(need) {
				continue
			}
			p.at = append(p.at, i)
			p.total += float64(ls.Proposals[i].IDs)
			p.cum = append(p.cum, p.total)
		}
	}
	ls.searchEsc = make([]string, len(ls.SearchTerms))
	for i, term := range ls.SearchTerms {
		ls.searchEsc[i] = url.QueryEscape(term)
	}
	ls.statusEsc = make([]string, len(ls.StatusTerms))
	for i, term := range ls.StatusTerms {
		ls.statusEsc[i] = url.QueryEscape(term)
	}
	return before - len(ls.Proposals)
}

func (ls *loopSeed) servingProposals(need loopNeed) int { return len(ls.picks[need].at) }

func (ls *loopSeed) pick(need loopNeed, x float64) int {
	p := &ls.picks[need]
	if p.total <= 0 {
		return p.at[min(int(x*float64(len(p.at))), len(p.at)-1)]
	}
	target := x * p.total
	i := sort.Search(len(p.cum), func(i int) bool { return target < p.cum[i] })
	return p.at[min(i, len(p.at)-1)]
}

func (ls *loopSeed) refuseKind(kind string) string {
	switch kind {
	case kindComment:
		return ""
	case kindVerdict:
		return ls.refuseNeed(loopNeedReviewPage, "a verdict writes a new version of a review page")
	case kindRequirement:
		return ls.refuseNeed(loopNeedLastPart, "a requirement thread anchors on a spare quote row of a last part document")
	case kindStatus:
		if why := ls.refuseNeed(loopNeedOpenThread, "a status change replies in an open thread and resolves it"); why != "" {
			return why
		}
		return ls.refuseNeed(loopNeedResolvedThread, "a status change of 1.2% replies alone in a resolved thread, which reopens it")
	}
	return fmt.Sprintf("a loop seed holds nothing a %s write reads: its kinds are %s, %s, %s and %s",
		kind, kindComment, kindVerdict, kindRequirement, kindStatus)
}

func (ls *loopSeed) refuseNeed(need loopNeed, why string) string {
	if ls.servingProposals(need) > 0 {
		return ""
	}
	return fmt.Sprintf("no proposal holds %s: %s", loopNeedNames[need], why)
}

func (ls *loopSeed) seedFile() seedFile {
	sf := seedFile{Projects: []string{ls.Project}, Issues: make([]seedIssue, len(ls.Proposals))}
	for i := range ls.Proposals {
		pr := &ls.Proposals[i]
		is := seedIssue{Key: pr.Key, Project: ls.Project, SpecName: specName}
		if len(pr.Parts) > 0 {
			is.ArtifactID = pr.Parts[0].ArtifactID
		}
		sf.Issues[i] = is
	}
	return sf
}

func (ls *loopSeed) searchTerm(r *rand.Rand) string {
	return ls.searchEsc[r.IntN(len(ls.searchEsc))]
}

func (ls *loopSeed) statusTerm(r *rand.Rand) string {
	return ls.statusEsc[r.IntN(len(ls.statusEsc))]
}

type loopSeedExportFlags struct {
	plan, pg, pgFile, out string
	pgGiven               argvFlag
	threads               int
}

func (f *loopSeedExportFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.plan, "plan", "", "the plan the seed was written from (loopseed.plan.json)")
	f.pgGiven.register(fs, "pg", &f.pg, pgValueRefusal, "direct Postgres URL of the database public.loadtest_loop_ids was written to, with no password in it")
	fs.StringVar(&f.pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	fs.StringVar(&f.out, "out", "", "the loop seed's path (default $LOADTEST_ROOT/"+loopSeedFileName+")")
	fs.IntVar(&f.threads, "threads-per-proposal", loopThreadSample, "open and resolved thread ids recorded per proposal")
}

func (f *loopSeedExportFlags) resolve() error {
	if err := readCredentials(credentialFile{"-pg", "-pg-file", f.pgFile, &f.pg}); err != nil {
		return err
	}
	if f.plan == "" || f.pg == "" {
		return fmt.Errorf("-plan and -pg (or -pg-file) are required")
	}
	if _, ok := parsePG(f.pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(f.pg))
	}
	if f.threads < 1 {
		return fmt.Errorf("-threads-per-proposal must be at least 1")
	}
	if f.out == "" {
		f.out = filepath.Join(loadtestRoot(), loopSeedFileName)
	}
	return nil
}

func runLoopSeedExport(args []string) error {
	fs := newCommandFlagSet("loop-seed-export", "-plan <file> (-pg <url> | -pg-file <file>) [flags]", "Reads the seed ID mapping from Postgres. Writes loopseed.seed.json with the IDs, quote rows and search terms for loadgen run -loop-seed.")
	var f loopSeedExportFlags
	f.register(fs)
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}

	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := f.resolve(); err != nil {
		return err
	}
	p, err := readLoopPlan(f.plan)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(f.out), 0o755); err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, f.pg)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	ids, err := readLoopIDs(ctx, conn, loopPlanID(p))
	if err != nil {
		return err
	}
	ls, err := buildLoopSeed(f.plan, p, ids, f.threads)
	if err != nil {
		return err
	}
	lg := newLogger("loop-seed-export")
	writeJSONFile(f.out, ls, 0o644, lg)
	lg.Printf("%d proposals of project %s, %d id-map rows, missing %s: %s",
		len(ls.Proposals), ls.Project, len(ids), ls.Missing.summary(), f.out)
	return nil
}

func (m loopSeedMissing) summary() string {
	var parts []string
	for _, c := range []struct {
		name string
		n    int
	}{
		{"issues", m.Issues}, {"parts", m.Parts}, {"last parts", m.LastParts},
		{"threads", m.Threads}, {"resolves", m.Resolves},
		{"review pages", m.ReviewPages}, {"review indexes", m.ReviewIndexes},
	} {
		if c.n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", c.n, c.name))
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

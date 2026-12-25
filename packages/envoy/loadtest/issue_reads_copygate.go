package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The copy's gate (loadgen issue-reads-copy-gate) reads a seeded copy of R7 before any clock and
// fails the run where the copy holds less than the read it was seeded to: the issues with links,
// the rows of refs and block_refs that point into an issue, each of the read's three issues'
// sizes, links by arm, links and rank in the fill's order, the links of the issues ahead of the
// last of the three, and, for filler issues drawn at random, links in the mix of arms of the read's
// first issue and of the total the seed wrote. Every floor is the read's: the gate holds no number
// of production's, so a small read passes with its own.

// copyRead is the read a copy is judged against: census-r7-jsonl@v2's lines links_by_rank and
// links_spread, and census.sql's issue part's line of each of its three issues, each key the
// copy's.
type copyRead struct {
	IssuesWithLinks int
	Rows            int
	Three           []copyRankedIssue
	Ahead           []int
	Issues          map[string]censusIssueLine
}

// copyRankedIssue is one of the read's three issues: its key, its links and its rank in the fill's
// order.
type copyRankedIssue struct {
	Key   string `json:"key"`
	Links int    `json:"links"`
	Rank  int    `json:"rank"`
}

// censusIssueLine is the members of census.sql's issue part the gate reads of an issue: its sizes
// and its backlink count's arms.
type censusIssueLine struct {
	Part      string    `json:"part"`
	Key       string    `json:"key"`
	Documents kindSizes `json:"documents"`
	Files     kindSizes `json:"files"`
	Images    kindSizes `json:"images"`
	Versions  int       `json:"versions"`
	Comments  int       `json:"comments"`
	Asks      struct {
		All      int `json:"all"`
		Answered int `json:"answered"`
		Resolved int `json:"resolved"`
	} `json:"asks"`
	Children int `json:"children"`
	Subtree  struct {
		Size  int `json:"size"`
		Depth int `json:"depth"`
	} `json:"subtree"`
	Blocks       int            `json:"blocks"`
	BacklinkArms map[string]int `json:"backlink_arms"`
}

// kindSizes is the count of an issue's artifacts of one kind and of their versions.
type kindSizes struct {
	Count    int `json:"count"`
	Versions int `json:"versions"`
}

// sizes is the line's sizes the gate floors, by name, in the order it prints them: each kind's
// artifacts and versions, every version, the comments, the asks in all and answered and resolved,
// the children, the subtree's size and depth, the issues it blocks, and each arm of the backlink
// count by its name, their total among them.
func (l censusIssueLine) sizes() []namedCount {
	counts := []namedCount{
		{"documents", l.Documents.Count}, {"document versions", l.Documents.Versions},
		{"files", l.Files.Count}, {"file versions", l.Files.Versions},
		{"images", l.Images.Count}, {"image versions", l.Images.Versions},
		{"versions", l.Versions}, {"comments", l.Comments},
		{"asks", l.Asks.All}, {"answered asks", l.Asks.Answered}, {"resolved asks", l.Asks.Resolved},
		{"children", l.Children}, {"subtree size", l.Subtree.Size}, {"subtree depth", l.Subtree.Depth},
		{"blocked issues", l.Blocks},
	}
	for _, arm := range slices.Sorted(maps.Keys(l.BacklinkArms)) {
		counts = append(counts, namedCount{"arm " + arm, l.BacklinkArms[arm]})
	}
	return counts
}

type namedCount struct {
	name  string
	count int
}

// readCopyRead is the read the JSON lines at path hold: its links_by_rank and links_spread lines,
// each once, and an issue line of each of the three; a line of any other part is read past.
func readCopyRead(path string) (copyRead, error) {
	file, err := os.Open(path)
	if err != nil {
		return copyRead{}, err
	}
	defer func() { _ = file.Close() }()
	return decodeCopyRead(file, path)
}

func decodeCopyRead(r io.Reader, name string) (copyRead, error) {
	read := copyRead{Issues: map[string]censusIssueLine{}}
	var ranked, spread bool
	decoder := json.NewDecoder(r)
	for {
		var raw json.RawMessage
		switch err := decoder.Decode(&raw); {
		case errors.Is(err, io.EOF):
			return read, read.refusal(name, ranked, spread)
		case err != nil:
			return copyRead{}, fmt.Errorf("decode the read %s: %w", name, err)
		}
		var line struct {
			Part            string            `json:"part"`
			IssuesWithLinks int               `json:"issues_with_links"`
			Rows            int               `json:"rows"`
			Three           []copyRankedIssue `json:"three"`
			Ahead           []int             `json:"ahead"`
		}
		if err := json.Unmarshal(raw, &line); err != nil {
			return copyRead{}, fmt.Errorf("decode the read %s: %w", name, err)
		}
		switch line.Part {
		case "links_by_rank":
			if ranked {
				return copyRead{}, fmt.Errorf("the read %s holds two lines of links_by_rank", name)
			}
			ranked, read.IssuesWithLinks, read.Rows, read.Three = true, line.IssuesWithLinks, line.Rows, line.Three
		case "links_spread":
			if spread {
				return copyRead{}, fmt.Errorf("the read %s holds two lines of links_spread", name)
			}
			spread, read.Ahead = true, line.Ahead
		case "issue":
			var issue censusIssueLine
			if err := json.Unmarshal(raw, &issue); err != nil {
				return copyRead{}, fmt.Errorf("decode the read %s: %w", name, err)
			}
			read.Issues[issue.Key] = issue
		}
	}
}

// refusal is the first rule the read breaks, or nil: it holds both links lines, one to three
// issues, the last the deepest, an issue line of each, and an ahead list of every issue ahead of
// the last, most first.
func (r copyRead) refusal(name string, ranked, spread bool) error {
	switch {
	case !ranked || !spread:
		return fmt.Errorf("the read %s holds no line of links_by_rank or no line of links_spread", name)
	case len(r.Three) == 0 || len(r.Three) > 3:
		return fmt.Errorf("the read %s names %d issues in links_by_rank, and a read names one to three", name, len(r.Three))
	}
	last := r.Three[len(r.Three)-1]
	for index, issue := range r.Three {
		if _, held := r.Issues[issue.Key]; !held {
			return fmt.Errorf("the read %s holds no issue line of %s", name, issue.Key)
		}
		if issue.Rank < 1 || (index < len(r.Three)-1 && issue.Rank >= last.Rank) {
			return fmt.Errorf("the read %s ranks %s at %d, and the last of its three, %s, at %d", name, issue.Key, issue.Rank, last.Key, last.Rank)
		}
	}
	if len(r.Ahead) != last.Rank-1 {
		return fmt.Errorf("the read %s's ahead holds %d issues, and %s ranks %d", name, len(r.Ahead), last.Key, last.Rank)
	}
	for index := 1; index < len(r.Ahead); index++ {
		if r.Ahead[index] > r.Ahead[index-1] {
			return fmt.Errorf("the read %s's ahead is not most first at %d", name, index+1)
		}
	}
	return nil
}

// linksFloor is the links the copy must hold of one of the three: the more of its two readings,
// links_by_rank's and the ahead list's at its rank, where the list holds it.
func (r copyRead) linksFloor(issue copyRankedIssue) int {
	if issue.Rank <= len(r.Ahead) {
		return max(issue.Links, r.Ahead[issue.Rank-1])
	}
	return issue.Links
}

// copyIssueLinks is one issue's rows of refs and block_refs that point into it.
type copyIssueLinks struct {
	Key   string
	Links int
}

// copyLinksStatement is the gate's copy of refs' backlinkIssueLinksSQL, the links the fill ranks
// the issues by, unexported there: each issue's rows of refs and block_refs that point at it.
const copyLinksStatement = `
	with links (key, n) as (
		select l.to_id, pg_catalog.count(*) from (
			select r.to_id from public.refs r where r.to_kind = 'issue'
			union all
			select b.to_id from public.block_refs b where b.to_kind = 'issue'
		) l (to_id) group by l.to_id
	)
	select i.key, links.n::int from public.issues i join links on links.key = i.key`

// fillOrder sorts issues as the fill takes them (refs' backlinkFillRankSQL): the most links
// first, then by key collate "C", byte by byte, which is Go's order of strings.
func fillOrder(issues []copyIssueLinks) {
	slices.SortFunc(issues, func(a, b copyIssueLinks) int {
		return cmp.Or(cmp.Compare(b.Links, a.Links), strings.Compare(a.Key, b.Key))
	})
}

// copyFillerRecord is one filler issue as the seed wrote it (seed-issue-shape's
// ISSUE_SHAPE_FILLER_OUT): its key, its links and the count of each arm its links feed.
type copyFillerRecord struct {
	Key   string         `json:"key"`
	Links int            `json:"links"`
	Arms  map[string]int `json:"arms"`
}

// copyCounts is what the gate read of a copy: every issue with links in the fill's order, the
// census line of each of the read's three, and the census line of each filler issue drawn.
type copyCounts struct {
	Ranked []copyIssueLinks
	Three  map[string]censusIssueLine
	Filler []drawnFillerIssue
}

// drawnFillerIssue is a filler issue drawn: as the seed wrote it, and as census.sql read it.
type drawnFillerIssue struct {
	Record copyFillerRecord
	Line   censusIssueLine
}

// gateVerdict is one count of the gate: the copy's, the floor the read gives it, and whether it
// fails the run, with what it fails by where a count alone does not say.
type gateVerdict struct {
	Name   string `json:"name"`
	Copy   int    `json:"copy"`
	Floor  int    `json:"floor"`
	Fails  bool   `json:"fails"`
	Detail string `json:"detail,omitempty"`
}

// copyLinkArms are the backlink count's arms a link into an issue feeds, by census.sql's names: an
// item's held mention in its kind's arm at each current block, a current block relation in
// block_tuples, a refs row no block holds in unheld_mentions, and a block_refs row that names no
// node in unnoded_block_refs.
var copyLinkArms = []string{"comment_links", "block_tuples", "message_links", "ask_links", "unheld_mentions", "unnoded_block_refs"}

// mixPoints is how far an arm's share of a filler issue's arms may lie from the mix's share, in
// points of a hundred.
const mixPoints = 2.0

// armsOffMix is a line for each arm of copyLinkArms whose count in arms lies more than mixPoints
// from mix's share of their total and a whole link or more from the count that share gives that
// total. A filler issue of a few links cannot hold any share closer than one link (one link of
// five is 20 points), so the nearest whole count either side of the share passes, which the seed's
// filler holds each arm at (its largest remainder); a filler written as bare refs rows, every link
// an unheld mention, lies a whole link or more off at any size and fails.
func armsOffMix(arms, mix map[string]int) []string {
	total, mixTotal := 0, 0
	for _, arm := range copyLinkArms {
		total, mixTotal = total+arms[arm], mixTotal+mix[arm]
	}
	if mixTotal == 0 {
		return []string{"the mix holds no link"}
	}
	var off []string
	for _, arm := range copyLinkArms {
		share := float64(mix[arm]) / float64(mixTotal)
		if math.Abs(float64(arms[arm])-share*float64(total)) < 1 ||
			(total > 0 && math.Abs(float64(arms[arm])/float64(total)-share)*100 <= mixPoints) {
			continue
		}
		off = append(off, fmt.Sprintf("%s %d of %d, the mix's share %.2f%%", arm, arms[arm], total, share*100))
	}
	return off
}

// judgeCopy is every count of the gate, in order: the copy's issues with links and rows; each of
// the three's links and rank, and each of its sizes and arms (censusIssueLine.sizes); the links of
// the issues ahead of the last of the three; and each drawn filler issue's arms against the mix of
// the read's first issue, and their total against the seed's. A count of the copy below its floor,
// a rank nearer the front than the read's, an arm off the mix and a total other than the seed's
// fail.
func judgeCopy(read copyRead, counts copyCounts) []gateVerdict {
	rows := 0
	for _, issue := range counts.Ranked {
		rows += issue.Links
	}
	verdicts := []gateVerdict{
		{Name: "issues with links", Copy: len(counts.Ranked), Floor: read.IssuesWithLinks, Fails: len(counts.Ranked) < read.IssuesWithLinks},
		{Name: "rows of refs and block_refs into an issue", Copy: rows, Floor: read.Rows, Fails: rows < read.Rows},
	}
	rankOf := func(key string) int {
		return slices.IndexFunc(counts.Ranked, func(i copyIssueLinks) bool { return i.Key == key }) + 1
	}
	for _, issue := range read.Three {
		rank := rankOf(issue.Key)
		links := 0
		if rank > 0 {
			links = counts.Ranked[rank-1].Links
		}
		floor := read.linksFloor(issue)
		verdicts = append(verdicts,
			gateVerdict{Name: issue.Key + " links", Copy: links, Floor: floor, Fails: links < floor},
			gateVerdict{Name: issue.Key + " rank", Copy: rank, Floor: issue.Rank, Fails: rank < issue.Rank,
				Detail: "a rank no nearer the front of the fill than the read's"})
		copySizes := counts.Three[issue.Key].sizes()
		for _, size := range read.Issues[issue.Key].sizes() {
			got := 0
			if index := slices.IndexFunc(copySizes, func(c namedCount) bool { return c.name == size.name }); index >= 0 {
				got = copySizes[index].count
			}
			verdicts = append(verdicts, gateVerdict{Name: issue.Key + " " + size.name, Copy: got, Floor: size.count, Fails: got < size.count})
		}
	}
	last := read.Three[len(read.Three)-1]
	ahead, floor := 0, 0
	if rank := rankOf(last.Key); rank > 0 {
		for _, issue := range counts.Ranked[:rank-1] {
			ahead += issue.Links
		}
	}
	for _, links := range read.Ahead {
		floor += links
	}
	verdicts = append(verdicts, gateVerdict{Name: "links ahead of " + last.Key + " in the fill's order", Copy: ahead, Floor: floor, Fails: ahead < floor})
	mix := read.Issues[read.Three[0].Key].BacklinkArms
	for _, drawn := range counts.Filler {
		arms, wrote := drawn.Line.BacklinkArms, 0
		for _, arm := range copyLinkArms {
			wrote += drawn.Record.Arms[arm]
		}
		off := armsOffMix(arms, mix)
		verdicts = append(verdicts,
			gateVerdict{Name: drawn.Record.Key + " arms in the mix of " + read.Three[0].Key, Copy: len(off), Floor: 0, Fails: len(off) > 0,
				Detail: strings.Join(off, "; ")},
			gateVerdict{Name: drawn.Record.Key + " arms total", Copy: arms["total"], Floor: wrote, Fails: arms["total"] != wrote,
				Detail: "the total the seed wrote"})
	}
	return verdicts
}

// copyGateFlags are the gate's flags: the copy's Postgres URL (from -pg-file, or -pg with no
// password in it, as every credential of this package), the read, the seed's filler, census.sql,
// and the draw's seed.
type copyGateFlags struct {
	pg, pgFile           string
	pgGiven              argvFlag
	read, filler, census string
	out                  string
	seed                 uint64
}

func runIssueReadsCopyGate(args []string) error {
	fs := flag.NewFlagSet("issue-reads-copy-gate", flag.ExitOnError)
	var f copyGateFlags
	f.pgGiven.register(fs, "pg", &f.pg, pgValueRefusal, "direct Postgres URL of the seeded copy, with no password in it (required, or -pg-file)")
	fs.StringVar(&f.pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	fs.StringVar(&f.read, "read", "", "the read the copy was seeded to: links_by_rank, links_spread and each of its three issues' census line, its keys the copy's (required)")
	fs.StringVar(&f.filler, "filler", "", "the filler the seed wrote (seed-issue-shape's ISSUE_SHAPE_FILLER_OUT) (required)")
	fs.StringVar(&f.census, "census-sql", "loadtest/testdata/issue-reads/census.sql", "census.sql, whose issue part reads the three and the drawn filler issues")
	fs.StringVar(&f.out, "out", "", "where every verdict is written as JSON (optional)")
	fs.Uint64Var(&f.seed, "rng-seed", uint64(time.Now().UnixNano()), "the seed of the draw of filler issues")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: loadgen issue-reads-copy-gate (-pg <postgres url> | -pg-file <path>) -read <read.jsonl> -filler <filler.json> [-census-sql <path>] [-out <verdicts.json>] [-rng-seed N]")
		fs.PrintDefaults()
	}
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := readCredentials(credentialFile{"-pg", "-pg-file", f.pgFile, &f.pg}); err != nil {
		return err
	}
	if _, ok := parsePG(f.pg); !ok {
		return fmt.Errorf("-pg or -pg-file is required, a Postgres URL, not %s", redactPG(f.pg))
	}
	if f.read == "" || f.filler == "" {
		return errors.New("-read and -filler are required")
	}
	read, err := readCopyRead(f.read)
	if err != nil {
		return err
	}
	var filler []copyFillerRecord
	if err := readJSONFile(f.filler, &filler); err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, f.pg)
	if err != nil {
		return fmt.Errorf("connect to -pg %s: %w", redactPG(f.pg), err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	counts, err := readCopyCounts(ctx, conn, read, filler, f.seed, censusRunner{dsn: f.pg, script: f.census})
	if err != nil {
		return err
	}
	verdicts := judgeCopy(read, counts)
	fmt.Printf("issue-reads-copy-gate: read %s, filler %s (%d issues), %d drawn by -rng-seed %d\n", f.read, f.filler, len(filler), len(counts.Filler), f.seed)
	failed := 0
	for _, v := range verdicts {
		word := "ok"
		if v.Fails {
			word, failed = "FAIL", failed+1
		}
		line := fmt.Sprintf("%-4s %s: copy %d, floor %d", word, v.Name, v.Copy, v.Floor)
		if v.Detail != "" {
			line += " (" + v.Detail + ")"
		}
		fmt.Println(line)
	}
	if f.out != "" {
		encoded, err := json.MarshalIndent(verdicts, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(f.out, append(encoded, '\n'), 0o644); err != nil {
			return err
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d counts fail: the copy holds less than its read", failed, len(verdicts))
	}
	fmt.Printf("issue-reads-copy-gate: every one of %d counts holds\n", len(verdicts))
	return nil
}

// copyFillerDraw is how many filler issues the gate draws at random.
const copyFillerDraw = 10

// readCopyCounts reads the copy: every issue's links (copyLinksStatement) in the fill's order,
// census.sql's issue part of the read's three, and of copyFillerDraw of filler drawn by seed.
func readCopyCounts(ctx context.Context, conn *pgx.Conn, read copyRead, filler []copyFillerRecord, seed uint64, census censusRunner) (copyCounts, error) {
	rows, err := conn.Query(ctx, copyLinksStatement)
	if err != nil {
		return copyCounts{}, fmt.Errorf("read each issue's links: %w", err)
	}
	ranked, err := pgx.CollectRows(rows, pgx.RowToStructByPos[copyIssueLinks])
	if err != nil {
		return copyCounts{}, fmt.Errorf("read each issue's links: %w", err)
	}
	fillOrder(ranked)
	counts := copyCounts{Ranked: ranked, Three: map[string]censusIssueLine{}}
	keys := make([]string, 0, len(read.Three))
	for _, issue := range read.Three {
		keys = append(keys, issue.Key)
	}
	lines, err := census.issues(ctx, keys)
	if err != nil {
		return copyCounts{}, err
	}
	for _, line := range lines {
		counts.Three[line.Key] = line
	}
	drawn := slices.Clone(filler)
	random := rand.New(rand.NewPCG(seed, seed))
	random.Shuffle(len(drawn), func(i, j int) { drawn[i], drawn[j] = drawn[j], drawn[i] })
	drawn = drawn[:min(copyFillerDraw, len(drawn))]
	keys = keys[:0]
	for _, record := range drawn {
		keys = append(keys, record.Key)
	}
	if lines, err = census.issues(ctx, keys); err != nil {
		return copyCounts{}, err
	}
	byKey := map[string]censusIssueLine{}
	for _, line := range lines {
		byKey[line.Key] = line
	}
	for _, record := range drawn {
		counts.Filler = append(counts.Filler, drawnFillerIssue{Record: record, Line: byKey[record.Key]})
	}
	return counts, nil
}

// censusRunner runs census.sql's issue part with psql, as census.sh runs it, on the database dsn
// names, which reaches psql through its PG* variables and not its command line, for the reason
// readCredentials gives.
type censusRunner struct {
	dsn, script string
}

// issues is census.sql's issue part's line of each of keys, in one run.
func (c censusRunner) issues(ctx context.Context, keys []string) ([]censusIssueLine, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	config, ok := parsePG(c.dsn)
	if !ok {
		return nil, fmt.Errorf("-pg %s is not a Postgres URL", redactPG(c.dsn))
	}
	list, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	sslmode := "disable"
	if config.TLSConfig != nil {
		sslmode = "require"
	}
	command := exec.CommandContext(ctx, "psql", "-X", "-q", "-At", "-v", "ON_ERROR_STOP=1", "-v", "part=issues", "-v", "keys="+string(list), "-f", c.script)
	command.Env = append(os.Environ(), "PGHOST="+config.Host, "PGPORT="+strconv.Itoa(int(config.Port)), "PGUSER="+config.User,
		"PGPASSWORD="+config.Password, "PGDATABASE="+config.Database, "PGSSLMODE="+sslmode)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		return nil, fmt.Errorf("census.sql's issue part of %v: %w: %s", keys, err, strings.TrimSpace(stderr.String()))
	}
	var lines []censusIssueLine
	decoder := json.NewDecoder(&stdout)
	for {
		var line censusIssueLine
		switch err := decoder.Decode(&line); {
		case errors.Is(err, io.EOF):
			if len(lines) != len(keys) {
				return nil, fmt.Errorf("census.sql's issue part answered %d lines of %d issues", len(lines), len(keys))
			}
			return lines, nil
		case err != nil:
			return nil, fmt.Errorf("decode census.sql's issue part: %w", err)
		}
		lines = append(lines, line)
	}
}

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"math"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const loopCheckTolerance = 0.01

type loopFound struct {
	Issues          int
	CommentRows     int
	ThreadBytes     int64
	Parts           int
	ReviewPages     int
	ReviewPageBytes int64
	ReviewIndexes   int
	OverCap         int
}

type loopQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func readLoopFound(ctx context.Context, q loopQuerier, form versions.Form, planID string) (loopFound, error) {
	var f loopFound
	if err := q.QueryRow(ctx, `
		select count(*) from public.issues i
		join public.loadtest_loop_ids m on m.local_id = i.key
		where m.plan = $1 and m.kind = 'issue'
	`, planID).Scan(&f.Issues); err != nil {
		return f, fmt.Errorf("count the seed's issues: %w", err)
	}
	if err := q.QueryRow(ctx, `
		select count(*), coalesce(sum(octet_length(c.body)), 0) from public.comments c
		join public.loadtest_loop_ids m on m.local_id = c.id::text
		where m.plan = $1 and m.kind in ('thread', 'reply')
	`, planID).Scan(&f.CommentRows, &f.ThreadBytes); err != nil {
		return f, fmt.Errorf("count the seed's comment rows: %w", err)
	}
	if err := q.QueryRow(ctx, `
		select
		  count(*) filter (where m.kind = 'part'),
		  count(*) filter (where m.kind = 'page'),
		  count(*) filter (where m.kind = 'index'),
		  coalesce(sum(v.bytes) filter (where m.kind = 'page'), 0)
		from public.loadtest_loop_ids m
		join public.artifacts a on a.id::text = m.local_id
		left join lateral (
		  select `+form.DocumentSizeOf("av")+` as bytes from public.artifact_versions av
		  where av.artifact_id = a.id order by av.number desc limit 1
		) v on true
		where m.plan = $1 and m.kind in ('part', 'page', 'index')
	`, planID).Scan(&f.Parts, &f.ReviewPages, &f.ReviewIndexes, &f.ReviewPageBytes); err != nil {
		return f, fmt.Errorf("count the seed's documents: %w", err)
	}
	if err := q.QueryRow(ctx, `
		with docs as (
		  select a.id from public.loadtest_loop_ids m join public.artifacts a on a.id::text = m.local_id
		  where m.plan = $1 and m.kind in ('part', 'page', 'index')
		), heavy_markdown as (
		  select d.id from docs d
		  where (
		    select `+form.DocumentSizeOf("av")+` from public.artifact_versions av
		    where av.artifact_id = d.id order by av.number desc limit 1
		  ) > $2
		), heavy_margin as (
		  select (root.anchor->>'artifact_id')::uuid as id
		  from public.comments c
		  join public.comments root on root.id = coalesce(c.reply_to, c.id)
		  where root.anchor->>'artifact_id' in (select id::text from docs)
		  group by 1 having sum(octet_length(c.body)) > $3
		)
		select count(*) from (
		  select id from heavy_markdown union select id from heavy_margin
		) past
	`, planID, loopMarkdownCap, loopMarginCap).Scan(&f.OverCap); err != nil {
		return f, fmt.Errorf("count the seed's documents past a cap: %w", err)
	}
	return f, nil
}

type loopCheckLine struct {
	Name      string
	Expected  int64
	Found     int64
	Tolerance float64
}

func (l loopCheckLine) delta() float64 {
	if l.Expected == 0 {
		if l.Found == 0 {
			return 0
		}
		return math.Inf(1)
	}
	return float64(l.Found-l.Expected) / float64(l.Expected)
}

func (l loopCheckLine) ok() bool {
	if l.Tolerance == 0 {
		return l.Found == l.Expected
	}
	return math.Abs(l.delta()) <= l.Tolerance
}

func loopCheckLines(p *loopPlan, f loopFound) []loopCheckLine {
	return []loopCheckLine{
		{Name: "proposal issues", Expected: int64(len(p.Proposals)), Found: int64(f.Issues)},
		{Name: "comment rows", Expected: int64(p.Totals.CommentRows), Found: int64(f.CommentRows), Tolerance: loopCheckTolerance},
		{Name: "thread text bytes", Expected: p.Totals.ThreadBytes, Found: f.ThreadBytes, Tolerance: loopCheckTolerance},
		{Name: "review pages", Expected: int64(p.Totals.ReviewPages), Found: int64(f.ReviewPages)},
		{Name: "review-page bytes", Expected: p.Totals.ReviewPageBytes, Found: f.ReviewPageBytes, Tolerance: loopCheckTolerance},
		{Name: "review indexes", Expected: int64(p.Totals.ReviewIndexes), Found: int64(f.ReviewIndexes)},
		{Name: "part documents", Expected: int64(p.Totals.Parts), Found: int64(f.Parts)},
		{Name: "documents past a cap", Expected: 0, Found: int64(f.OverCap)},
	}
}

func printLoopCheck(w io.Writer, lines []loopCheckLine, rehearsal int) int {
	failed := 0
	for _, l := range lines {
		verdict := "ok"
		if !l.ok() {
			verdict = "FAIL"
			failed++
		}
		fmt.Fprintf(w, "%s: expected %d, found %d — %s (%+.2f%%)\n",
			l.Name, l.Expected, l.Found, verdict, l.delta()*100)
	}
	note := ""
	if rehearsal > 0 {
		note = fmt.Sprintf(" (a rehearsal of %d proposals, not the loop's whole seed)", rehearsal)
	}
	if failed == 0 {
		fmt.Fprintf(w, "loop-seed-check: all %d checks passed%s\n", len(lines), note)
	} else {
		fmt.Fprintf(w, "loop-seed-check: %d of %d checks failed%s\n", failed, len(lines), note)
	}
	return failed
}

type loopSeedCheckFlags struct {
	plan, pg, pgFile string
	pgGiven          argvFlag
}

func (f *loopSeedCheckFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.plan, "plan", "", "the plan the seed was written from (loopseed.plan.json)")
	f.pgGiven.register(fs, "pg", &f.pg, pgValueRefusal, "direct Postgres URL of the dispatch database the seed was written to, with no password in it")
	fs.StringVar(&f.pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
}

func (f *loopSeedCheckFlags) resolve() error {
	if err := readCredentials(credentialFile{"-pg", "-pg-file", f.pgFile, &f.pg}); err != nil {
		return err
	}
	if f.plan == "" || f.pg == "" {
		return fmt.Errorf("-plan and -pg (or -pg-file) are required")
	}
	if _, ok := parsePG(f.pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(f.pg))
	}
	return nil
}

func runLoopSeedCheck(args []string) error {
	fs := newCommandFlagSet("loop-seed-check", "-plan <file> (-pg <url> | -pg-file <file>)", "Compares the written spec loop seed with its plan over Postgres. Prints each check and exits 1 if any check fails.")
	var f loopSeedCheckFlags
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
	ctx := context.Background()
	conn, err := connectWithoutStatementTimeout(ctx, f.pg)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	form, err := versionForm(ctx, conn)
	if err != nil {
		return err
	}
	found, err := readLoopFound(ctx, conn, form, loopPlanID(p))
	if err != nil {
		return err
	}
	lines := loopCheckLines(p, found)
	if failed := printLoopCheck(os.Stdout, lines, p.Rehearsal); failed > 0 {
		return fmt.Errorf("%d of %d checks failed", failed, len(lines))
	}
	return nil
}

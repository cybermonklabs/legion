package main

// loadgen pr-heads writes the copy's pull request heads at the multiple. The copy keeps each row
// of pull_request_heads once (its global rule: a replica cannot hold a repository's number twice),
// so without this seed a replica issue holds no head, and the copy has the clone's heads, not the
// multiple of them. For each replica of each issue the seed writes the heads its clone issue
// holds, in the same states, and for each head attributed to no issue m-1 more, so the copy keeps
// the clone's share of issues with an open or merged head and of open, closed and merged heads.
// Each new head takes the next number of its repository, the sha githubfake.HeadSHA gives that
// number (the head the fake answers the pull request at), and every other column as its source
// holds it. The list of every head with the check runs the fake answers for it is seeded-heads.json,
// which loadgen ci-revisions-seed reads.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

// prHead is one head of the copy, with the check runs the GitHub fake answers for its sha, and
// whether the seed wrote it.
type prHead struct {
	Repo      string `json:"repo"`
	Number    int    `json:"number"`
	SHA       string `json:"sha"`
	State     string `json:"state"`
	IssueKey  string `json:"issue_key,omitempty"`
	CheckRuns int    `json:"check_runs"`
	Seeded    bool   `json:"seeded"`
}

// seededHeads is seeded-heads.json: every head the copy holds after the seed, and how many the
// seed wrote (0 for a copy it had seeded already).
type seededHeads struct {
	Multiple int      `json:"multiple"`
	Written  int      `json:"written"`
	Heads    []prHead `json:"heads"`
}

// selectCopyHeads reads every head with its whole row as JSON, so the seed copies each column a
// build's schema holds (attribution_complete is in some builds and not others), and its issue's
// project and number.
const selectCopyHeads = `
	select h.repo, h.number, h.head_sha, h.state, coalesce(h.issue_key, ''), coalesce(i.project_key, ''),
		coalesce(i.number, 0), to_jsonb(h)
	from pull_request_heads h left join issues i on i.key = h.issue_key
	order by h.repo, h.number`

// insertCopyHeads writes a batch of rows given as JSON in the table's own shape.
const insertCopyHeads = `insert into pull_request_heads select * from jsonb_populate_recordset(null::pull_request_heads, $1::jsonb)`

// prHeadsBatch is how many rows one insert writes.
const prHeadsBatch = 1000

type copyHeadRow struct {
	head          prHead
	project       string
	issueNumber   int
	row           map[string]any
	seededAlready bool
}

// seedPullRequestHeads writes, in tx, the heads of each replica of the copy whose clone holds
// spans (each project's N_P) at multiple, and returns every head. A copy that holds a head at its
// own HeadSHA has been seeded: the seed writes nothing and lists what it holds.
func seedPullRequestHeads(ctx context.Context, tx pgx.Tx, spans map[string]int, multiple int, sample *githubfake.Sample) (seededHeads, error) {
	rows, err := tx.Query(ctx, selectCopyHeads)
	if err != nil {
		return seededHeads{}, fmt.Errorf("read pull_request_heads: %w", err)
	}
	var heads []copyHeadRow
	largest := map[string]int{}
	seeded := false
	for rows.Next() {
		var h copyHeadRow
		var raw []byte
		if err := rows.Scan(&h.head.Repo, &h.head.Number, &h.head.SHA, &h.head.State, &h.head.IssueKey, &h.project, &h.issueNumber, &raw); err != nil {
			rows.Close()
			return seededHeads{}, fmt.Errorf("read pull_request_heads: %w", err)
		}
		if err := json.Unmarshal(raw, &h.row); err != nil {
			rows.Close()
			return seededHeads{}, fmt.Errorf("read pull_request_heads %s#%d: %w", h.head.Repo, h.head.Number, err)
		}
		h.seededAlready = h.head.SHA == githubfake.HeadSHA(h.head.Repo, h.head.Number)
		seeded = seeded || h.seededAlready
		largest[h.head.Repo] = max(largest[h.head.Repo], h.head.Number)
		heads = append(heads, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return seededHeads{}, fmt.Errorf("read pull_request_heads: %w", err)
	}
	out := seededHeads{Multiple: multiple}
	list := func(h prHead, written bool) {
		h.CheckRuns = sample.CheckRunCount(h.SHA)
		h.Seeded = written
		out.Heads = append(out.Heads, h)
	}
	for _, h := range heads {
		list(h.head, h.seededAlready)
	}
	if seeded {
		return out, nil
	}

	var batch []map[string]any
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		b, err := json.Marshal(batch)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, insertCopyHeads, string(b)); err != nil {
			return fmt.Errorf("write pull_request_heads: %w", err)
		}
		batch = batch[:0]
		return nil
	}
	for r := 1; r < multiple; r++ {
		for _, source := range heads {
			replicaKey := ""
			if source.head.IssueKey != "" {
				span, ok := spans[source.project]
				if !ok || source.issueNumber > span {
					// A head of a project the copy did not multiply, or of an issue that is no
					// clone issue, has no replica to hold its copy.
					continue
				}
				replicaKey = source.project + "-" + strconv.Itoa(source.issueNumber+r*span)
			}
			largest[source.head.Repo]++
			number := largest[source.head.Repo]
			sha := githubfake.HeadSHA(source.head.Repo, number)
			row := make(map[string]any, len(source.row))
			for k, v := range source.row {
				row[k] = v
			}
			row["number"] = number
			row["head_sha"] = sha
			row["url"] = "https://github.com/" + source.head.Repo + "/pull/" + strconv.Itoa(number)
			if ref, _ := source.row["head_ref"].(string); ref != "" {
				row["head_ref"] = ref + "-r" + strconv.Itoa(r)
			}
			if source.row["ci_read_sha"] == source.head.SHA {
				row["ci_read_sha"] = sha
			}
			head := prHead{Repo: source.head.Repo, Number: number, SHA: sha, State: source.head.State}
			if replicaKey != "" {
				row["issue_key"] = replicaKey
				head.IssueKey = replicaKey
			}
			batch = append(batch, row)
			list(head, true)
			out.Written++
			if len(batch) == prHeadsBatch {
				if err := flush(); err != nil {
					return seededHeads{}, err
				}
			}
		}
	}
	if err := flush(); err != nil {
		return seededHeads{}, err
	}
	return out, nil
}

func runPRHeads(args []string) error {
	fs := flag.NewFlagSet("pr-heads", flag.ExitOnError)
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the copy's dispatch database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	copyPath := fs.String("copy", "", "the copy's copy.json, whose multiple and project spans name each replica (required)")
	out := fs.String("out", "", "where seeded-heads.json is written (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen pr-heads (-pg <postgres url> | -pg-file <path>) -copy copy.json -out seeded-heads.json")
		_, _ = fmt.Fprintln(fs.Output(), "Writes, in one transaction, the pull request heads of each replica of the copy as its clone issue")
		_, _ = fmt.Fprintln(fs.Output(), "holds them, at the shas the GitHub fake answers, and lists every head with its check runs. A copy")
		_, _ = fmt.Fprintln(fs.Output(), "seeded already is listed and not written again.")
		fs.PrintDefaults()
	}
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := readCredentials(credentialFile{"-pg", "-pg-file", pgFile, &pg}); err != nil {
		return err
	}
	switch {
	case pg == "":
		return errors.New("-pg or -pg-file is required: the copy's dispatch database")
	case *copyPath == "":
		return errors.New("-copy is required: the copy's copy.json")
	case *out == "":
		return errors.New("-out is required: where seeded-heads.json is written")
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(pg))
	}
	rec, _, err := readCopyRecordPath(*copyPath)
	if err != nil {
		return err
	}
	spans := make(map[string]int, len(rec.ProjectSpans))
	for _, s := range rec.ProjectSpans {
		spans[s.Project] = s.Issues
	}
	sample, err := githubfake.DefaultSample()
	if err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return fmt.Errorf("connect to the copy's database: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	seeded, err := seedPullRequestHeads(ctx, tx, spans, rec.Multiple, sample)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the seed of heads: %w", err)
	}
	if err := writeIndentedJSON(*out, seeded); err != nil {
		return err
	}
	newLogger("pr-heads").Printf("wrote %d heads at multiple %d; %s lists %d heads", seeded.Written, seeded.Multiple, *out, len(seeded.Heads))
	return nil
}

package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

type prHead struct {
	Repo            string     `json:"repo"`
	Number          int        `json:"number"`
	SHA             string     `json:"sha"`
	State           string     `json:"state"`
	IssueKey        string     `json:"issue_key,omitempty"`
	BaseRef         string     `json:"base_ref,omitempty"`
	HeadRef         string     `json:"head_ref,omitempty"`
	Title           string     `json:"title,omitempty"`
	MergeCommit     string     `json:"merge_commit,omitempty"`
	MergedAt        time.Time  `json:"merged_at,omitzero"`
	CheckedAt       *time.Time `json:"checked_at,omitempty"`
	AttributionRule int        `json:"attribution_rule"`
	NamedBy         []string   `json:"named_by,omitempty"`
	CheckRuns       int        `json:"check_runs"`
	Seeded          bool       `json:"seeded"`
}

func (h *prHead) readRow(row map[string]any) {
	h.BaseRef, _ = row["base_ref"].(string)
	h.HeadRef, _ = row["head_ref"].(string)
	h.Title, _ = row["title"].(string)
	h.MergeCommit, _ = row["merge_commit_sha"].(string)
	h.MergedAt, h.CheckedAt = time.Time{}, nil
	if at, ok := row["merged_at"].(string); ok {
		if t, err := time.Parse(time.RFC3339Nano, at); err == nil {
			h.MergedAt = t.UTC()
		}
	}
	if at, ok := row["checked_at"].(string); ok {
		if t, err := time.Parse(time.RFC3339Nano, at); err == nil {
			h.CheckedAt = new(t.UTC())
		}
	}
	if rule, ok := row["attribution_rule"].(float64); ok {
		h.AttributionRule = int(rule)
	}
}

type seededHeads struct {
	Multiple int           `json:"multiple"`
	Written  int           `json:"written"`
	ReadAt   time.Time     `json:"read_at,omitzero"`
	Heads    []prHead      `json:"heads"`
	Issues   []seededIssue `json:"issues,omitempty"`
}

type seededIssue struct {
	Key                string     `json:"key"`
	ClosedAt           *time.Time `json:"closed_at,omitempty"`
	ExternalLinks      int        `json:"external_links"`
	VerificationChecks int        `json:"verification_checks"`
}

func readSeededHeadsFile(flag, path string) (seededHeads, error) {
	var seeded seededHeads
	b, err := os.ReadFile(path)
	if err != nil {
		return seeded, fmt.Errorf("%s: %w", flag, err)
	}
	if err := json.Unmarshal(b, &seeded); err != nil {
		return seeded, fmt.Errorf("%s %s is not seeded-heads.json: %w", flag, path, err)
	}
	if len(seeded.Heads) == 0 {
		return seeded, fmt.Errorf("%s %s lists no head", flag, path)
	}
	return seeded, nil
}

const selectIssueFacts = `
	select i.key, i.closed_at,
		(select count(*) from issue_external_links l where l.issue_key = i.key),
		(select count(*) from artifacts a join document_blocks d on d.artifact_id = a.id and d.type = 'check'
			where a.issue_key = i.key and (a.role = 'verification' or (a.role is null and a.slug = 'verification-md'))
				and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
				and not exists (select 1 from artifact_deletions x where x.artifact_id = a.id and x.deleted_at is not null))
	from issues i where i.key = any($1::text[])
	order by i.key`

const selectCopyHeads = `
	select h.repo, h.number, h.head_sha, h.state, coalesce(h.issue_key, ''), coalesce(i.project_key, ''),
		coalesce(i.number, 0), to_jsonb(h)
	from pull_request_heads h left join issues i on i.key = h.issue_key
	order by h.repo, h.number`

const insertCopyHeads = `insert into pull_request_heads select * from jsonb_populate_recordset(null::pull_request_heads, $1::jsonb)`

const prHeadsBatch = 1000

const seedCloneHeadsQuery = `
	select key from issues where project_key = $1 and number <= $2 order by number`

const seedHeadsColumnQuery = `
	select exists (select 1 from information_schema.columns
		where table_name = 'pull_request_heads' and column_name = 'attribution_complete')`

func writeSeedCloneHeads(ctx context.Context, tx pgx.Tx, spans []copyProjectSpan, repos []string) (int, error) {
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from pull_request_heads)`).Scan(&held); err != nil {
		return 0, fmt.Errorf("read pull_request_heads: %w", err)
	}
	if held {
		return 0, nil
	}
	if len(repos) == 0 {
		return 0, errors.New("a seed's copy holds no pull request head: -seed-repos names the repositories its clone heads are in")
	}
	var complete bool
	if err := tx.QueryRow(ctx, seedHeadsColumnQuery).Scan(&complete); err != nil {
		return 0, fmt.Errorf("read pull_request_heads' columns: %w", err)
	}
	insert := `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, checked_at, attribution_rule)
		values ($1, $2, $3, $4, 'main', $5, $6, 'title', $7, $8, now(), ` + strconv.Itoa(delivery.AttributionRuleVersion) + `)`
	if complete {
		insert = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, checked_at, attribution_rule, attribution_complete)
		values ($1, $2, $3, $4, 'main', $5, $6, 'title', $7, $8, now(), ` + strconv.Itoa(delivery.AttributionRuleVersion) + `, true)`
	}
	numbers := make(map[string]int, len(repos))
	written := 0
	for _, span := range spans {
		rows, err := tx.Query(ctx, seedCloneHeadsQuery, span.Project, span.Issues)
		if err != nil {
			return 0, fmt.Errorf("read the clone issues of %s: %w", span.Project, err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return 0, fmt.Errorf("read the clone issues of %s: %w", span.Project, err)
		}
		for place, key := range keys {
			repo := repos[written%len(repos)]
			numbers[repo]++
			number := numbers[repo]
			state := "open"
			switch (place + 1) % 10 {
			case 7, 8, 9:
				state = "merged"
			case 0:
				state = "closed"
			}
			sum := sha1.Sum([]byte("seed head " + repo + "#" + strconv.Itoa(number)))
			if _, err := tx.Exec(ctx, insert, repo, number, hex.EncodeToString(sum[:]), "seed-"+strings.ToLower(key), state, key,
				key+": change", "https://github.com/"+repo+"/pull/"+strconv.Itoa(number)); err != nil {
				return 0, fmt.Errorf("write the clone head of %s: %w", key, err)
			}
			written++
		}
	}
	return written, nil
}

type copyHeadRow struct {
	head          prHead
	project       string
	issueNumber   int
	row           map[string]any
	seededAlready bool
}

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
		h.head.readRow(h.row)
		seeded = seeded || h.seededAlready
		largest[h.head.Repo] = max(largest[h.head.Repo], h.head.Number)
		heads = append(heads, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return seededHeads{}, fmt.Errorf("read pull_request_heads: %w", err)
	}
	out := seededHeads{Multiple: multiple, Heads: []prHead{}}
	list := func(h prHead, written bool) {
		h.CheckRuns = sample.CheckRunCount(h.SHA)
		h.Seeded = written
		out.Heads = append(out.Heads, h)
	}
	for _, h := range heads {
		list(h.head, h.seededAlready)
	}
	if seeded {
		if err := readIssueFacts(ctx, tx, &out); err != nil {
			return seededHeads{}, err
		}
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
			if merge, _ := source.row["merge_commit_sha"].(string); merge != "" {
				row["merge_commit_sha"] = githubfake.MergeCommitSHA(source.head.Repo, number)
			}
			head := prHead{Repo: source.head.Repo, Number: number, SHA: sha, State: source.head.State}
			if replicaKey != "" {
				row["issue_key"] = replicaKey
				head.IssueKey = replicaKey
			}
			head.readRow(row)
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
	if err := readIssueFacts(ctx, tx, &out); err != nil {
		return seededHeads{}, err
	}
	return out, nil
}

const selectResultNames = `
	select commit_sha, array_agg(distinct issue_key order by issue_key)
	from check_results where commit_sha = any($1::text[])
	group by commit_sha`

func readIssueFacts(ctx context.Context, tx pgx.Tx, out *seededHeads) error {
	if err := tx.QueryRow(ctx, `select now()`).Scan(&out.ReadAt); err != nil {
		return fmt.Errorf("read the copy's clock: %w", err)
	}
	out.ReadAt = out.ReadAt.UTC()
	if err := readResultNames(ctx, tx, out.Heads); err != nil {
		return err
	}
	seen := map[string]bool{}
	var keys []string
	for _, h := range out.Heads {
		if h.IssueKey != "" && !seen[h.IssueKey] {
			seen[h.IssueKey] = true
			keys = append(keys, h.IssueKey)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, selectIssueFacts, keys)
	if err != nil {
		return fmt.Errorf("read the facts of the heads' issues: %w", err)
	}
	out.Issues, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (seededIssue, error) {
		var issue seededIssue
		err := r.Scan(&issue.Key, &issue.ClosedAt, &issue.ExternalLinks, &issue.VerificationChecks)
		if issue.ClosedAt != nil {
			at := issue.ClosedAt.UTC()
			issue.ClosedAt = &at
		}
		return issue, err
	})
	if err != nil {
		return fmt.Errorf("read the facts of the heads' issues: %w", err)
	}
	return nil
}

func readResultNames(ctx context.Context, tx pgx.Tx, heads []prHead) error {
	shas := make([]string, 0, 2*len(heads))
	for _, h := range heads {
		shas = append(shas, h.SHA)
		if h.MergeCommit != "" {
			shas = append(shas, h.MergeCommit)
		}
	}
	if len(shas) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, selectResultNames, shas)
	if err != nil {
		return fmt.Errorf("read the issues whose results name the heads' commits: %w", err)
	}
	named := map[string][]string{}
	var sha string
	var keys []string
	if _, err := pgx.ForEachRow(rows, []any{&sha, &keys}, func() error {
		named[sha] = slices.Clone(keys)
		return nil
	}); err != nil {
		return fmt.Errorf("read the issues whose results name the heads' commits: %w", err)
	}
	for i := range heads {
		h := &heads[i]
		h.NamedBy = nil
		for _, key := range slices.Concat(named[h.SHA], named[h.MergeCommit]) {
			if key != h.IssueKey && !slices.Contains(h.NamedBy, key) {
				h.NamedBy = append(h.NamedBy, key)
			}
		}
		slices.Sort(h.NamedBy)
	}
	return nil
}

func runPRHeads(args []string) error {
	fs := newCommandFlagSet("pr-heads", "", "")
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the copy's dispatch database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	copyPath := fs.String("copy", "", "the copy's copy.json, whose multiple and project spans name each replica (required)")
	out := fs.String("out", "", "where seeded-heads.json is written (required)")
	seedRepos := fs.String("seed-repos", "", "for a copy of a seed, which holds no head: the comma-separated owner/name repositories its clone heads are in, in turn")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen pr-heads (-pg <postgres url> | -pg-file <path>) -copy copy.json -out seeded-heads.json [-seed-repos owner/name,...]")
		_, _ = fmt.Fprintln(fs.Output(), "Writes, in one transaction, the pull request heads of each replica of the copy as its clone issue")
		_, _ = fmt.Fprintln(fs.Output(), "holds them, at the shas the GitHub fake answers, a replica of a head with a merge commit at the one")
		_, _ = fmt.Fprintln(fs.Output(), "githubfake.MergeCommitSHA gives its own number, and lists every head with its check runs, its pull")
		_, _ = fmt.Fprintln(fs.Output(), "request's base and head refs, title, merge commit and merge time, when a read of GitHub last stamped")
		_, _ = fmt.Fprintln(fs.Output(), "it (checked_at) and the attribution rule that read judged it by, the other issues whose stored results")
		_, _ = fmt.Fprintln(fs.Output(), "name its head or merge commit, and every head's issue with when it closed, its explicit links and the")
		_, _ = fmt.Fprintln(fs.Output(), "checks of its Verification document, read at the copy's clock. A copy")
		_, _ = fmt.Fprintln(fs.Output(), "seeded already is listed and not written again. On the copy of a seed (copy.json's source), which")
		_, _ = fmt.Fprintln(fs.Output(), "holds no head since no GitHub intake ran on it, it first writes one head for each clone issue in the")
		_, _ = fmt.Fprintln(fs.Output(), "-seed-repos in turn, six of each ten open, three merged and one closed.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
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
	var repos []string
	if *seedRepos != "" {
		for _, r := range strings.Split(*seedRepos, ",") {
			owner, name, ok := strings.Cut(r, "/")
			if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
				return fmt.Errorf("-seed-repos: %q is not owner/name", r)
			}
			repos = append(repos, r)
		}
	}
	seedCopy := rec.Source.Kind == copySourceSeed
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
	lg := newLogger("pr-heads")
	if seedCopy {
		clone, err := writeSeedCloneHeads(ctx, tx, rec.ProjectSpans, repos)
		if err != nil {
			return err
		}
		lg.Printf("the copy of a seed: wrote %d clone heads in %s", clone, strings.Join(repos, ", "))
	}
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
	lg.Printf("wrote %d heads at multiple %d; %s lists %d heads", seeded.Written, seeded.Multiple, *out, len(seeded.Heads))
	return nil
}

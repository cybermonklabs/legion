package main

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

type prHead struct {
	Repo          string `json:"repo"`
	Number        int    `json:"number"`
	SHA           string `json:"sha"`
	State         string `json:"state"`
	IssueKey      string `json:"issue_key,omitempty"`
	RepositoryID  int64  `json:"repository_id,omitempty"`
	PullRequestID int64  `json:"pull_request_id,omitempty"`
	CheckRuns     int    `json:"check_runs"`
	Seeded        bool   `json:"seeded"`
}

func (h prHead) identity() (repositoryID, pullRequestID int64, title string) {
	return githubfake.Head{
		Repository: h.Repo, Number: h.Number, IssueKey: h.IssueKey, RepositoryID: h.RepositoryID, PullRequestID: h.PullRequestID,
	}.Identity()
}

type seededHeads struct {
	Multiple int      `json:"multiple"`
	Written  int      `json:"written"`
	Heads    []prHead `json:"heads"`
}

const selectCopyHeads = `
	select h.repo, h.number, h.head_sha, h.state, coalesce(h.issue_key, ''), coalesce(i.project_key, ''),
		coalesce(i.number, 0), r, to_jsonb(c),` + githubfake.HeadIDs + `
	from pull_request_heads h cross join lateral to_jsonb(h) r left join issues i on i.key = h.issue_key
	left join merge_bot_pull_request_claims c on c.repo = h.repo and c.number = h.number
	order by h.repo, h.number`

const insertCopyHeads = `insert into pull_request_heads select * from jsonb_populate_recordset(null::pull_request_heads, $1::jsonb)`

const insertCopyClaims = `insert into merge_bot_pull_request_claims select * from jsonb_populate_recordset(null::merge_bot_pull_request_claims, $1::jsonb)`

const prHeadsBatch = 1000

const seedCloneHeadsQuery = `
	select key from issues where project_key = $1 and number <= $2 order by number`

const seedHeadsColumnQuery = `
	select exists (select 1 from information_schema.columns
			where table_schema = 'public' and table_name = 'pull_request_heads' and column_name = 'base_sha_head'),
		exists (select 1 from information_schema.columns
			where table_schema = 'public' and table_name = 'pull_request_heads' and column_name = 'read_inputs_digest')`

// placeSeedIssues gives each issue of a seed's copy the repository its head is in, where the issue
// names none or names the seed's own. Dispatch credits a pull request to an issue its title names only
// where that issue's repository is the pull request's own. The GitHub fake serves the heads'
// repositories alone, and Dispatch asks again every few minutes about one it cannot read.
func placeSeedIssues(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `update issues i set repo = h.repo from pull_request_heads h
		where h.issue_key = i.key and (i.repo is null or i.repo = $1)`, seedDeployRepo); err != nil {
		return fmt.Errorf("give each issue of the seed its head's repository: %w", err)
	}
	return nil
}

// storeSeedAnswers writes what Dispatch keeps of GitHub's answers about the commits that the results of
// a seed's copy name: no pull request is headed at one, and the commit of a live check's result is on the
// default branch, before the merge of its issue's pull request, as the GitHub fake answers. A copy of
// production brings these rows (copyRules). A seed has none, since no server with a GitHub App read its
// results, so a run's first read of each issue's results would ask what production asked on an earlier day.
func storeSeedAnswers(ctx context.Context, tx pgx.Tx, now time.Time) error {
	rows, err := tx.Query(ctx, `select i.repo, r.commit_sha, bool_or(r.check_subject = 'production'),
			coalesce(array_agg(distinct h.number) filter (where r.check_subject = 'production' and h.number is not null), '{}')
		from check_results r join issues i on i.key = r.check_issue_key
		left join pull_request_heads h on h.issue_key = i.key and h.repo = i.repo and h.state = 'merged'
		where i.repo is not null group by i.repo, r.commit_sha`)
	if err != nil {
		return fmt.Errorf("read the commits of the seed's results: %w", err)
	}
	var answers pgx.Batch
	var repo, sha string
	var live bool
	var merged []int
	if _, err := pgx.ForEachRow(rows, []any{&repo, &sha, &live, &merged}, func() error {
		answers.Queue(`insert into commit_pull_reads (repo, sha, not_before, answered) values ($1, $2, $3, true)
			on conflict (repo, sha) do update set not_before = excluded.not_before, answered = true`, repo, sha, delivery.CommitPullHeldUntil(sha, now))
		if live {
			answers.Queue(`insert into branch_commits (repo, branch, sha, on_branch, checked_at) values (lower($1), $2, $3, true, $4)
				on conflict do nothing`, repo, webhookBase, sha, now)
		}
		for _, number := range merged {
			answers.Queue(`insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values (lower($1), $2, $3, false, $4)
				on conflict do nothing`, repo, sha, githubfake.MergeCommitSHA(repo, number), now)
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read the commits of the seed's results: %w", err)
	}
	if err := tx.SendBatch(ctx, &answers).Close(); err != nil {
		return fmt.Errorf("write GitHub's answers about the commits of the seed's results: %w", err)
	}
	return nil
}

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
	var base, inputs bool
	if err := tx.QueryRow(ctx, seedHeadsColumnQuery).Scan(&base, &inputs); err != nil {
		return 0, fmt.Errorf("read pull_request_heads' columns: %w", err)
	}
	columns := `repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, checked_at, attribution_complete, attribution_rule`
	values := `$1, $2, $3, $4, '` + webhookBase + `', $5, $6, 'title', $7, $8, now(), true, ` + strconv.Itoa(delivery.AttributionRuleVersion)
	if base {
		columns += `, base_sha, base_sha_head, base_sha_ref`
		values += `, $9, $3, '` + webhookBase + `'`
	}
	if inputs {
		columns += `, read_inputs_digest`
		values += `, ''`
	}
	insert := `insert into pull_request_heads (` + columns + `) values (` + values + `)`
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
			numbers[strings.ToLower(repo)]++
			number := numbers[strings.ToLower(repo)]
			state := "open"
			switch (place + 1) % 10 {
			case 7, 8, 9:
				state = "merged"
			case 0:
				state = "closed"
			}
			sum := sha1.Sum([]byte("seed head " + repo + "#" + strconv.Itoa(number)))
			args := []any{repo, number, hex.EncodeToString(sum[:]), "seed-" + strings.ToLower(key), state, key,
				key + ": change", "https://github.com/" + repo + "/pull/" + strconv.Itoa(number)}
			if base {
				args = append(args, githubfake.BranchSHA(repo, webhookBase))
			}
			if _, err := tx.Exec(ctx, insert, args...); err != nil {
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
	claim         map[string]any
	seededAlready bool
}

type copyHeadKeys map[string]bool

func (k copyHeadKeys) Issues(keys []string) (map[string]bool, error) {
	held := make(map[string]bool, len(keys))
	for _, key := range keys {
		held[key] = k[key]
	}
	return held, nil
}

func (copyHeadKeys) Questions() (mentions.Questions, error) { return mentions.Questions{}, nil }

func (copyHeadKeys) Items([]mentions.Prefix) (map[int]string, error) { return nil, nil }

func replicaHeadRef(ref string, held copyHeadKeys, replica func(string) (string, bool)) string {
	entry := `"` + ref + `"`
	located, err := mentions.Mentions(entry, text.Origins{}, held)
	if err != nil {
		return ref
	}
	var out strings.Builder
	at := 1
	for _, mention := range located {
		key := mention.IssueKey
		if key == "" || mention.Offset < at || !strings.HasPrefix(entry[mention.Offset:], key) {
			continue
		}
		image, ok := replica(key)
		if !ok {
			continue
		}
		out.WriteString(entry[at:mention.Offset])
		out.WriteString(image)
		at = mention.Offset + len(key)
	}
	if at == 1 {
		return ref
	}
	out.WriteString(entry[at : len(entry)-1])
	return out.String()
}

func seedPullRequestHeads(ctx context.Context, tx pgx.Tx, spans map[string]int, multiple int, sample *githubfake.Sample) (seededHeads, error) {
	rows, err := tx.Query(ctx, selectCopyHeads)
	if err != nil {
		return seededHeads{}, fmt.Errorf("read pull_request_heads: %w", err)
	}
	var heads []copyHeadRow
	largest := map[string]int{}
	repositoryIDs := map[string]int64{}
	seeded := false
	heldKeys := map[string]bool{}
	var candidateKeys []string
	addKey := func(key string) {
		if _, seen := heldKeys[key]; !seen {
			heldKeys[key] = false
			candidateKeys = append(candidateKeys, key)
		}
	}
	for rows.Next() {
		var h copyHeadRow
		var raw, claim []byte
		if err := rows.Scan(&h.head.Repo, &h.head.Number, &h.head.SHA, &h.head.State, &h.head.IssueKey, &h.project, &h.issueNumber, &raw, &claim,
			&h.head.RepositoryID, &h.head.PullRequestID); err != nil {
			rows.Close()
			return seededHeads{}, fmt.Errorf("read pull_request_heads: %w", err)
		}
		if err := json.Unmarshal(raw, &h.row); err != nil {
			rows.Close()
			return seededHeads{}, fmt.Errorf("read the pull_request_heads row of pull request %d: %w", h.head.Number, err)
		}
		if len(claim) > 0 {
			if err := json.Unmarshal(claim, &h.claim); err != nil {
				rows.Close()
				return seededHeads{}, fmt.Errorf("read the claim of pull request %d: %w", h.head.Number, err)
			}
			if key, _ := h.claim["body_issue_key"].(string); key != "" {
				addKey(key)
			}
		}
		for _, column := range copyRules["pull_request_heads"].KeyCols {
			keys, _ := h.row[column].([]any)
			for _, value := range keys {
				if key, ok := value.(string); ok {
					addKey(key)
				}
			}
		}
		ref, _ := h.row["head_ref"].(string)
		for _, key := range copyKeyToken.FindAllString(ref, -1) {
			addKey(key)
		}
		h.seededAlready = h.head.SHA == githubfake.HeadSHA(h.head.Repo, h.head.Number)
		seeded = seeded || h.seededAlready
		repo := strings.ToLower(h.head.Repo)
		largest[repo] = max(largest[repo], h.head.Number)
		if h.head.RepositoryID > 0 {
			repositoryIDs[strings.ToLower(h.head.Repo)] = h.head.RepositoryID
		}
		heads = append(heads, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return seededHeads{}, fmt.Errorf("read pull_request_heads: %w", err)
	}
	out := seededHeads{Multiple: multiple, Heads: []prHead{}}
	list := func(h prHead, written bool) {
		h.RepositoryID = repositoryIDs[strings.ToLower(h.Repo)]
		h.CheckRuns = sample.CheckRunCount(h.SHA)
		h.Seeded = written
		out.Heads = append(out.Heads, h)
	}
	for _, h := range heads {
		list(h.head, h.seededAlready)
	}
	if seeded || multiple <= 1 {
		return out, nil
	}
	if len(candidateKeys) > 0 {
		rows, err := tx.Query(ctx, `select key from issues where key = any($1::text[])`, candidateKeys)
		if err != nil {
			return seededHeads{}, fmt.Errorf("read the issues named by commit keys: %w", err)
		}
		var key string
		if _, err := pgx.ForEachRow(rows, []any{&key}, func() error {
			heldKeys[key] = true
			return nil
		}); err != nil {
			return seededHeads{}, fmt.Errorf("read the issues named by commit keys: %w", err)
		}
	}
	replicaIssueKey := func(key string, r int) (string, bool) {
		project, suffix, ok := strings.Cut(key, "-")
		if !ok {
			return "", false
		}
		span, held := spans[project]
		n, err := strconv.Atoi(suffix)
		if !held || !heldKeys[key] || err != nil || n <= 0 || n > span || strconv.Itoa(n) != suffix {
			return "", false
		}
		return project + "-" + strconv.Itoa(n+r*span), true
	}

	var batch, claims []map[string]any
	insert := func(statement string, written []map[string]any) error {
		if len(written) == 0 {
			return nil
		}
		b, err := json.Marshal(written)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, statement, string(b))
		return err
	}
	flush := func() error {
		if err := insert(insertCopyHeads, batch); err != nil {
			return fmt.Errorf("write pull_request_heads: %w", err)
		}
		if err := insert(insertCopyClaims, claims); err != nil {
			return fmt.Errorf("write merge_bot_pull_request_claims: %w", err)
		}
		batch, claims = batch[:0], claims[:0]
		return nil
	}
	for r := 1; r < multiple; r++ {
		replica := func(key string) (string, bool) { return replicaIssueKey(key, r) }
		for _, source := range heads {
			replicaKey := ""
			if source.head.IssueKey != "" {
				span, ok := spans[source.project]
				if !ok || source.issueNumber > span {
					continue
				}
				replicaKey = source.project + "-" + strconv.Itoa(source.issueNumber+r*span)
			}
			repo := strings.ToLower(source.head.Repo)
			largest[repo]++
			number := largest[repo]
			sha := githubfake.HeadSHA(source.head.Repo, number)
			row := make(map[string]any, len(source.row))
			for k, v := range source.row {
				row[k] = v
			}
			row["number"] = number
			row["head_sha"] = sha
			row["url"] = "https://github.com/" + source.head.Repo + "/pull/" + strconv.Itoa(number)
			if ref, _ := source.row["head_ref"].(string); ref != "" {
				row["head_ref"] = replicaHeadRef(ref, copyHeadKeys(heldKeys), replica)
			}
			for _, column := range []string{"ci_read_sha", "ci_read_whole_sha", "commit_keys_head", "base_sha_head"} {
				if source.row[column] == source.head.SHA {
					row[column] = sha
				}
			}
			for _, column := range copyRules["pull_request_heads"].KeyCols {
				keys, ok := source.row[column].([]any)
				if !ok {
					continue
				}
				mapped := keys
				copied := false
				for i, value := range keys {
					key, ok := value.(string)
					if !ok {
						continue
					}
					image, ok := replica(key)
					if !ok {
						continue
					}
					if !copied {
						mapped = append([]any(nil), keys...)
						copied = true
					}
					mapped[i] = image
				}
				row[column] = mapped
			}
			if source.claim != nil {
				claim := maps.Clone(source.claim)
				claim["number"], claim["head_sha"] = number, sha
				if key, _ := claim["body_issue_key"].(string); key != "" {
					if image, ok := replica(key); ok {
						claim["body_issue_key"] = image
					}
				}
				claims = append(claims, claim)
			}
			if row["read_inputs_digest"] != nil {
				row["read_inputs_digest"] = ""
			}
			head := prHead{Repo: source.head.Repo, Number: number, SHA: sha, State: source.head.State, PullRequestID: source.head.PullRequestID}
			if head.PullRequestID > 0 && source.row["attribution_source"] == "task_binding" {
				head.PullRequestID = githubfake.PullRequestID(head.Repo, number)
				row["pull_request_id"] = head.PullRequestID
			}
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
		_, _ = fmt.Fprintln(fs.Output(), "holds them, at the shas the GitHub fake answers, and lists every head with its check runs. A copy")
		_, _ = fmt.Fprintln(fs.Output(), "seeded already is listed and not written again. On the copy of a seed (copy.json's source), which")
		_, _ = fmt.Fprintln(fs.Output(), "holds no head since no GitHub intake ran on it, it first writes one head for each clone issue in the")
		_, _ = fmt.Fprintln(fs.Output(), "-seed-repos in turn, six of each ten open, three merged and one closed,")
		_, _ = fmt.Fprintln(fs.Output(), "gives each of its issues the repository its head is in, and stores GitHub's answers about each")
		_, _ = fmt.Fprintln(fs.Output(), "commit that a result of the seed names, as a copy of production holds them.")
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
		for i, r := range strings.Split(*seedRepos, ",") {
			owner, name, ok := strings.Cut(r, "/")
			if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
				return fmt.Errorf("-seed-repos: entry %d is not owner/name", i+1)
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
	conn, err := pgx.Connect(ctx, dsnWithSetting(pg, copySessionSetting))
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
		lg.Printf("the copy of a seed: wrote %d clone heads in %d repositories", clone, len(repos))
	}
	seeded, err := seedPullRequestHeads(ctx, tx, spans, rec.Multiple, sample)
	if err != nil {
		return err
	}
	if seedCopy {
		if err := placeSeedIssues(ctx, tx); err != nil {
			return err
		}
		if err := storeSeedAnswers(ctx, tx, time.Now()); err != nil {
			return err
		}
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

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
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// seedCloneHeadsQuery lists the clone issues of a seed's copy, the issues a project's span covers,
// in project and number order.
const seedCloneHeadsQuery = `
	select key from issues where project_key = $1 and number <= $2 order by number`

// seedHeadsColumnQuery says whether this build's pull_request_heads has attribution_complete, which
// intake's writer sets true and only some builds hold.
const seedHeadsColumnQuery = `
	select exists (select 1 from information_schema.columns
		where table_name = 'pull_request_heads' and column_name = 'attribution_complete')`

// writeSeedCloneHeads writes, on the copy of a seed, the clone heads a copy of production holds and
// a seed does not, since no GitHub intake ran on it: one head for each clone issue, in repos in
// turn, numbered from 1 in each repository, attributed to the issue by its title as intake's writer
// stores a head, and open, merged or closed as the issue's place in its project's span ends in 1
// to 6, 7 to 9 or 0. Each sha is no githubfake.HeadSHA, which marks a head the replica seed wrote.
// A copy that holds any head keeps it and gets none: it returns 0.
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
	insert := `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, checked_at)
		values ($1, $2, $3, $4, 'main', $5, $6, 'title', $7, $8, now())`
	if complete {
		insert = `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, checked_at, attribution_complete)
		values ($1, $2, $3, $4, 'main', $5, $6, 'title', $7, $8, now(), true)`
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

// mergesDeliverySettings are the delivery settings pr-heads gives a copy that holds none, for a run
// that publishes merges (-delivery-settings): the merges driver reads them (deliverySettingsOf), and
// a copy holds none where its source, a seed or production's dump, holds none. Their deploy
// repository is theorem-labs/agent-infra, the repository
// Dispatch is deployed from, with its deploy workflow, envoy.yaml, whose push runs on main apply
// each program as a job named by the program's key, dispatch's among them, and the workflow of its
// pull requests' checks; their population is the authors of its pull requests merged on
// 2026-11-30, the mix's named day (a GitHub search of the repository).
var mergesDeliverySettings = delivery.DeliverySettings{
	DeployRepo:           "theorem-labs/agent-infra",
	DeployWorkflowPath:   ".github/workflows/envoy.yaml",
	ProductionJobNames:   []string{"dispatch"},
	PRChecksWorkflowPath: ".github/workflows/pull-request.yaml",
	PopulationAuthors:    []string{"legion-implementer[bot]", "sjawhar-agent[bot]", "theorem-labs-main-push[bot]", "legion-reviewer[bot]"},
}

// mergesSettingsActor is the actor of the delivery settings pr-heads writes, by which the merges
// driver tells them from settings the copy held (deliverySettings.givenByTheLoadTest).
var mergesSettingsActor = model.Actor{Kind: "system", ID: "loadgen-pr-heads"}

// writeMergesDeliverySettings writes mergesDeliverySettings on the copy, by pr-heads, through the
// store's own write of the settings route (delivery.PutSettings). The route itself first has the
// GitHub App read the deploy repository, and on the copy the App's GitHub is the fake, which starts
// only once pr-heads has written the heads it serves. A copy that holds delivery settings keeps
// them: it returns false.
func writeMergesDeliverySettings(ctx context.Context, pool *store.Pool) (bool, error) {
	if _, err := delivery.GetSettings(ctx, pool); !errors.Is(err, delivery.ErrNoSettings) {
		return false, err
	}
	if _, err := delivery.PutSettings(ctx, pool, mergesDeliverySettings, mergesSettingsActor); err != nil {
		return false, fmt.Errorf("write the delivery settings: %w", err)
	}
	return true, nil
}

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
	// A copy with no head lists [], not null: cluster.sh's jq iterates .heads.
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
	fs := newCommandFlagSet("pr-heads", "", "")
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the copy's dispatch database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	copyPath := fs.String("copy", "", "the copy's copy.json, whose multiple and project spans name each replica (required)")
	out := fs.String("out", "", "where seeded-heads.json is written (required)")
	seedRepos := fs.String("seed-repos", "", "for a copy of a seed, which holds no head: the comma-separated owner/name repositories its clone heads are in, in turn")
	settings := fs.Bool("delivery-settings", false, "for a run that publishes merges (cluster.sh --merges-per-day): give a copy that holds no delivery settings those of "+mergesDeliverySettings.DeployRepo+", which the merges driver reads")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen pr-heads (-pg <postgres url> | -pg-file <path>) -copy copy.json -out seeded-heads.json [-seed-repos owner/name,...] [-delivery-settings]")
		_, _ = fmt.Fprintln(fs.Output(), "Writes, in one transaction, the pull request heads of each replica of the copy as its clone issue")
		_, _ = fmt.Fprintln(fs.Output(), "holds them, at the shas the GitHub fake answers, and lists every head with its check runs. A copy")
		_, _ = fmt.Fprintln(fs.Output(), "seeded already is listed and not written again. On the copy of a seed (copy.json's source), which")
		_, _ = fmt.Fprintln(fs.Output(), "holds no head since no GitHub intake ran on it, it first writes one head for each clone issue in the")
		_, _ = fmt.Fprintln(fs.Output(), "-seed-repos in turn, six of each ten open, three merged and one closed. With -delivery-settings, a")
		_, _ = fmt.Fprintln(fs.Output(), "copy that holds no delivery settings gets those of "+mergesDeliverySettings.DeployRepo+", which a seed's")
		_, _ = fmt.Fprintln(fs.Output(), "-seed-repos must then name.")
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
	if *settings && seedCopy && !slices.Contains(repos, mergesDeliverySettings.DeployRepo) {
		return fmt.Errorf("-seed-repos names no %s, the deploy repository of the delivery settings -delivery-settings gives the copy: the merges driver would find no open head of it",
			mergesDeliverySettings.DeployRepo)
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
	if *settings {
		database, err := store.Open(ctx, pg)
		if err != nil {
			return fmt.Errorf("open the copy's database: %w", err)
		}
		defer database.Pool.Close()
		wrote, err := writeMergesDeliverySettings(ctx, database.Pool)
		if err != nil {
			return err
		}
		if wrote {
			lg.Printf("the copy held no delivery settings: wrote those of %s, deploy workflow %s, by %d population authors, for the merges driver",
				mergesDeliverySettings.DeployRepo, mergesDeliverySettings.DeployWorkflowPath, len(mergesDeliverySettings.PopulationAuthors))
		}
	}
	if err := writeIndentedJSON(*out, seeded); err != nil {
		return err
	}
	lg.Printf("wrote %d heads at multiple %d; %s lists %d heads", seeded.Written, seeded.Multiple, *out, len(seeded.Heads))
	return nil
}

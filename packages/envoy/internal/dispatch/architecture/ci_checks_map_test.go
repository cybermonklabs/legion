package architecture

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	ciChecksImportedLine = "dispatch: imported the CI checks map"
	ciChecksRefusedLine  = "dispatch: refused the CI checks map"
)

// storedCIChecksMap is a row of ci_check_maps, its columns read back into the map they hold.
type storedCIChecksMap struct {
	id        int64
	repo      string
	commitSHA string
	blobSHA   string
	parsed    cichecks.Map
}

// ciChecksMapRows is every row of ci_check_maps, by id.
func ciChecksMapRows(t *testing.T, database *store.Store) []storedCIChecksMap {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, repo, commit_sha, blob_sha, app_id, apps, status_creator_login, status_creator_id
		from ci_check_maps
		order by id
	`)
	if err != nil {
		t.Fatalf("read ci_check_maps: %v", err)
	}
	defer rows.Close()
	var out []storedCIChecksMap
	for rows.Next() {
		var (
			row          storedCIChecksMap
			apps         []byte
			creatorLogin *string
			creatorID    *int64
		)
		if err := rows.Scan(&row.id, &row.repo, &row.commitSHA, &row.blobSHA, &row.parsed.AppID, &apps, &creatorLogin, &creatorID); err != nil {
			t.Fatalf("scan ci_check_maps: %v", err)
		}
		if err := json.Unmarshal(apps, &row.parsed.Apps); err != nil {
			t.Fatalf("decode the apps of ci_check_maps row %d: %v", row.id, err)
		}
		if creatorLogin != nil || creatorID != nil {
			row.parsed.StatusCreator = &cichecks.StatusCreator{}
			if creatorLogin != nil {
				row.parsed.StatusCreator.Login = *creatorLogin
			}
			if creatorID != nil {
				row.parsed.StatusCreator.ID = *creatorID
			}
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ci_check_maps: %v", err)
	}
	return out
}

// storedCIChecksMapHead is a row of ci_check_map_heads: the repository, the ci_check_maps row of
// the version that the newest read of its file found, and the commit that read was at; 0 and ""
// for a retired row, which names no version.
type storedCIChecksMapHead struct {
	repo      string
	mapID     int64
	commitSHA string
}

// ciChecksMapHeads is every row of ci_check_map_heads, by repository.
func ciChecksMapHeads(t *testing.T, database *store.Store) []storedCIChecksMapHead {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select repo, coalesce(map_id, 0), coalesce(commit_sha, '')
		from ci_check_map_heads
		order by repo
	`)
	if err != nil {
		t.Fatalf("read ci_check_map_heads: %v", err)
	}
	defer rows.Close()
	var out []storedCIChecksMapHead
	for rows.Next() {
		var head storedCIChecksMapHead
		if err := rows.Scan(&head.repo, &head.mapID, &head.commitSHA); err != nil {
			t.Fatalf("scan ci_check_map_heads: %v", err)
		}
		out = append(out, head)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ci_check_map_heads: %v", err)
	}
	return out
}

// requireCIChecksMapHead fails t unless ci_check_map_heads holds one row, repo's, naming the
// ci_check_maps row mapID at commit.
func requireCIChecksMapHead(t *testing.T, database *store.Store, repo string, mapID int64, commit string) {
	t.Helper()
	want := []storedCIChecksMapHead{{repo: repo, mapID: mapID, commitSHA: commit}}
	if got := ciChecksMapHeads(t, database); !reflect.DeepEqual(got, want) {
		t.Fatalf("ci_check_map_heads = %+v, want %+v", got, want)
	}
}

// loggedLines is each JSON line of logged whose message is msg.
func loggedLines(t *testing.T, logged *logtest.Buffer, msg string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["msg"] == msg {
			lines = append(lines, line)
		}
	}
	return lines
}

// Three pushes (file added, file unchanged at a new commit, file changed) store two rows, one for
// each distinct text, in order, with the parsed content, the second's status creator among it, and
// the head row names the version of the last push, at its commit, which ReadHeads reads; the
// unchanged file keeps the head row's version and moves its commit, and an import of an unmoved
// head stores nothing.
func TestTheImportStoresEachVersionOfTheCIChecksMap(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	ctx := context.Background()
	v1 := "app_id: 15368\napps:\n  CodeQL: 57789\n"
	v2 := "app_id: 4242\napps:\n  CodeQL: 57789\nstatus_creator:\n  login: Widgets-CI\n  id: 7001\n"

	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new(v1)}
	importer, database := newImporterFixture(t, fake)

	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("push 1 sync: %v", err)
	}

	fake.commit = commitTwo
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("push 2 sync: %v", err)
	}
	afterPush2 := ciChecksMapRows(t, database)
	if len(afterPush2) != 1 {
		t.Fatalf("ci_check_maps after push 2 has %d rows, want 1: %#v", len(afterPush2), afterPush2)
	}
	requireCIChecksMapHead(t, database, archRepo, afterPush2[0].id, commitTwo)

	fake.commit = commitThree
	fake.ciChecks = new(v2)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("push 3 sync: %v", err)
	}

	treesBefore, blobsBefore := fake.reads()
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("unmoved head sync: %v", err)
	}
	if trees, blobs := fake.reads(); trees != treesBefore || blobs != blobsBefore {
		t.Fatalf("unmoved head read %d trees and %d blobs, want 0 and 0", trees-treesBefore, blobs-blobsBefore)
	}

	got := ciChecksMapRows(t, database)
	if len(got) != 2 {
		t.Fatalf("ci_check_maps has %d rows, want 2: %#v", len(got), got)
	}
	if got[0].id >= got[1].id {
		t.Fatalf("rows are not in order: id %d >= %d", got[0].id, got[1].id)
	}
	wantV1 := cichecks.Map{AppID: new(int64(15368)), Apps: map[string]int64{"CodeQL": 57789}}
	wantV2 := cichecks.Map{
		AppID:         new(int64(4242)),
		Apps:          map[string]int64{"CodeQL": 57789},
		StatusCreator: &cichecks.StatusCreator{Login: "Widgets-CI", ID: 7001},
	}
	if got[0].repo != archRepo || got[0].commitSHA != commitOne || got[0].blobSHA != ciChecksBlobSHA(v1) || !reflect.DeepEqual(got[0].parsed, wantV1) {
		t.Fatalf("row 0 = %#v, want repo %s commit %s blob %s map %#v", got[0], archRepo, commitOne, ciChecksBlobSHA(v1), wantV1)
	}
	if got[1].repo != archRepo || got[1].commitSHA != commitThree || got[1].blobSHA != ciChecksBlobSHA(v2) || !reflect.DeepEqual(got[1].parsed, wantV2) {
		t.Fatalf("row 1 = %#v, want repo %s commit %s blob %s map %#v", got[1], archRepo, commitThree, ciChecksBlobSHA(v2), wantV2)
	}
	requireCIChecksMapHead(t, database, archRepo, got[1].id, commitThree)

	heads, err := cichecks.ReadHeads(ctx, database.Pool, []string{archRepo})
	if err != nil {
		t.Fatalf("ReadHeads: %v", err)
	}
	if want := map[string]cichecks.Map{archRepo: wantV2}; !reflect.DeepEqual(heads, want) {
		t.Fatalf("ReadHeads = %#v, want %#v", heads, want)
	}

	imported := loggedLines(t, logged, ciChecksImportedLine)
	if len(imported) != 2 {
		t.Fatalf("logged %d imported lines, want 2: %s", len(imported), logged.String())
	}
	if imported[0]["repo"] != archRepo || imported[0]["commit"] != commitOne || imported[0]["new"] != true {
		t.Errorf("imported log 0 = %v, want repo=%s commit=%s new=true", imported[0], archRepo, commitOne)
	}
	if imported[1]["repo"] != archRepo || imported[1]["commit"] != commitThree || imported[1]["new"] != true {
		t.Errorf("imported log 1 = %v, want repo=%s commit=%s new=true", imported[1], archRepo, commitThree)
	}
}

// A source whose repository is written in capitals stores its map and its head row under the
// lower-cased owner/name, which ReadHeads looks it up by, whatever case its caller writes.
func TestTheImportKeysTheMapByTheLowerCasedRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const repo = "Acme/Widgets"
	mapYAML := "status_creator:\n  login: Widgets-CI\n  id: 7001\n"
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne}
	importer, database := newImporterFixture(t, fake)
	addSource(t, database, fake, repo, commitInfraOne, infraFiles())
	fake.repos[repo].ciChecks = new(mapYAML)

	if _, err := importer.Sync(ctx, "CORE", repo); err != nil {
		t.Fatalf("sync %s: %v", repo, err)
	}
	rows := ciChecksMapRows(t, database)
	if len(rows) != 1 || rows[0].repo != "acme/widgets" || rows[0].commitSHA != commitInfraOne {
		t.Fatalf("ci_check_maps = %#v, want one row of acme/widgets at %s", rows, commitInfraOne)
	}
	requireCIChecksMapHead(t, database, "acme/widgets", rows[0].id, commitInfraOne)

	heads, err := cichecks.ReadHeads(ctx, database.Pool, []string{repo})
	if err != nil {
		t.Fatalf("ReadHeads: %v", err)
	}
	if !heads["acme/widgets"].TrustsStatusCreator("widgets-ci", 7001) {
		t.Fatalf("ReadHeads(%q) = %#v, want acme/widgets' map trusting widgets-ci 7001", repo, heads)
	}
}

// Each rule of .dispatch/ci-checks.yaml refuses the file, stores no row, moves no head row, logs
// the refusal line naming the rule, keeps the stored row, and still imports the architecture notes
// of the same sync.
func TestAMalformedCIChecksMapIsRefusedAndTheStoredOneStays(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.Swap).
	ctx := context.Background()
	goodYAML := "app_id: 15368\nstatus_creator:\n  login: Widgets-CI\n  id: 7001\n"
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new(goodYAML)}
	importer, database := newImporterFixture(t, fake)

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("initial valid sync: %v", err)
	}
	storedBefore := ciChecksMapRows(t, database)
	if len(storedBefore) != 1 {
		t.Fatalf("initial ci_check_maps count = %d, want 1", len(storedBefore))
	}
	requireCIChecksMapHead(t, database, archRepo, storedBefore[0].id, commitOne)
	headsBefore := ciChecksMapHeads(t, database)

	tooManyApps := func() string {
		var buf bytes.Buffer
		buf.WriteString("apps:\n")
		for idx := range cichecks.MaxApps + 1 {
			fmt.Fprintf(&buf, "  app-%03d: %d\n", idx, idx+1)
		}
		return buf.String()
	}

	cases := []struct {
		name       string
		yaml       string
		wantReason []string
		noBlobRead bool
	}{
		{
			name:       "over 1 MiB",
			yaml:       "app_id: 15368\n# " + strings.Repeat("a", cichecks.MaxFileSize),
			wantReason: []string{"file too large"},
			noBlobRead: true,
		},
		{
			name:       "unknown member",
			yaml:       "app_id: 15368\nunknown_member: true\n",
			wantReason: []string{"unknown_member"},
		},
		{
			name:       "a checks member",
			yaml:       "checks:\n  old / job:\n    - new / job\n",
			wantReason: []string{"checks"},
		},
		{
			name:       "duplicate key",
			yaml:       "app_id: 15368\napp_id: 99\n",
			wantReason: []string{"app_id", "already defined"},
		},
		{
			name:       "non-positive app_id",
			yaml:       "app_id: 0\n",
			wantReason: []string{"app_id", "positive"},
		},
		{
			name:       "apps over limit",
			yaml:       tooManyApps(),
			wantReason: []string{"apps", "100"},
		},
		{
			name:       "empty name",
			yaml:       "apps:\n  \"\": 57789\n",
			wantReason: []string{"apps", "empty"},
		},
		{
			name:       "control character in name",
			yaml:       "apps:\n  \"bad\\tname\": 57789\n",
			wantReason: []string{"bad\\tname", "control"},
		},
		{
			name:       "status_creator with an empty login",
			yaml:       "status_creator:\n  login: \"\"\n  id: 7001\n",
			wantReason: []string{"status_creator", "login"},
		},
		{
			name:       "status_creator with an id of zero",
			yaml:       "status_creator:\n  login: Widgets-CI\n  id: 0\n",
			wantReason: []string{"status_creator", "id", "positive"},
		},
		{
			name:       "status_creator with an unknown key",
			yaml:       "status_creator:\n  login: Widgets-CI\n  id: 7001\n  node_id: MDQ6VXNlcjcwMDE=\n",
			wantReason: []string{"node_id"},
		},
	}

	for idx, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			commit := fmt.Sprintf("%040x", idx+0x10)
			noteID := fmt.Sprintf("comp-%d", idx)
			fake.commit = commit
			fake.ciChecks = new(tc.yaml)
			fake.files = map[string]string{
				noteID + ".md": fmt.Sprintf("---\ntitle: Component %d\n---\nImported beside a bad map.\n", idx),
			}

			logged := &logtest.Buffer{}
			restore := logtest.Swap(t, slog.NewJSONHandler(logged, nil))
			_, blobsBefore := fake.reads()
			source, err := importer.Sync(ctx, "CORE", archRepo)
			restore()
			if err != nil {
				t.Fatalf("sync with malformed map failed: %v", err)
			}
			if source.LastCommit == nil || *source.LastCommit != commit || source.LastError != nil {
				t.Fatalf("source = %+v, want commit %s with no error", source, commit)
			}
			if got, want := sourceComponents(t, database), []string{archRepo + " " + noteID}; !reflect.DeepEqual(got, want) {
				t.Fatalf("components = %#v, want %#v", got, want)
			}
			if tc.noBlobRead {
				if _, blobsAfter := fake.reads(); blobsAfter-blobsBefore != 1 {
					t.Errorf("blob reads = %d, want 1 (the note only, not the oversized map blob)", blobsAfter-blobsBefore)
				}
			}
			if got := ciChecksMapRows(t, database); !reflect.DeepEqual(got, storedBefore) {
				t.Fatalf("ci_check_maps changed to %#v, want original %#v", got, storedBefore)
			}
			if got := ciChecksMapHeads(t, database); !reflect.DeepEqual(got, headsBefore) {
				t.Fatalf("ci_check_map_heads changed to %+v, want original %+v", got, headsBefore)
			}
			refused := loggedLines(t, logged, ciChecksRefusedLine)
			if len(refused) != 1 {
				t.Fatalf("logged %d refusal lines, want 1: %s", len(refused), logged.String())
			}
			if refused[0]["repo"] != archRepo || refused[0]["commit"] != commit {
				t.Errorf("refusal line = %v, want repo=%s commit=%s", refused[0], archRepo, commit)
			}
			reason, _ := refused[0]["reason"].(string)
			for _, sub := range tc.wantReason {
				if !strings.Contains(reason, sub) {
					t.Errorf("refusal reason = %q, want substring %q", reason, sub)
				}
			}
		})
	}
}

// A sync whose write another write overtook (errSuperseded) stores no row and moves no head row for
// the commit it read.
func TestASupersededSyncStoresNoVersionOfTheMap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v1 := "app_id: 11111\nstatus_creator:\n  login: stale-ci\n  id: 1\n"
	v2 := "app_id: 22222\nstatus_creator:\n  login: fresh-ci\n  id: 2\n"

	branch := newMovingBranch(t, commitOne, map[string]map[string]string{
		commitOne: validFiles(),
		commitTwo: infraFiles(),
	})
	branch.ciChecks = map[string]string{commitOne: v1, commitTwo: v2}
	branch.holdBlobs(commitOne)
	a, b, database := twoProcesses(t, branch)

	held := syncInBackground(a)
	branch.waitHeld(t)
	branch.moveHead(commitTwo)
	if _, err := b.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("second process sync at %s: %v", commitTwo, err)
	}
	branch.releaseHeld()

	answer := testwait.Receive(t, "the held sync to finish after release", held)
	if answer.err != nil {
		t.Fatalf("held sync: %v", answer.err)
	}

	got := ciChecksMapRows(t, database)
	if len(got) != 1 {
		t.Fatalf("ci_check_maps has %d rows, want only %s's row: %#v", len(got), commitTwo, got)
	}
	wantV2 := cichecks.Map{
		AppID:         new(int64(22222)),
		Apps:          map[string]int64{},
		StatusCreator: &cichecks.StatusCreator{Login: "fresh-ci", ID: 2},
	}
	if got[0].commitSHA != commitTwo || !reflect.DeepEqual(got[0].parsed, wantV2) {
		t.Fatalf("stored row = %#v, want commit %s with %#v", got[0], commitTwo, wantV2)
	}
	requireCIChecksMapHead(t, database, archRepo, got[0].id, commitTwo)
}

// markedIssues is each issue check_states_owed holds a mark of, read through q, once each, in order.
func markedIssues(t *testing.T, q cichecks.Querier) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `select distinct issue_key from check_states_owed order by 1`)
	if err != nil {
		t.Fatalf("read the check state marks: %v", err)
	}
	marked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the check state marks: %v", err)
	}
	return marked
}

// A move of a repository's map head marks the check states owed of each issue that holds an open
// pull request of that repository, attributed under any letter case or linked, since the settler
// reads the map of the repository at each such head. A read that finds the version the row names
// already, a refused file, a closed pull request, another repository's pull request and a
// rolled-back write of the importer mark nothing.
func TestAMovedMapHeadMarksTheIssuesOfTheRepositorysOpenPullRequests(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v1 := "status_creator:\n  login: Widgets-CI\n  id: 7001\n"
	v2 := "app_id: 4242\n"
	commitFour, commitFive := strings.Repeat("4", 40), strings.Repeat("5", 40)
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new(v1)}
	importer, database := newImporterFixture(t, fake)
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'Open here', '{"kind":"user","id":"alice"}', 'U'),
			('CORE-2', 'CORE', 2, 'Closed here', '{"kind":"user","id":"alice"}', 'V'),
			('CORE-3', 'CORE', 3, 'Open elsewhere', '{"kind":"user","id":"alice"}', 'W'),
			('CORE-4', 'CORE', 4, 'Linked here', '{"kind":"user","id":"alice"}', 'X');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at) values
			('Legion/Arch', 5, 'a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5', 'open', 'CORE-1', now()),
			('legion/arch', 6, 'a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6', 'closed', 'CORE-2', now()),
			('acme/other', 7, 'a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7', 'open', 'CORE-3', now());
		insert into issue_external_links (issue_key, url, kind) values ('CORE-4', 'https://github.com/legion/arch/pull/5', 'url');
		delete from check_states_owed;
	`); err != nil {
		t.Fatalf("seed the issues and pull requests: %v", err)
	}
	holders := []string{"CORE-1", "CORE-4"}
	syncAt := func(what, commit, content string) []string {
		t.Helper()
		fake.commit, fake.ciChecks = commit, new(content)
		if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		marked := markedIssues(t, database.Pool)
		if _, err := database.Pool.Exec(ctx, `delete from check_states_owed`); err != nil {
			t.Fatalf("clear the marks after %s: %v", what, err)
		}
		return marked
	}
	for _, row := range []struct {
		what, commit, content string
		want                  []string
	}{
		{"the first import", commitOne, v1, holders},
		{"a moved head with the same file", commitTwo, v1, nil},
		{"a changed file", commitThree, v2, holders},
		{"a refused file", commitFour, "unknown_member: true\n", nil},
	} {
		if got := syncAt(row.what, row.commit, row.content); !slices.Equal(got, row.want) {
			t.Fatalf("%s marked %v, want %v", row.what, got, row.want)
		}
	}
	headsBefore := ciChecksMapHeads(t, database)

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	var readSeq int64
	if err := tx.QueryRow(ctx, `select nextval('ci_check_map_read_seq')`).Scan(&readSeq); err != nil {
		t.Fatalf("take a read's place in the order: %v", err)
	}
	moved, _, err := writeCIChecksMap(ctx, tx, &ciChecksMapWrite{
		repo: archRepo, commitSHA: commitFive, blobSHA: "blob-rolled-back", parsed: cichecks.Map{Apps: map[string]int64{}},
		readSeq: readSeq,
	})
	if err != nil || !moved {
		t.Fatalf("the write of a new version in the transaction = moved %v, %v; want moved", moved, err)
	}
	if got := markedIssues(t, tx); !slices.Equal(got, holders) {
		t.Fatalf("the transaction's write marked %v, want %v", got, holders)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll back: %v", err)
	}
	if got := markedIssues(t, database.Pool); len(got) != 0 {
		t.Fatalf("the rolled-back write left marks of %v, want none", got)
	}
	if got := ciChecksMapHeads(t, database); !reflect.DeepEqual(got, headsBefore) {
		t.Fatalf("the rolled-back write left the heads %+v, want %+v", got, headsBefore)
	}
}

// Two projects' sources of one repository share its map head, and neither's source row orders the
// other's writes: a sync of CORE that read the branch at H1, held while OPS's sync reads it at H2
// and writes H2's version, leaves H2's version in force when it finishes and stores no version of
// its own, while its own projection at H1 still lands.
func TestASlowerReadOfAnotherProjectNeverReplacesANewerMapHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v1 := "status_creator:\n  login: revoked-ci\n  id: 1\n"
	v2 := "status_creator:\n  login: current-ci\n  id: 2\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	branch.ciChecks = map[string]string{commitOne: v1, commitTwo: v2}
	branch.holdBlobs(commitOne)
	a, b, database := twoProcesses(t, branch)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('OPS', 'Operations', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('OPS', 'legion/arch', 'main', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed OPS's source of %s: %v", archRepo, err)
	}

	held := syncInBackground(a)
	branch.waitHeld(t)
	branch.moveHead(commitTwo)
	if _, err := b.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's sync at %s: %v", commitTwo, err)
	}
	branch.releaseHeld()
	answer := testwait.Receive(t, "CORE's held sync to finish after release", held)
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitOne {
		t.Fatalf("CORE's held sync answered %+v (err %v), want its source at %s", answer.source, answer.err, commitOne)
	}

	rows := ciChecksMapRows(t, database)
	if len(rows) != 1 || rows[0].commitSHA != commitTwo || rows[0].blobSHA != ciChecksBlobSHA(v2) {
		t.Fatalf("ci_check_maps = %#v, want only %s's version", rows, commitTwo)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitTwo)
	heads, err := cichecks.ReadHeads(ctx, database.Pool, []string{archRepo})
	if err != nil {
		t.Fatalf("ReadHeads: %v", err)
	}
	if m := heads[archRepo]; !m.TrustsStatusCreator("current-ci", 2) || m.TrustsStatusCreator("revoked-ci", 1) {
		t.Fatalf("the map head of %s = %#v, want H2's, which trusts current-ci 2 and not revoked-ci 1", archRepo, m)
	}
}

// A read that finds the version the head row names already moves the row's read order and commit,
// so a sync of another project that read the branch before it and finishes after it, holding
// another version, leaves the row as the newer read found it: OPS imports H1, CORE reads H2 and is
// held, OPS reads H3, which holds H1's text again, and CORE's version of H2 then stores nothing.
func TestANewerReadOfTheSameVersionKeepsAnOlderReadOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v1 := "status_creator:\n  login: current-ci\n  id: 2\n"
	v2 := "status_creator:\n  login: revoked-ci\n  id: 1\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{
		commitOne: validFiles(), commitTwo: infraFiles(), commitThree: validFiles(),
	})
	branch.ciChecks = map[string]string{commitOne: v1, commitTwo: v2, commitThree: v1}
	a, b, database := twoProcesses(t, branch)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('OPS', 'Operations', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('OPS', 'legion/arch', 'main', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed OPS's source of %s: %v", archRepo, err)
	}
	if _, err := b.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's sync at %s: %v", commitOne, err)
	}

	branch.moveHead(commitTwo)
	branch.holdBlobs(commitTwo)
	held := syncInBackground(a)
	branch.waitHeld(t)
	branch.moveHead(commitThree)
	if _, err := b.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's sync at %s: %v", commitThree, err)
	}
	branch.releaseHeld()
	answer := testwait.Receive(t, "CORE's held sync to finish after release", held)
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitTwo {
		t.Fatalf("CORE's held sync answered %+v (err %v), want its source at %s", answer.source, answer.err, commitTwo)
	}

	rows := ciChecksMapRows(t, database)
	if len(rows) != 1 || rows[0].blobSHA != ciChecksBlobSHA(v1) {
		t.Fatalf("ci_check_maps = %#v, want only the version of H1 and H3", rows)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitThree)
}

// seedOPSSource gives project OPS a source of archRepo on main, beside CORE's.
func seedOPSSource(t *testing.T, database *store.Store) {
	t.Helper()
	seedOPSSourceOn(t, database, "main")
}

// seedOPSSourceOn gives project OPS a source of archRepo on branch, beside CORE's.
func seedOPSSourceOn(t *testing.T, database *store.Store, branch string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`insert into projects (key, name, default_assignee) values ('OPS', 'Operations', 'alice')`); err != nil {
		t.Fatalf("seed project OPS: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('OPS', 'legion/arch', $1, 11, '{"kind":"user","id":"alice"}')
	`, branch); err != nil {
		t.Fatalf("seed OPS's source of %s on %s: %v", archRepo, branch, err)
	}
}

// requireMapHeadOf fails t unless archRepo's map head names the version whose text is content, at
// commit.
func requireMapHeadOf(t *testing.T, database *store.Store, content, commit string) {
	t.Helper()
	for _, row := range ciChecksMapRows(t, database) {
		if row.blobSHA == ciChecksBlobSHA(content) {
			requireCIChecksMapHead(t, database, archRepo, row.id, commit)
			return
		}
	}
	t.Fatalf("ci_check_maps holds no version of %q: %#v", content, ciChecksMapRows(t, database))
}

// A read of a commit a source imported before is as new an observation of the branch as any: OPS
// imports H1, the branch moves to H2, CORE reads H2 and is held, the branch moves back to H1 and
// OPS reads it again without a change to its own source, and CORE's version of H2 then stores
// nothing, so the map head still names H1's version.
func TestAnUnchangedReadOfARewoundBranchKeepsAnOlderReadOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v1 := "status_creator:\n  login: current-ci\n  id: 2\n"
	v2 := "status_creator:\n  login: revoked-ci\n  id: 1\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	branch.ciChecks = map[string]string{commitOne: v1, commitTwo: v2}
	a, b, database := twoProcesses(t, branch)
	seedOPSSource(t, database)
	if _, err := b.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's sync at %s: %v", commitOne, err)
	}

	branch.moveHead(commitTwo)
	branch.holdBlobs(commitTwo)
	held := syncInBackground(a)
	branch.waitHeld(t)
	branch.moveHead(commitOne)
	if _, err := b.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's sync of %s again: %v", commitOne, err)
	}
	branch.releaseHeld()
	answer := testwait.Receive(t, "CORE's held sync to finish after release", held)
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitTwo {
		t.Fatalf("CORE's held sync answered %+v (err %v), want its source at %s", answer.source, answer.err, commitTwo)
	}

	requireMapHeadOf(t, database, v1, commitOne)
	heads, err := cichecks.ReadHeads(ctx, database.Pool, []string{archRepo})
	if err != nil {
		t.Fatalf("ReadHeads: %v", err)
	}
	if m := heads[archRepo]; !m.TrustsStatusCreator("current-ci", 2) || m.TrustsStatusCreator("revoked-ci", 1) {
		t.Fatalf("the map head of %s = %#v, want H1's, which trusts current-ci 2 and not revoked-ci 1", archRepo, m)
	}
}

// A read of a commit a source imported before, where another source's newer read moved the map head
// to another commit's version, puts back the version of the commit it read: OPS imports H1, CORE
// imports H2, the branch moves back to H1, and OPS's read of H1, its own source unchanged, names
// H1's version again.
func TestAnUnchangedReadPutsBackTheVersionOfItsCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v1 := "status_creator:\n  login: current-ci\n  id: 2\n"
	v2 := "status_creator:\n  login: revoked-ci\n  id: 1\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	branch.ciChecks = map[string]string{commitOne: v1, commitTwo: v2}
	a, b, database := twoProcesses(t, branch)
	seedOPSSource(t, database)
	if _, err := b.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's sync at %s: %v", commitOne, err)
	}
	branch.moveHead(commitTwo)
	if _, err := a.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("CORE's sync at %s: %v", commitTwo, err)
	}
	requireMapHeadOf(t, database, v2, commitTwo)

	branch.moveHead(commitOne)
	if _, err := b.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's sync of %s again: %v", commitOne, err)
	}
	requireMapHeadOf(t, database, v1, commitOne)
}

// headRowVersion is the row version (xmin) of archRepo's map head, which every write of the row
// changes.
func headRowVersion(t *testing.T, database *store.Store) string {
	t.Helper()
	var version string
	if err := database.Pool.QueryRow(context.Background(),
		`select xmin::text from ci_check_map_heads where repo = $1`, archRepo).Scan(&version); err != nil {
		t.Fatalf("read the row version of %s's map head: %v", archRepo, err)
	}
	return version
}

// A read of the commit a source imported last, where the map head names that commit's version,
// writes the head row's read order and nothing else, and asks GitHub for no tree, no blob and no
// repository object: the default branch the first sync read stands for the rest of the hour.
func TestAnUnchangedReadOfItsOwnVersionMovesTheFenceAndReadsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mapYAML := "status_creator:\n  login: current-ci\n  id: 2\n"
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new(mapYAML)}
	importer, database := newImporterFixture(t, fake)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	rows, before := ciChecksMapRows(t, database), headRowVersion(t, database)
	trees, blobs := fake.reads()
	repositories := fake.repositoryReadCount()

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync of the unmoved head: %v", err)
	}
	if treesAfter, blobsAfter := fake.reads(); treesAfter != trees || blobsAfter != blobs {
		t.Fatalf("the unmoved head read %d trees and %d blobs, want 0 and 0", treesAfter-trees, blobsAfter-blobs)
	}
	if read := fake.repositoryReadCount() - repositories; read != 0 {
		t.Fatalf("the unmoved head read the repository object %d times, want none", read)
	}
	if after := headRowVersion(t, database); after == before {
		t.Fatalf("the unmoved head left the map head's row version %s, want a write of its read order", after)
	}
	if got := ciChecksMapRows(t, database); !reflect.DeepEqual(got, rows) {
		t.Fatalf("ci_check_maps after the unmoved head = %#v, want %#v", got, rows)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitOne)
}

// The map head of a repository takes the file of its default branch alone: CORE's source of
// legion/arch is on main and OPS's on release, whose files differ. Main's version is the head, and
// OPS's syncs, of a moved head and of an unchanged one, store no version, write no head row and
// mark no check state, however the two sources' passes alternate. Once the repository's default
// branch is release and the hour the importers believe the default branch they read has passed,
// release's version is the head, and CORE's syncs write nothing.
func TestOnlyTheDefaultBranchsSourceWritesTheMapHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	onMain := "status_creator:\n  login: main-ci\n  id: 1\n"
	onRelease := "status_creator:\n  login: release-ci\n  id: 2\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	branch.ciChecks = map[string]string{commitOne: onMain, commitTwo: onRelease}
	branch.moveBranch("release", commitTwo)
	core, ops, database := twoProcesses(t, branch)
	clock := clocktest.Held()
	core.Clock, ops.Clock = clock, clock
	seedOPSSourceOn(t, database, "release")
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'Open here', '{"kind":"user","id":"alice"}', 'U');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at)
			values ('legion/arch', 5, 'a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5', 'open', 'CORE-1', now());
	`); err != nil {
		t.Fatalf("seed an open pull request of %s: %v", archRepo, err)
	}
	sync := func(process *Importer, project string) {
		t.Helper()
		source, err := process.Sync(ctx, project, archRepo)
		if err != nil || source.LastError != nil {
			t.Fatalf("%s's sync: %+v, %v", project, source, err)
		}
	}
	clearMarks := func() {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `delete from check_states_owed`); err != nil {
			t.Fatalf("clear the marks: %v", err)
		}
	}

	sync(core, "CORE")
	requireMapHeadOf(t, database, onMain, commitOne)
	clearMarks()
	for round := range 3 {
		before := headRowVersion(t, database)
		sync(ops, "OPS")
		if after := headRowVersion(t, database); after != before {
			t.Fatalf("round %d: OPS's sync of release wrote the map head", round)
		}
		sync(core, "CORE")
		if marked := markedIssues(t, database.Pool); len(marked) != 0 {
			t.Fatalf("round %d: the two sources' syncs marked %v, want nothing", round, marked)
		}
	}
	requireMapHeadOf(t, database, onMain, commitOne)
	if rows := ciChecksMapRows(t, database); len(rows) != 1 {
		t.Fatalf("ci_check_maps = %#v, want main's version alone", rows)
	}

	branch.setDefaultBranch("release")
	repositories := branch.repositoryReadCount()
	sync(ops, "OPS")
	sync(core, "CORE")
	requireMapHeadOf(t, database, onMain, commitOne)
	if read := branch.repositoryReadCount() - repositories; read != 0 {
		t.Fatalf("the syncs within the hour read the repository object %d times, want none", read)
	}

	clock.Advance(time.Hour)
	clearMarks()
	sync(ops, "OPS")
	requireMapHeadOf(t, database, onRelease, commitTwo)
	if marked := markedIssues(t, database.Pool); !slices.Equal(marked, []string{"CORE-1"}) {
		t.Fatalf("the move of the map head to release's version marked %v, want CORE-1", marked)
	}
	before := headRowVersion(t, database)
	sync(core, "CORE")
	if after := headRowVersion(t, database); after != before {
		t.Fatal("CORE's sync of main, no longer the default branch, wrote the map head")
	}
	requireMapHeadOf(t, database, onRelease, commitTwo)
}

// A default branch GitHub does not answer leaves the map head as it is and is logged once, never
// guessed, and the architecture still imports; once GitHub answers, the head takes the file.
func TestAnUnansweredDefaultBranchLeavesTheMapHeadAlone(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	ctx := context.Background()
	mapYAML := "status_creator:\n  login: current-ci\n  id: 2\n"
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new(mapYAML), defaultBranchStatus: http.StatusBadGateway}
	importer, database := newImporterFixture(t, fake)
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))

	for _, commit := range []string{commitOne, commitTwo} {
		fake.commit = commit
		source, err := importer.Sync(ctx, "CORE", archRepo)
		if err != nil || source.LastError != nil || source.LastCommit == nil || *source.LastCommit != commit {
			t.Fatalf("sync at %s with no default branch: %+v, %v; want the architecture imported", commit, source, err)
		}
		if heads := ciChecksMapHeads(t, database); len(heads) != 0 {
			t.Fatalf("a sync at %s with no default branch wrote the map head %+v", commit, heads)
		}
	}
	if lines := loggedLines(t, logged, "dispatch: read no default branch for the CI checks map"); len(lines) != 1 || lines[0]["repo"] != archRepo {
		t.Fatalf("logged %v, want one line naming %s:\n%s", lines, archRepo, logged.String())
	}

	fake.defaultBranchStatus = 0
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync once GitHub answers the default branch: %v", err)
	}
	requireMapHeadOf(t, database, mapYAML, commitTwo)
}

// A read of the default branch that began before another read of the same repository and answers
// after it never replaces that newer answer: CORE's source is on main and OPS's on release, in one
// process. CORE's read is held answering main, the default branch becomes release, and OPS's read
// names release and imports release's map. Once CORE's read answers main, CORE decides by release,
// so it writes no map head, release's version stays the head, and the next syncs of both sources
// believe release with no read of the repository object.
func TestAHeldOlderDefaultBranchReadNeverReplacesANewerOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	onMain := "status_creator:\n  login: main-ci\n  id: 1\n"
	onRelease := "status_creator:\n  login: release-ci\n  id: 2\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	branch.ciChecks = map[string]string{commitOne: onMain, commitTwo: onRelease}
	branch.moveBranch("release", commitTwo)
	importer, _, database := twoProcesses(t, branch)
	seedOPSSourceOn(t, database, "release")

	branch.holdNextRepositoryRead(0)
	held := syncInBackground(importer)
	branch.waitHeld(t)
	branch.setDefaultBranch("release")
	if _, err := importer.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's sync of release: %v", err)
	}
	requireMapHeadOf(t, database, onRelease, commitTwo)
	branch.releaseHeld()
	answer := testwait.Receive(t, "CORE's sync to finish after its read of the default branch", held)
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitOne {
		t.Fatalf("CORE's sync answered %+v (err %v), want its source at %s", answer.source, answer.err, commitOne)
	}
	requireMapHeadOf(t, database, onRelease, commitTwo)

	reads, before := branch.repositoryReadCount(), headRowVersion(t, database)
	for _, project := range []string{"CORE", "OPS"} {
		if _, err := importer.Sync(ctx, project, archRepo); err != nil {
			t.Fatalf("%s's next sync: %v", project, err)
		}
	}
	if read := branch.repositoryReadCount() - reads; read != 0 {
		t.Fatalf("the next syncs read the repository object %d times, want none", read)
	}
	if after := headRowVersion(t, database); after == before {
		t.Fatal("OPS's next sync wrote no read of the map head; the process does not believe release")
	}
	requireMapHeadOf(t, database, onRelease, commitTwo)
}

// A read of the default branch that began before another read of the same repository and fails
// after it never erases that newer answer: CORE's and OPS's sources are both on main, in one
// process. CORE's read is held answering 404, OPS's read names main and imports main's map, and
// once CORE's read fails, CORE decides by main, and the next sync believes main with no read of
// the repository object.
func TestAHeldFailedDefaultBranchReadNeverErasesANewerAnswer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	onMain := "status_creator:\n  login: main-ci\n  id: 1\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles()})
	branch.ciChecks = map[string]string{commitOne: onMain}
	importer, _, database := twoProcesses(t, branch)
	seedOPSSource(t, database)

	branch.holdNextRepositoryRead(http.StatusNotFound)
	held := syncInBackground(importer)
	branch.waitHeld(t)
	if _, err := importer.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's sync of main: %v", err)
	}
	requireMapHeadOf(t, database, onMain, commitOne)
	before := headRowVersion(t, database)
	branch.releaseHeld()
	answer := testwait.Receive(t, "CORE's sync to finish after its failed read of the default branch", held)
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitOne {
		t.Fatalf("CORE's sync answered %+v (err %v), want its source at %s", answer.source, answer.err, commitOne)
	}
	if after := headRowVersion(t, database); after == before {
		t.Fatal("CORE's sync wrote no read of the map head; its failed read erased main")
	}

	reads := branch.repositoryReadCount()
	if _, err := importer.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's next sync: %v", err)
	}
	if read := branch.repositoryReadCount() - reads; read != 0 {
		t.Fatalf("the next sync read the repository object %d times, want none", read)
	}
	requireMapHeadOf(t, database, onMain, commitOne)
}

// seedOpenPullRequest gives CORE-1 an open pull request of archRepo, whose check states a move of
// the repository's map head marks owed.
func seedOpenPullRequest(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'Open here', '{"kind":"user","id":"alice"}', 'U');
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, event_at)
			values ('legion/arch', 5, 'a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5', 'open', 'CORE-1', now());
	`); err != nil {
		t.Fatalf("seed an open pull request of %s: %v", archRepo, err)
	}
}

// takeMarks is each issue check_states_owed holds a mark of, which it then clears.
func takeMarks(t *testing.T, database *store.Store) []string {
	t.Helper()
	marked := markedIssues(t, database.Pool)
	if _, err := database.Pool.Exec(context.Background(), `delete from check_states_owed`); err != nil {
		t.Fatalf("clear the marks: %v", err)
	}
	return marked
}

// requireRetiredMapHead fails t unless archRepo's head row names no version, so ReadHeads answers no
// map of the repository.
func requireRetiredMapHead(t *testing.T, database *store.Store) {
	t.Helper()
	if got := ciChecksMapHeads(t, database); len(got) != 1 || got[0].mapID != 0 {
		t.Fatalf("ci_check_map_heads = %+v, want %s's row naming no version", got, archRepo)
	}
	heads, err := cichecks.ReadHeads(context.Background(), database.Pool, []string{archRepo})
	if err != nil {
		t.Fatalf("ReadHeads: %v", err)
	}
	if len(heads) != 0 {
		t.Fatalf("ReadHeads = %#v, want no map of %s", heads, archRepo)
	}
}

// A map head that no enabled source on the repository's default branch can refresh proves nothing:
// once the default branch is trunk, which no source imports, CORE's sync of main imports its
// architecture, retires the head, so ReadHeads answers no map, and marks the check states of the
// repository's open pull request; its next sync writes its newer read into the retired head and
// marks nothing. A source on trunk then names trunk's version again.
func TestAMapHeadNoSourceOnTheDefaultBranchCanRefreshIsRetired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	onMain := "status_creator:\n  login: main-ci\n  id: 1\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles()})
	branch.ciChecks = map[string]string{commitOne: onMain}
	importer, _, database := twoProcesses(t, branch)
	clock := clocktest.Held()
	importer.Clock = clock
	seedOpenPullRequest(t, database)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("CORE's sync of main: %v", err)
	}
	requireMapHeadOf(t, database, onMain, commitOne)
	takeMarks(t, database)

	branch.moveBranch("trunk", commitOne)
	branch.setDefaultBranch("trunk")
	clock.Advance(time.Hour)
	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err != nil || source.LastError != nil || source.LastCommit == nil || *source.LastCommit != commitOne {
		t.Fatalf("CORE's sync of main once trunk is the default branch: %+v, %v; want its architecture imported", source, err)
	}
	requireRetiredMapHead(t, database)
	if marked := takeMarks(t, database); !slices.Equal(marked, []string{"CORE-1"}) {
		t.Fatalf("the retirement marked %v, want CORE-1", marked)
	}
	before := headReadSeq(t, database)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("CORE's next sync: %v", err)
	}
	if after := headReadSeq(t, database); after <= before {
		t.Fatalf("CORE's next sync left the retired head's read_seq at %d, want above %d", after, before)
	}
	requireRetiredMapHead(t, database)
	if marked := takeMarks(t, database); len(marked) != 0 {
		t.Fatalf("CORE's next sync marked %v, want nothing", marked)
	}

	seedOPSSourceOn(t, database, "trunk")
	if _, err := importer.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's sync of trunk: %v", err)
	}
	requireMapHeadOf(t, database, onMain, commitOne)
	if marked := takeMarks(t, database); !slices.Equal(marked, []string{"CORE-1"}) {
		t.Fatalf("the source on trunk's import marked %v, want CORE-1", marked)
	}
}

// A default branch renamed from main to trunk leaves CORE's source on a branch GitHub no longer has,
// so its sync fails at the head lookup, and still retires the map head no source can refresh.
func TestARenamedDefaultBranchRetiresTheMapHeadOfItsOldSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	onMain := "status_creator:\n  login: main-ci\n  id: 1\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles()})
	branch.ciChecks = map[string]string{commitOne: onMain}
	importer, _, database := twoProcesses(t, branch)
	clock := clocktest.Held()
	importer.Clock = clock
	seedOpenPullRequest(t, database)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("CORE's sync of main: %v", err)
	}
	requireMapHeadOf(t, database, onMain, commitOne)
	takeMarks(t, database)

	branch.moveBranch("trunk", commitOne)
	branch.removeBranch("main")
	branch.setDefaultBranch("trunk")
	clock.Advance(time.Hour)
	if source, err := importer.Sync(ctx, "CORE", archRepo); err == nil || source.LastError == nil {
		t.Fatalf("CORE's sync of a main GitHub no longer has: %+v, %v; want its head lookup's failure", source, err)
	}
	requireRetiredMapHead(t, database)
	if marked := takeMarks(t, database); !slices.Equal(marked, []string{"CORE-1"}) {
		t.Fatalf("the retirement marked %v, want CORE-1", marked)
	}
}

// headReadSeq is the read_seq archRepo's map head holds.
func headReadSeq(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var seq int64
	if err := database.Pool.QueryRow(context.Background(),
		`select read_seq from ci_check_map_heads where repo = $1`, archRepo).Scan(&seq); err != nil {
		t.Fatalf("read the read_seq of %s's map head: %v", archRepo, err)
	}
	return seq
}

// A read that finds no source on the default branch is as new a read of the repository as a
// version's, so an older read never writes a version over it, where the repository has no head
// row: process A believes main, takes its place in the order of reads and is held at its head
// lookup; the default branch becomes trunk, which no source imports, and process B's sync of OPS's
// source on release stores a head naming no version, which marks nothing. Once A's sync finishes,
// it imports CORE's architecture and stores no version, so ReadHeads answers no map.
func TestANewerRetirementKeepsAnOlderVersionOutOfAnAbsentHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	onMain := "status_creator:\n  login: main-ci\n  id: 1\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles()})
	branch.ciChecks = map[string]string{commitOne: onMain}
	branch.moveBranch("release", commitOne)
	a, b, database := twoProcesses(t, branch)
	seedOPSSourceOn(t, database, "release")
	seedOpenPullRequest(t, database)
	if marked := takeMarks(t, database); !slices.Equal(marked, []string{"CORE-1"}) {
		t.Fatalf("the open pull request's seed marked %v, want CORE-1", marked)
	}

	branch.holdNextHeadLookup()
	held := syncInBackground(a)
	branch.waitHeld(t)
	branch.setDefaultBranch("trunk")
	if _, err := b.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's sync of release once trunk is the default branch: %v", err)
	}
	requireRetiredMapHead(t, database)
	if marked := takeMarks(t, database); len(marked) != 0 {
		t.Fatalf("the retirement of an absent head marked %v, want nothing", marked)
	}
	branch.releaseHeld()
	answer := testwait.Receive(t, "CORE's held sync to finish after release", held)
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitOne {
		t.Fatalf("CORE's held sync answered %+v (err %v), want its source at %s", answer.source, answer.err, commitOne)
	}
	requireRetiredMapHead(t, database)
	if rows := ciChecksMapRows(t, database); len(rows) != 0 {
		t.Fatalf("ci_check_maps = %#v, want no version stored by the older read", rows)
	}
	if marked := takeMarks(t, database); len(marked) != 0 {
		t.Fatalf("CORE's held sync marked %v, want nothing", marked)
	}
}

// A read that finds no source on the default branch is as new a read of the repository as a
// version's, so an older read never puts a version back over it, where the head is retired already:
// process A believes main and imports main's version; the default branch becomes trunk and process
// B's sync of OPS's source on release retires the head. A's next sync takes its place in the order
// of reads and is held at its head lookup, and B's next sync writes its newer read into the retired
// head and marks nothing. Once A's sync finishes, the head is still retired.
func TestANewerRetirementKeepsAnOlderVersionOutOfARetiredHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	onMain := "status_creator:\n  login: main-ci\n  id: 1\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles()})
	branch.ciChecks = map[string]string{commitOne: onMain}
	branch.moveBranch("release", commitOne)
	a, b, database := twoProcesses(t, branch)
	seedOPSSourceOn(t, database, "release")
	seedOpenPullRequest(t, database)
	if _, err := a.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("CORE's sync of main: %v", err)
	}
	requireMapHeadOf(t, database, onMain, commitOne)
	branch.setDefaultBranch("trunk")
	if _, err := b.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's sync of release once trunk is the default branch: %v", err)
	}
	requireRetiredMapHead(t, database)
	takeMarks(t, database)

	branch.holdNextHeadLookup()
	held := syncInBackground(a)
	branch.waitHeld(t)
	before := headReadSeq(t, database)
	if _, err := b.Sync(ctx, "OPS", archRepo); err != nil {
		t.Fatalf("OPS's next sync of release: %v", err)
	}
	if after := headReadSeq(t, database); after <= before {
		t.Fatalf("OPS's next sync left the retired head's read_seq at %d, want above %d", after, before)
	}
	if marked := takeMarks(t, database); len(marked) != 0 {
		t.Fatalf("OPS's next sync marked %v, want nothing", marked)
	}
	branch.releaseHeld()
	answer := testwait.Receive(t, "CORE's held sync to finish after release", held)
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitOne {
		t.Fatalf("CORE's held sync answered %+v (err %v), want its source at %s", answer.source, answer.err, commitOne)
	}
	requireRetiredMapHead(t, database)
	if marked := takeMarks(t, database); len(marked) != 0 {
		t.Fatalf("CORE's held sync marked %v, want nothing", marked)
	}
}

// A source whose last_commit already equals the head and whose repository has no head row reads
// the file once and stores a row and the head row that names it; the next sync of the same head
// reads nothing more.
func TestTheFirstSyncReadsTheMapOfAnUnmovedHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := validFiles()
	mapYAML := "app_id: 15368\nstatus_creator:\n  login: Widgets-CI\n  id: 7001\n"
	fake := &fakeSource{t: t, files: files, commit: commitOne, ciChecks: new(mapYAML)}
	importer, database := newImporterFixture(t, fake)

	// The source as a release before the map tables left it: synced at commitOne.
	if _, err := database.Pool.Exec(ctx, `
		update architecture_sources
		set last_sync_at = now() - interval '1 hour', last_commit = $1, last_tree_sha = $2, last_error = null
		where project_key = 'CORE' and repo = $3
	`, commitOne, archTreeSHA(commitOne, files, false), archRepo); err != nil {
		t.Fatalf("seed pre-deploy source state: %v", err)
	}

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("first sync at unmoved head: %v", err)
	}
	trees1, blobs1 := fake.reads()
	if trees1 != 1 || blobs1 != 1 {
		t.Fatalf("first sync at unmoved head made %d tree reads and %d blob reads, want 1 (.dispatch) and 1 (ci-checks.yaml)", trees1, blobs1)
	}
	rows := ciChecksMapRows(t, database)
	if len(rows) != 1 || rows[0].commitSHA != commitOne || rows[0].blobSHA != ciChecksBlobSHA(mapYAML) {
		t.Fatalf("ci_check_maps after first sync = %#v, want 1 row at %s", rows, commitOne)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitOne)

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("second sync at unmoved head: %v", err)
	}
	if trees2, blobs2 := fake.reads(); trees2 != trees1 || blobs2 != blobs1 {
		t.Fatalf("second sync at unmoved head read %d trees and %d blobs, want 0 and 0", trees2-trees1, blobs2-blobs1)
	}
	if rows2 := ciChecksMapRows(t, database); len(rows2) != 1 {
		t.Fatalf("ci_check_maps after second sync = %d rows, want 1", len(rows2))
	}
}

// A moved head whose .dispatch entries are unchanged makes exactly one GitHub listing (.dispatch)
// and no blob read.
func TestAnImportOfAMovedHeadWithNothingChangedMakesOneGitHubListing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new("app_id: 15368\n")}
	importer, database := newImporterFixture(t, fake)

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	treesBefore, blobsBefore := fake.reads()

	fake.commit = commitTwo
	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err != nil {
		t.Fatalf("moved head sync: %v", err)
	}
	if source.LastCommit == nil || *source.LastCommit != commitTwo || source.LastError != nil {
		t.Fatalf("source = %+v, want commit %s with no error", source, commitTwo)
	}
	treesAfter, blobsAfter := fake.reads()
	if gotTrees, gotBlobs := treesAfter-treesBefore, blobsAfter-blobsBefore; gotTrees != 1 || gotBlobs != 0 {
		t.Fatalf("moved head with unchanged .dispatch made %d tree listings and %d blob reads, want 1 and 0", gotTrees, gotBlobs)
	}
	rows := ciChecksMapRows(t, database)
	if len(rows) != 1 {
		t.Fatalf("ci_check_maps has %d rows, want 1", len(rows))
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitTwo)
}

// A refused .dispatch/ci-checks.yaml stores no row and moves no head row, so the importer keeps the
// refused blob: a moved head that lists the same refused file reads no blob, as a moved head with
// nothing changed does, and a sync of the unmoved head of a repository that has no head row lists
// nothing more, since its first sync was the read of that head. A fixed file at a later head is
// read and stored, and the head row names it.
func TestARefusedCIChecksMapIsReadOncePerBlob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new("unknown_member: true\n")}
	importer, database := newImporterFixture(t, fake)

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync with a refused map: %v", err)
	}
	trees, blobs := fake.reads()
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("second sync of the unmoved head: %v", err)
	}
	if treesAfter, blobsAfter := fake.reads(); treesAfter != trees || blobsAfter != blobs {
		t.Fatalf("a sync of the unmoved head after the refusal read %d trees and %d blobs, want 0 and 0", treesAfter-trees, blobsAfter-blobs)
	}

	fake.commit = commitTwo
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync of a moved head with the same refused map: %v", err)
	}
	treesMoved, blobsMoved := fake.reads()
	if treesMoved-trees != 1 || blobsMoved-blobs != 0 {
		t.Fatalf("a moved head with the same refused map made %d tree listings and %d blob reads, want 1 and 0", treesMoved-trees, blobsMoved-blobs)
	}
	if rows := ciChecksMapRows(t, database); len(rows) != 0 {
		t.Fatalf("ci_check_maps holds %d rows after two refusals, want none: %#v", len(rows), rows)
	}
	if heads := ciChecksMapHeads(t, database); len(heads) != 0 {
		t.Fatalf("ci_check_map_heads holds %+v after two refusals, want no row", heads)
	}

	fake.commit = commitThree
	fake.ciChecks = new("app_id: 15368\n")
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync of the fixed map: %v", err)
	}
	rows := ciChecksMapRows(t, database)
	if len(rows) != 1 || rows[0].commitSHA != commitThree {
		t.Fatalf("ci_check_maps after the fixed map = %#v, want one row at %s", rows, commitThree)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitThree)
}

// A commit with no .dispatch/ci-checks.yaml stores one row whose blob_sha is empty and the head row
// that names it, and stores no second row and keeps the head row's version when a later commit also
// holds no file; a failed GitHub read of the file fails the sync rather than skipping it, and leaves
// the head row as it was.
func TestAnAbsentCIChecksMapStoresOnceAndAGitHubReadFailureFailsTheSync(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne}
	importer, database := newImporterFixture(t, fake)

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync without file: %v", err)
	}
	rows := ciChecksMapRows(t, database)
	if len(rows) != 1 || rows[0].blobSHA != "" || !reflect.DeepEqual(rows[0].parsed, cichecks.Map{Apps: map[string]int64{}}) {
		t.Fatalf("rows after absent file = %#v, want 1 empty row with blob_sha ''", rows)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitOne)

	fake.commit = commitTwo
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("second sync without file: %v", err)
	}
	if rows2 := ciChecksMapRows(t, database); len(rows2) != 1 {
		t.Fatalf("rows after second absent commit = %d, want 1", len(rows2))
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitTwo)

	fake.commit = commitThree
	fake.ciChecks = new("app_id: 15368\n")
	fake.ciChecksBlobStatus = http.StatusInternalServerError
	source, err := importer.Sync(ctx, "CORE", archRepo)
	if err == nil {
		t.Fatal("sync succeeded despite 500 on ci-checks.yaml blob read, want failure")
	}
	if source.LastError == nil {
		t.Fatalf("source.LastError = nil, want recorded error")
	}
	if rows3 := ciChecksMapRows(t, database); len(rows3) != 1 {
		t.Fatalf("rows after failed blob read = %d, want 1", len(rows3))
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitTwo)
}

// A branch that moves from A, whose file names a status creator, to C, whose file names another,
// and back to A, names A's version again: the move back stores no row, since the table holds A's
// text already, reads no blob of A's file, and points the head row at A's row, at commit A, which
// it logs as a version that is not new.
func TestABranchThatMovesBackNamesTheVersionOfItsCommitAgain(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.Swap).
	ctx := context.Background()
	atA := "app_id: 15368\nstatus_creator:\n  login: Widgets-CI\n  id: 7001\n"
	atC := "app_id: 15368\nstatus_creator:\n  login: Widgets-Bot\n  id: 7002\n"
	fake := &fakeSource{t: t, files: validFiles(), commit: commitOne, ciChecks: new(atA)}
	importer, database := newImporterFixture(t, fake)

	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync at A: %v", err)
	}
	fake.commit, fake.ciChecks = commitTwo, new(atC)
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("sync at C: %v", err)
	}
	rows := ciChecksMapRows(t, database)
	if len(rows) != 2 || rows[0].commitSHA != commitOne || rows[0].blobSHA != ciChecksBlobSHA(atA) ||
		rows[1].commitSHA != commitTwo || rows[1].blobSHA != ciChecksBlobSHA(atC) {
		t.Fatalf("ci_check_maps after A and C = %#v, want A's row at %s and C's at %s", rows, commitOne, commitTwo)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[1].id, commitTwo)

	fake.commit, fake.ciChecks = commitOne, new(atA)
	_, blobsBefore := fake.reads()
	logged := &logtest.Buffer{}
	restore := logtest.Swap(t, slog.NewJSONHandler(logged, nil))
	_, err := importer.Sync(ctx, "CORE", archRepo)
	restore()
	if err != nil {
		t.Fatalf("sync back at A: %v", err)
	}
	if _, blobsAfter := fake.reads(); blobsAfter != blobsBefore {
		t.Fatalf("the sync back at A made %d blob reads, want none: the table holds A's version", blobsAfter-blobsBefore)
	}
	if got := ciChecksMapRows(t, database); !reflect.DeepEqual(got, rows) {
		t.Fatalf("ci_check_maps after the move back = %#v, want the two rows %#v", got, rows)
	}
	requireCIChecksMapHead(t, database, archRepo, rows[0].id, commitOne)
	imported := loggedLines(t, logged, ciChecksImportedLine)
	if len(imported) != 1 || imported[0]["repo"] != archRepo || imported[0]["commit"] != commitOne || imported[0]["new"] != false {
		t.Fatalf("the sync back at A logged %v, want one %q line with repo=%s commit=%s new=false:\n%s",
			imported, ciChecksImportedLine, archRepo, commitOne, logged.String())
	}
}

// dispatchListingCommit is the commit of cybermonklabs/legion whose .dispatch listing
// testdata/dispatch-tree.json holds, captured with
// `gh api 'repos/cybermonklabs/legion/git/trees/9414e66675b8aed9ce7e3dd48e8b834ba04db6bd:.dispatch'`.
const dispatchListingCommit = "9414e66675b8aed9ce7e3dd48e8b834ba04db6bd"

// GitHub's own listing of .dispatch, served as GitHub answered it, passes the importer's keep rule
// (isDispatchEntry) with the architecture subtree, whose id is the id of that commit's
// .dispatch/architecture tree (`git rev-parse <commit>:.dispatch/architecture`, the id
// last_tree_sha holds), and the file with its blob id and size. So the first listing of a sync
// names what the importer compares with the stored tree and the stored map's blob.
func TestGitHubsDispatchListingNamesTheArchitectureSubtreeAndTheMap(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile("testdata/dispatch-tree.json")
	if err != nil {
		t.Fatalf("read the captured listing: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		if ref := r.PathValue("ref"); r.PathValue("owner") != "cybermonklabs" || r.PathValue("repo") != "legion" || ref != dispatchListingCommit+":"+dispatchDir {
			t.Errorf("tree read %s/%s %q, want cybermonklabs/legion %s:%s", r.PathValue("owner"), r.PathValue("repo"), ref, dispatchListingCommit, dispatchDir)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
	client := newGitHubClient(t, mux)
	listing, err := client.Dir(context.Background(), "ghs_test", "cybermonklabs", "legion", dispatchListingCommit, dispatchDir, isDispatchEntry)
	if err != nil {
		t.Fatalf("list .dispatch: %v", err)
	}
	type entry struct {
		name, sha string
		size      int64
	}
	var got []entry
	for _, file := range listing.Files {
		got = append(got, entry{name: file.Name, sha: file.SHA, size: file.Size})
	}
	want := []entry{
		{name: archSubdirName, sha: "b9cd6903a520339d15d2da9ebd32067d3ff943fd"},
		{name: cichecks.FileName, sha: "f374666f63ddb42c107ab04f42ece6f328d37ad0", size: 132},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the .dispatch listing kept %+v, want %+v", got, want)
	}
}

// headInsertStatement is a statement that inserts a row of ci_check_map_heads.
var headInsertStatement = regexp.MustCompile(`(?is)^\s*insert\s+into\s+ci_check_map_heads\b`)

// heldHeadInsert is a statement tracer that holds the first insert into ci_check_map_heads the
// pool it traces starts (headInsertStatement) until the test releases it, so another process can
// write the head row between that process's read of the row, which found none, and its write.
type heldHeadInsert struct {
	hold releasableHold
	once sync.Once
	t    *testing.T
}

func (h *heldHeadInsert) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if headInsertStatement.MatchString(data.SQL) {
		h.once.Do(func() {
			held, release := h.hold.channels(h.t)
			h.hold.arrived.Do(func() { close(held) })
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	}
	return ctx
}

func (*heldHeadInsert) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// heldInsertProcess is a third importer on database whose pool holds its first head insert
// (heldHeadInsert), as a server process of its own, reading branch.
func heldInsertProcess(t *testing.T, database *store.Store, branch *movingBranch) (*Importer, *heldHeadInsert) {
	t.Helper()
	hold := &heldHeadInsert{t: t}
	process := NewImporter(&store.Store{Pool: storetest.Traced(t, database.Pool, hold, nil)},
		newGitHubClient(t, branch.handler()), events.NewBroker())
	t.Cleanup(process.Close)
	return process, hold
}

// A retirement that read no head row, and then finds the head row another process wrote while it
// was held, logs the retirement of the version it withdraws: process A believes main, takes its
// place in the order of reads and is held at its head lookup; process R believes trunk, which no
// source imports, and its sync of OPS's source on release reads no head row and is held before its
// insert of one. A then stores main's version, and once R goes on, R retires it and logs so.
func TestARetirementThatFindsAHeadWrittenSinceItsReadLogsIt(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	ctx := context.Background()
	onMain := "status_creator:\n  login: main-ci\n  id: 1\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles()})
	branch.ciChecks = map[string]string{commitOne: onMain}
	branch.moveBranch("release", commitOne)
	a, _, database := twoProcesses(t, branch)
	r, insert := heldInsertProcess(t, database, branch)
	seedOPSSourceOn(t, database, "release")
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))

	branch.holdNextHeadLookup()
	versionSync := syncInBackground(a)
	branch.waitHeld(t)
	branch.setDefaultBranch("trunk")
	retirement := make(chan syncAnswer, 1)
	go func() {
		source, err := r.Sync(ctx, "OPS", archRepo)
		retirement <- syncAnswer{source: source, err: err}
	}()
	insert.hold.waitHeld(t)
	branch.releaseHeld()
	if answer := testwait.Receive(t, "A's sync of main", versionSync); answer.err != nil {
		t.Fatalf("A's sync of main: %v", answer.err)
	}
	requireMapHeadOf(t, database, onMain, commitOne)
	insert.hold.releaseHeld(t)
	if answer := testwait.Receive(t, "R's sync of release", retirement); answer.err != nil {
		t.Fatalf("R's sync of release: %v", answer.err)
	}

	requireRetiredMapHead(t, database)
	if lines := loggedLines(t, logged, ciChecksRetiredMessage); len(lines) != 1 || lines[0]["repo"] != archRepo {
		t.Fatalf("logged %v, want one %q line naming %s:\n%s", lines, ciChecksRetiredMessage, archRepo, logged.String())
	}
}

// A version write that read no head row, and then finds the head row another process wrote naming
// the same version, logs nothing: CORE's and OPS's sources are both on main, whose version
// ci_check_maps holds already. Process B's sync of OPS takes its place in the order of reads and is
// held at its head lookup; process V's sync of CORE takes a later place, reads no head row and is
// held before its insert of one. B then stores the head naming the version and logs it, and once V
// goes on, its write names the same version and logs nothing.
func TestAVersionWriteThatFindsTheSameVersionWrittenSinceItsReadLogsNothing(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	ctx := context.Background()
	onMain := "status_creator:\n  login: main-ci\n  id: 1\n"
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles()})
	branch.ciChecks = map[string]string{commitOne: onMain}
	_, b, database := twoProcesses(t, branch)
	v, insert := heldInsertProcess(t, database, branch)
	seedOPSSource(t, database)
	if _, err := database.Pool.Exec(ctx, `
		insert into ci_check_maps (repo, commit_sha, blob_sha, apps, status_creator_login, status_creator_id)
		values ($1, $2, $3, '{}', 'main-ci', 1)
	`, archRepo, commitOne, ciChecksBlobSHA(onMain)); err != nil {
		t.Fatalf("store main's version: %v", err)
	}
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))

	branch.holdNextHeadLookup()
	first := make(chan syncAnswer, 1)
	go func() {
		source, err := b.Sync(ctx, "OPS", archRepo)
		first <- syncAnswer{source: source, err: err}
	}()
	branch.waitHeld(t)
	second := syncInBackground(v)
	insert.hold.waitHeld(t)
	branch.releaseHeld()
	if answer := testwait.Receive(t, "B's sync of OPS", first); answer.err != nil {
		t.Fatalf("B's sync of OPS: %v", answer.err)
	}
	insert.hold.releaseHeld(t)
	if answer := testwait.Receive(t, "V's sync of CORE", second); answer.err != nil {
		t.Fatalf("V's sync of CORE: %v", answer.err)
	}

	requireMapHeadOf(t, database, onMain, commitOne)
	if lines := loggedLines(t, logged, ciChecksImportedLine); len(lines) != 1 {
		t.Fatalf("logged %d %q lines, want B's alone:\n%s", len(lines), ciChecksImportedLine, logged.String())
	}
}

package main

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func writeFilePathProjects(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	for _, stmt := range []string{
		`insert into projects (key, name, default_assignee, visibility) values
			('FPUB', 'Public', 'alice', 'public'), ('FPRIV', 'Private', 'alice', 'private')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values
			('FPUB-1', 'FPUB', 1, 'Public', 'todo', '{"kind":"user","id":"alice"}', 'a'),
			('FPRIV-1', 'FPRIV', 1, 'Private', 'todo', '{"kind":"user","id":"alice"}', 'a')`,
		`insert into repo_projects (repo, project, created_by) values ('ledger-org/app', 'FPRIV', '{"kind":"user","id":"alice"}')`,
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values
			('ledger-org/app', 1, 'head-one', 'open', null),
			('octo/app', 2, 'head-two', 'open', 'FPUB-1'),
			('octo/app', 3, 'wombat', 'open', 'FPRIV-1')`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

func filePathRows[T any](t *testing.T, ctx context.Context, database *store.Store, query string) []T {
	t.Helper()
	rows, err := database.Pool.Query(ctx, query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[T])
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

func writeFilePathRows(t *testing.T, ctx context.Context, database *store.Store, statements ...string) {
	t.Helper()
	for _, stmt := range statements {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
}

func sameName(name string) string { return name }

// TestAPrivateFilePathIsReplacedInEveryColumnThatNamesIt writes, in each column that holds a file
// path, a path of a private repository, project or issue's pull request beside a public row's and
// one that both hold. The copy replaces the first alike in every column, keeps the other two, and
// keeps each file's owners. The word wombat is a private row's id too, which the id rule replaces
// everywhere but in a path that stays.
func TestAPrivateFilePathIsReplacedInEveryColumnThatNamesIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeFilePathProjects(t, ctx, database)
	for _, stmt := range []string{
		`insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at) values
			('ledger-org/app', 1, 'head-one', 'main', '{secret/plan.go,secret/plan_test.go,web/wombat.go}', '', now()),
			('octo/app', 2, 'head-two', 'main', '{lib/shown.go,web/wombat.go}', '', now()),
			('octo/app', 3, 'wombat', 'main', '{lib/hidden.go,lib/shown.go}', '', now())`,
		`insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at) values
			('ledger-org/app', 'base', '.github/CODEOWNERS', E'# The ledger.\n* all@example.com\n/secret/*_test.go @testers\n', '', now()),
			('octo/app', 'base', '.github/CODEOWNERS', E'*.go go@example.com\n/lib/ lib@example.com\n', '', now())`,
		`insert into architecture_snapshots (id, project_key, commit, files) values
			(901, 'FPRIV', 'c1', '{"ledger.md":"private prose","overview.md":"private prose"}'),
			(902, 'FPUB', 'c1', '{"index.md":"public prose","overview.md":"public prose"}')`,
		`insert into ci_check_maps (repo, commit_sha, blob_sha, apps, entries, workflows) values
			('ledger-org/app', 'c1', 'b1', '{}', '{"compile":["audit"]}', '{"audit":".github/workflows/audit.yaml","ci":".github/workflows/ci.yaml"}'),
			('octo/app', 'c1', 'b1', '{}', '{}', '{"ci":".github/workflows/ci.yaml"}')`,
		`insert into merge_window_verdicts (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at) values
			('ledger-org/app', 'head-one', 1, 'failure', 'Not judged: the owners of secret/plan.go in #1', 's1', now()),
			('octo/app', 'head-two', 2, 'failure', 'Not judged: the owners of web/wombat.go in #2', 's2', now()),
			('octo/app', 'wombat', 3, 'failure', 'Could not judge, holds nothing: the owners of lib/hidden.go in #3', 's3', now())`,
		`insert into merge_window_passes (repo, missing_facts) values
			('ledger-org/app', '{"judged_at":"2026-12-01T12:00:00Z","since":{
				"the owners of secret/plan.go in #1":"2026-12-01T11:51:00Z","the merge queue of ledger-org/app":"2026-12-01T11:52:00Z"}}'),
			('octo/app', '{"judged_at":"2026-12-01T12:00:00Z","since":{
				"the owners of web/wombat.go in #2":"2026-12-01T11:53:00Z","the owners of lib/hidden.go in #3":"2026-12-01T11:54:00Z"}}')`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if _, _, err := scrubPrivateData(ctx, database, nil, 7, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}

	if got, want := filePathRows[[]string](t, ctx, database, `select files from pull_request_window_files order by number`), [][]string{
		{"p000006/p000004.go", "p000006/p000005.go", "web/wombat.go"},
		{"lib/shown.go", "web/wombat.go"},
		{"lib/p000002.go", "lib/shown.go"},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the changed files are %q, want %q", got, want)
	}
	owners := filePathRows[string](t, ctx, database, `select content from merge_window_code_owners order by repo = 'octo/app'`)
	if want := []string{
		"* all@example.com\n/p000006/p000005.go @testers\n",
		"*.go go@example.com\n/lib/ lib@example.com\n",
	}; !slices.Equal(owners, want) {
		t.Fatalf("the code owners files are %q, want %q", owners, want)
	}
	for _, row := range []struct {
		repo        int
		path, owner string
	}{
		{0, "p000006/p000004.go", "all@example.com"},
		{0, "p000006/p000005.go", "@testers"},
		{0, "web/wombat.go", "all@example.com"},
		{1, "web/wombat.go", "go@example.com"},
		{1, "lib/shown.go", "lib@example.com"},
		{1, "lib/p000002.go", "lib@example.com"},
	} {
		if got := mergewindow.ParseCodeOwners(owners[row.repo]).Owners(row.path); !slices.Equal(got, []string{row.owner}) {
			t.Errorf("the copied owners of %s are %q, want %s", row.path, got, row.owner)
		}
	}
	if got, want := filePathRows[[]string](t, ctx, database, `select array(select k from jsonb_object_keys(files) k order by k collate "C") from architecture_snapshots order by id`), [][]string{
		{"overview.md", "p000003"}, {"index.md", "overview.md"},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the snapshots' file names are %q, want %q", got, want)
	}
	if got := filePathRows[string](t, ctx, database, `select files->>'overview.md' from architecture_snapshots order by id`); got[0] == "private prose" || got[1] != "public prose" {
		t.Errorf("the texts of overview.md are %q, want the private one replaced and the public one kept", got)
	}
	if got, want := filePathRows[map[string]string](t, ctx, database, `select workflows from ci_check_maps order by id`), []map[string]string{
		{"audit": ".github/workflows/p000001", "ci": ".github/workflows/ci.yaml"}, {"ci": ".github/workflows/ci.yaml"},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the checks' workflow files are %q, want %q", got, want)
	}
	if got := filePathRows[string](t, ctx, database, `select entries::text from ci_check_maps order by id`); got[0] != `{"compile": ["audit"]}` {
		t.Errorf("the private map's check names are %s, want them kept", got[0])
	}
	if got, want := filePathRows[string](t, ctx, database, `select title from merge_window_verdicts order by check_run_id`), []string{
		"Not judged: the owners of p000006/p000004.go in #1",
		"Not judged: the owners of web/wombat.go in #2",
		"Could not judge, holds nothing: the owners of lib/p000002.go in #3",
	}; !slices.Equal(got, want) {
		t.Errorf("the verdicts' titles are %q, want %q", got, want)
	}
	missing := map[string]string{}
	for _, since := range filePathRows[map[string]string](t, ctx, database, `select missing_facts->'since' from merge_window_passes`) {
		maps.Copy(missing, since)
	}
	if want := map[string]string{
		"the owners of p000006/p000004.go in #1":                            "2026-12-01T11:51:00Z",
		"the merge queue of " + copyRepositoryImage(7, "ledger-org/app", 0): "2026-12-01T11:52:00Z",
		"the owners of web/wombat.go in #2":                                 "2026-12-01T11:53:00Z",
		"the owners of lib/p000002.go in #3":                                "2026-12-01T11:54:00Z",
	}; !maps.Equal(missing, want) {
		t.Errorf("the missing facts are %q, want %q", missing, want)
	}
}

// TestASnapshotOfAnUnknownFormStopsTheScrub scrubs two snapshots that hold a list. The scrub names the row
// whose list holds a path, a form that the server never writes, and none of its text. Without that row the
// scrub passes over the other one, which is empty as dispatch-seed writes it.
func TestASnapshotOfAnUnknownFormStopsTheScrub(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeFilePathProjects(t, ctx, database)
	writeFilePathRows(t, ctx, database, `insert into architecture_snapshots (id, project_key, commit, files) values
		(901, 'FPRIV', 'c1', '[]'), (902, 'FPRIV', 'c2', '["ledger.md"]')`)
	_, _, err := scrubPrivateData(ctx, database, nil, 7, nil)
	if err == nil || !strings.Contains(err.Error(), "architecture_snapshots.files of row 902 holds a JSON array") || strings.Contains(err.Error(), "ledger") {
		t.Fatalf("the scrub of a list of paths ended with %v, want its column, row and form and no text", err)
	}
	writeFilePathRows(t, ctx, database, `delete from architecture_snapshots where id = 902`)
	if _, _, err := scrubPrivateData(ctx, database, nil, 7, nil); err != nil {
		t.Fatalf("scrub the empty list: %v", err)
	}
	if got := filePathRows[string](t, ctx, database, `select files::text from architecture_snapshots`); !slices.Equal(got, []string{"[]"}) {
		t.Errorf("the snapshots hold %q, want the empty list alone", got)
	}
}

// TestAFilePathWithNoReplacementStopsTheCopyBeforeItsFirstWrite holds every two-character name
// that the public pattern matches in a public pull request, so the private one's file has no
// replacement with its owners: the copy names the table, and the file and the repository by the hashes
// that find them there, and the private project's texts are as they were.
func TestAFilePathWithNoReplacementStopsTheCopyBeforeItsFirstWrite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeFilePathProjects(t, ctx, database)
	var public []string
	for _, c := range "0123456789abcdefghijklmnopqrstuvwxyz" {
		public = append(public, "a"+string(c))
	}
	if _, err := database.Pool.Exec(ctx, `insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at) values
		('octo/app', 2, 'head-two', 'main', $1, '', now()), ('octo/app', 3, 'wombat', 'main', '{a~}', '', now())`, public); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at)
		values ('octo/app', 'base', 'CODEOWNERS', 'a? two@example.com', '', now())`); err != nil {
		t.Fatal(err)
	}
	_, _, err := scrubPrivateData(ctx, database, nil, 7, nil)
	if err == nil {
		t.Fatal("the copy replaced a file path that has no replacement with its owners")
	}
	if message := err.Error(); !strings.Contains(message, "pull_request_window_files: the file path "+rowTextHash("a~")+" of "+rowTextHash("octo/app")) ||
		strings.Contains(message, "octo/app") || strings.Contains(message, "a~") || strings.Contains(message, "a?") {
		t.Errorf("the refusal reads %q, want the table and the hashes of the file and the repository, and no name, path or pattern", message)
	}
	if got := filePathRows[string](t, ctx, database, `select title from issues where key = 'FPRIV-1'`); !slices.Equal(got, []string{"Private"}) {
		t.Errorf("after the refusal FPRIV-1's title is %q, want it unwritten", got)
	}
}

// TestAFileKeepsItsOwnersWhereItsOrderCannotStay replaces aa, which no name between its public
// neighbours can stand for under the pattern a?: the file keeps its owner and sorts first in the
// copy, so the title names it where production's named the public file.
func TestAFileKeepsItsOwnersWhereItsOrderCannotStay(t *testing.T) {
	t.Parallel()
	const content = "a? two@example.com\n"
	pull := &copyPathPull{repo: "octo/app", number: 7, files: []string{"a`", "aa"}}
	plan, err := planCopyPaths(copyPathInput{
		held: []copyPathHeld{
			{path: "a`", table: "pull_request_window_files", owner: "octo/app"},
			{path: "ab", table: "pull_request_window_files", owner: "octo/app"},
			{path: "a`", table: "pull_request_window_files", owner: "octo/app", private: true},
			{path: "aa", table: "pull_request_window_files", owner: "octo/app", private: true},
		},
		owners: map[string]copyPathOwners{"octo/app": {content: content}},
		names:  sameName,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := plan.files(pull), []string{"a0", "a`"}; !slices.Equal(got, want) {
		t.Fatalf("the copied files are %q, want %q", got, want)
	}
	if plan.content["octo/app"] != content {
		t.Errorf("the public code owners file is %q, want %q", plan.content["octo/app"], content)
	}
	if got := mergewindow.ParseCodeOwners(content).Owners("a0"); !slices.Equal(got, []string{"two@example.com"}) {
		t.Errorf("the owners of the copied file are %q, want two@example.com", got)
	}
	title, ok := readCopyTitleLabel("octo/app", "", "Not judged: the owners of a` in #7", []*copyPathPull{pull})
	if got, want := plan.label(title), "Not judged: the owners of a0 in #7"; !ok || got != want {
		t.Errorf("the copied title is %q, want %q", got, want)
	}
}

// TestAPublicCodeOwnersKeepsEachPrivateFilesOwners replaces private files that a public CODEOWNERS
// owns by an anchored pattern, by one that matches at any depth, by a later line that takes a file
// from an earlier one, and by a line of no owner. A name that a pattern shows stays; where every
// other name of a path is public, its nearest other folder is replaced, or one is added.
func TestAPublicCodeOwnersKeepsEachPrivateFilesOwners(t *testing.T) {
	t.Parallel()
	const content = "docs/ docs@example.com\n/docs/*.md @writers\n**/AGENTS.md @agents\n/tools/ # nobody\n"
	in := copyPathInput{owners: map[string]copyPathOwners{"octo/app": {content: content}}, names: sameName}
	for _, path := range []string{"docs/shown.txt", "pkg/shown.go", "tools/run.sh"} {
		in.held = append(in.held, copyPathHeld{path: path, table: "pull_request_window_files", owner: "octo/app"})
	}
	files := []struct {
		path, image string
		owners      []string
	}{
		{"docs/plan.md", "docs/p000003.md", []string{"@writers"}},
		{"docs/plan.txt", "docs/p000004", []string{"docs@example.com"}},
		{"x/docs/plan.md", "p000005/docs/p000003.md", []string{"docs@example.com"}},
		{"pkg/AGENTS.md", "p000002/AGENTS.md", []string{"@agents"}},
		{"docs/AGENTS.md", "docs/p000006/AGENTS.md", []string{"@agents"}},
		{"tools/key.go", "tools/p000001", nil},
	}
	for _, file := range files {
		in.held = append(in.held, copyPathHeld{path: file.path, table: "pull_request_window_files", owner: "octo/app", private: true})
	}
	plan, err := planCopyPaths(in)
	if err != nil {
		t.Fatal(err)
	}
	if plan.content["octo/app"] != content {
		t.Errorf("the public code owners file is %q, want %q", plan.content["octo/app"], content)
	}
	owners := mergewindow.ParseCodeOwners(content)
	for _, file := range files {
		if got := plan.path(file.path); got != file.image {
			t.Errorf("%s is copied as %s, want %s", file.path, got, file.image)
		}
		if before, after := owners.Owners(file.path), owners.Owners(file.image); !slices.Equal(before, file.owners) || !slices.Equal(after, file.owners) {
			t.Errorf("the owners of %s are %q and of its replacement %q, want %q for both", file.path, before, after, file.owners)
		}
	}
	for _, path := range []string{"docs/shown.txt", "pkg/shown.go", "tools/run.sh"} {
		if got := plan.path(path); got != path {
			t.Errorf("the public file %s is copied as %s", path, got)
		}
	}
}

// TestAPrivateCodeOwnersIsWrittenAgainForTheCopiedFiles holds a private repository's CODEOWNERS
// whose patterns have a wildcard inside a name, a later line that takes a file from an earlier one
// and a line of no owner. The copy's file names no pattern of it: it holds a line for each folder
// whose most common owners are not those of the folder above it, and for each file whose owners are
// not its folder's. A public path of brackets and spaces is among the files.
func TestAPrivateCodeOwnersIsWrittenAgainForTheCopiedFiles(t *testing.T) {
	t.Parallel()
	const content = "* all@example.com\nsecret*/ @first # the vault\n/secret*/last.go @last\n/secret*/free.go\n"
	in := copyPathInput{
		held:   []copyPathHeld{{path: "app/[id] page.tsx", table: "pull_request_window_files", owner: "octo/app"}},
		owners: map[string]copyPathOwners{"ledger-org/app": {content: content, private: true}},
		names:  sameName,
	}
	files := []struct {
		path, image string
		owners      []string
	}{
		{"app/[id] page.tsx", "app/[id] page.tsx", []string{"all@example.com"}},
		{"notes/x.md", "p000005/p000008", []string{"all@example.com"}},
		{"notes/y.md", "p000005/p000009", []string{"all@example.com"}},
		{"secret-a/first.go", "p000006/p000001", []string{"@first"}},
		{"secret-a/free.go", "p000006/p000002", nil},
		{"secret-b/last.go", "p000007/p000003", []string{"@last"}},
		{"secret-b/more.go", "p000007/p000004", []string{"@first"}},
	}
	for _, file := range files {
		in.held = append(in.held, copyPathHeld{path: file.path, table: "pull_request_window_files", owner: "ledger-org/app", private: true})
	}
	plan, err := planCopyPaths(in)
	if err != nil {
		t.Fatal(err)
	}
	const want = "* all@example.com\n/p000006/\n/p000006/p000001 @first\n/p000007/ @first\n/p000007/p000003 @last\n"
	if got := plan.content["ledger-org/app"]; got != want {
		t.Fatalf("the copied code owners file is %q, want %q", got, want)
	}
	before, after := mergewindow.ParseCodeOwners(content), mergewindow.ParseCodeOwners(want)
	for _, file := range files {
		if got := plan.path(file.path); got != file.image {
			t.Errorf("%s is copied as %s, want %s", file.path, got, file.image)
		}
		if was, is := before.Owners(file.path), after.Owners(file.image); !slices.Equal(was, file.owners) || !slices.Equal(is, file.owners) {
			t.Errorf("the owners of %s are %q and of its replacement %q, want %q for both", file.path, was, is, file.owners)
		}
	}
	if got, want := copyOwnersPattern("app/[id] page#*.tsx"), `/app/?id??page\#\*.tsx`; got != want {
		t.Errorf("the pattern of a path of brackets, a space, a hash and a star is %s, want %s", got, want)
	}
}

// TestAPatternThatCutsAPrivateNameStopsTheCopy gives a public pattern that a private project's key
// matches only by its first letters: the copy renames the key in the file's name, which the pattern
// then matches no more, so it refuses the repository.
func TestAPatternThatCutsAPrivateNameStopsTheCopy(t *testing.T) {
	t.Parallel()
	in := copyPathInput{
		held:   []copyPathHeld{{path: "docs/FPRIV-1.md", table: "pull_request_window_files", owner: "octo/app"}},
		owners: map[string]copyPathOwners{"octo/app": {content: "/docs/FPRIV* @whole\n"}},
		names:  func(name string) string { return strings.ReplaceAll(name, "FPRIV", "QUOLL") },
	}
	if _, err := planCopyPaths(in); err != nil {
		t.Errorf("a pattern that holds the whole key is refused: %v", err)
	}
	in.owners["octo/app"] = copyPathOwners{content: "/docs/FP* @cut\n"}
	_, err := planCopyPaths(in)
	if err == nil {
		t.Fatal("the copy keeps a pattern that matches the file by a part of a private key")
	}
	if message := err.Error(); !strings.Contains(message, "merge_window_code_owners: the file path "+rowTextHash("docs/FPRIV-1.md")+" of "+rowTextHash("octo/app")) ||
		strings.Contains(message, "octo/app") || strings.Contains(message, "FP") {
		t.Errorf("the refusal reads %q, want the table and the hashes of the file and the repository alone", message)
	}
}

// TestAClippedTitleNamesTheCopiedFile finds the file of a title that the server cut inside the
// path, by the pull request at its head, and names the copied file whole; a cut title whose pull
// request holds no such file any more is read as a private path of its own.
func TestAClippedTitleNamesTheCopiedFile(t *testing.T) {
	t.Parallel()
	path := "secret/" + strings.Repeat("a", 300)
	title := "Not judged: the owners of " + path[:229]
	pull := &copyPathPull{repo: "ledger-org/app", head: "head-one", number: 1, files: []string{path}}
	label, ok := readCopyTitleLabel("ledger-org/app", "head-one", title, []*copyPathPull{pull})
	if !ok || label.pull != pull || label.path != path {
		t.Fatalf("the clipped title is read as the path %q of %v", label.path, label.pull)
	}
	plan, err := planCopyPaths(copyPathInput{
		held:   []copyPathHeld{{path: path, table: "pull_request_window_files", owner: "ledger-org/app", private: true}},
		owners: map[string]copyPathOwners{"ledger-org/app": {content: "* all@example.com\n", private: true}},
		names:  sameName,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := plan.label(label), "Not judged: the owners of p000002/p000001 in #1"; got != want {
		t.Errorf("the copied title is %q, want %q", got, want)
	}
	if label, ok = readCopyTitleLabel("ledger-org/app", "head-two", title, []*copyPathPull{pull}); !ok || label.pull != nil || label.path != path[:229] {
		t.Errorf("a clipped title of another head is read as the path %q of %v, want the cut path of no pull request", label.path, label.pull)
	}
}

// TestTheCopyMovesTheTimesOfMissingFacts moves the times inside missing_facts by the shift that
// moves the table's time columns, and leaves a row that holds none.
func TestTheCopyMovesTheTimesOfMissingFacts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, stmt := range []string{
		copyProgressDDL,
		`insert into merge_window_passes (repo, missing_facts) values
			('octo/app', '{"judged_at":"2026-12-01T12:00:00Z","since":{"the queue of #1":"2026-12-01T11:50:00Z"}}'), ('octo/none', null)`,
	} {
		if _, err := database.Pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	meta, err := loadCopyTableMeta(ctx, database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	mp := &copyMultiplier{db: database, progress: copyProgress{pool: database.Pool, copyID: "paths"}, rec: &copyRecord{Multiple: 1, TimeShiftSeconds: 3600}, meta: meta}
	if err := mp.maps(ctx, nil); err != nil {
		t.Fatalf("make the copy's functions: %v", err)
	}
	if _, err := mp.shiftTable(ctx, "merge_window_passes"); err != nil {
		t.Fatalf("shift merge_window_passes: %v", err)
	}
	var facts copyMissingFacts
	if err := database.Pool.QueryRow(ctx, `select missing_facts from merge_window_passes where repo = 'octo/app'`).Scan(&facts); err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 12, 1, 13, 0, 0, 0, time.UTC); !facts.JudgedAt.Equal(want) {
		t.Errorf("judged_at is %s, want %s", facts.JudgedAt, want)
	}
	if want := time.Date(2026, 12, 1, 12, 50, 0, 0, time.UTC); len(facts.Since) != 1 || !facts.Since["the queue of #1"].Equal(want) {
		t.Errorf("the queue of #1 is missing since %v, want %s", facts.Since, want)
	}
	if got := filePathRows[bool](t, ctx, database, `select missing_facts is null from merge_window_passes where repo = 'octo/none'`); !slices.Equal(got, []bool{true}) {
		t.Errorf("the row that holds no missing facts is null: %v, want it left", got)
	}
}

// TestAPrivatePullRequestIsPrivateUnderAnySpellingOfItsRepository holds a private issue's pull
// request whose head spells its repository as GitHub does, and whose files and verdict spell it in the
// merge window's lower case. The server joins the two without case, so the copy does too.
func TestAPrivatePullRequestIsPrivateUnderAnySpellingOfItsRepository(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeFilePathProjects(t, ctx, database)
	writeFilePathRows(t, ctx, database,
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values
			('Acme/Widgets', 3, 'head-acme', 'open', 'FPRIV-1'), ('Acme/Widgets', 4, 'head-acme-two', 'open', 'FPUB-1')`,
		`insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at) values
			('acme/widgets', 3, 'head-acme', 'main', '{lib/vault.go}', '', now())`,
		`insert into merge_window_verdicts (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at) values
			('acme/widgets', 'head-acme', 1, 'failure', 'Not judged: the owners of lib/vault.go in #3', 's1', now())`)
	if _, _, err := scrubPrivateData(ctx, database, nil, 7, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	if got, want := filePathRows[[]string](t, ctx, database, `select files from pull_request_window_files`), [][]string{{"p000001/p000002"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the changed files are %q, want %q", got, want)
	}
	if got, want := filePathRows[string](t, ctx, database, `select title from merge_window_verdicts`), []string{"Not judged: the owners of p000001/p000002 in #3"}; !slices.Equal(got, want) {
		t.Errorf("the verdict's title is %q, want %q", got, want)
	}
}

// TestAnAuthorOnlyIssuesPullRequestIsPrivate holds two pull requests of a public project's
// author-only issue, one linked by its head and one by the delivery timeline. The copy replaces
// their paths and their texts, and keeps those of a public issue's pull request.
func TestAnAuthorOnlyIssuesPullRequestIsPrivate(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeFilePathProjects(t, ctx, database)
	writeFilePathRows(t, ctx, database,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values
			('FPUB-9', 'FPUB', 9, 'Author only', 'todo', '{"kind":"user","id":"alice"}', 'b')`,
		`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key) values
			('issue', 'FPUB-9', 'issue', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0, 'FPUB')
			on conflict (kind, id) do update set visibility = excluded.visibility`,
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values
			('octo/app', 9, 'head-nine', 'open', 'FPUB-9'), ('octo/app', 10, 'head-ten', 'open', null)`,
		`insert into delivery_pull_requests (repo, number, title, url, author, issue_key) values
			('octo/app', 10, 'pull', 'https://github.com/octo/app/pull/10', 'alice', 'FPUB-9')`,
		`insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at) values
			('octo/app', 2, 'head-two', 'main', '{lib/shown.go}', '', now()),
			('octo/app', 9, 'head-nine', 'main', '{lib/vault.go}', '', now()),
			('octo/app', 10, 'head-ten', 'main', '{lib/vault_two.go}', '', now())`,
		`insert into pull_request_texts (repo, number, head_sha, head_ref, head_repo, base_ref, title, body) values
			('octo/app', 2, 'head-two', 'shown', 'octo/app', 'main', 'Public title', 'Public body'),
			('octo/app', 9, 'head-nine', 'hidden', 'octo/app', 'main', 'Quokka title', 'Quokka body'),
			('octo/app', 10, 'head-ten', 'hidden', 'octo/app', 'main', 'Quokka title', 'Quokka body')`)
	if _, _, err := scrubPrivateData(ctx, database, nil, 7, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	if got, want := filePathRows[[]string](t, ctx, database, `select files from pull_request_window_files order by number`), [][]string{
		{"lib/shown.go"}, {"lib/p000001"}, {"lib/p000002"},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the changed files are %q, want %q", got, want)
	}
	texts := filePathRows[string](t, ctx, database, `select title || ' / ' || body from pull_request_texts order by number`)
	if len(texts) != 3 || texts[0] != "Public title / Public body" {
		t.Fatalf("the pull requests' texts are %q, want the public one kept first", texts)
	}
	for _, text := range texts[1:] {
		if strings.Contains(text, "Quokka") {
			t.Errorf("the author-only issue's pull request keeps the text %q", text)
		}
	}
}

// TestAScrubThatStopsAfterThePathsKeepsTheirNames stops the scrub at its first write of an issue's
// title, after the paths are committed, and runs it again: the copy holds the first run's names,
// and gives no replaced path a second replacement.
func TestAScrubThatStopsAfterThePathsKeepsTheirNames(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeFilePathProjects(t, ctx, database)
	writeFilePathRows(t, ctx, database,
		`insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at) values
			('ledger-org/app', 1, 'head-one', 'main', '{secret/plan.go,secret/plan_test.go}', '', now())`,
		`insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at) values
			('ledger-org/app', 'base', 'CODEOWNERS', E'* all@example.com\n*_test.go @testers\n', '', now())`,
		`create function stop_after_paths() returns trigger language plpgsql as $$ begin raise exception 'stop after the paths'; end $$`,
		`create trigger stop_after_paths before update of title on issues for each row execute function stop_after_paths()`)
	checkpoint := &copyScrubCheckpoint{progress: copyProgress{pool: database.Pool, copyID: "paths"}, record: &copyRecord{}}
	if err := checkpoint.progress.ensure(ctx); err != nil {
		t.Fatal(err)
	}
	held := func(when string) {
		t.Helper()
		if got, want := filePathRows[[]string](t, ctx, database, `select files from pull_request_window_files`), [][]string{{"p000003/p000001", "p000003/p000002"}}; !reflect.DeepEqual(got, want) {
			t.Errorf("%s the changed files are %q, want %q", when, got, want)
		}
		if got, want := filePathRows[string](t, ctx, database, `select content from merge_window_code_owners`), []string{"* @testers\n/p000003/p000001 all@example.com\n"}; !slices.Equal(got, want) {
			t.Errorf("%s the code owners file is %q, want %q", when, got, want)
		}
	}
	if _, _, err := scrubPrivateData(ctx, database, nil, 7, checkpoint); err == nil || !strings.Contains(err.Error(), "stop after the paths") {
		t.Fatalf("the scrub that the trigger stops answered %v", err)
	}
	held("after the stop")
	writeFilePathRows(t, ctx, database, `drop trigger stop_after_paths on issues`, `drop function stop_after_paths()`)
	if _, _, err := scrubPrivateData(ctx, database, nil, 7, checkpoint); err != nil {
		t.Fatalf("resume the scrub: %v", err)
	}
	held("after the resumed scrub")
}

// TestAPrivateLoginIsReplacedAsAnOwnerAndAsAReviewer holds a login that only a private row holds,
// as a review's author, as an owner in a private and in a public CODEOWNERS and as a check's name in
// both columns of a checks map. The copy gives it one name in all of them, and keeps it in a public
// path and pattern.
func TestAPrivateLoginIsReplacedAsAnOwnerAndAsAReviewer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeFilePathProjects(t, ctx, database)
	writeFilePathRows(t, ctx, database,
		`insert into pull_request_reviews (repo, number, review_id, reviewer, state, commit_sha, submitted_at) values
			('octo/app', 3, 1, 'wombat', 'APPROVED', 'wombat', now())`,
		`insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at) values
			('ledger-org/app', 1, 'head-one', 'main', '{secret/plan.go}', '', now())`,
		`insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at) values
			('ledger-org/app', 'base', 'CODEOWNERS', E'* @wombat\n', '', now()),
			('octo/app', 'base', 'CODEOWNERS', E'# wombat keeps this\n/wombat/ @wombat lib@example.com\n', '', now())`,
		`insert into ci_check_maps (repo, commit_sha, blob_sha, apps, entries, workflows) values
			('octo/app', 'c1', 'b1', '{}', '{"compile":["wombat"]}', '{"wombat":".github/workflows/wombat.yaml"}')`)
	if _, _, err := scrubPrivateData(ctx, database, nil, 7, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	login := filePathRows[string](t, ctx, database, `select reviewer from pull_request_reviews`)[0]
	if login == "wombat" {
		t.Fatal("the review keeps the private login")
	}
	if got, want := filePathRows[string](t, ctx, database, `select content from merge_window_code_owners order by repo = 'octo/app'`), []string{
		"* @" + login + "\n", "# " + login + " keeps this\n/wombat/ @" + login + " lib@example.com\n",
	}; !slices.Equal(got, want) {
		t.Errorf("the code owners files are %q, want %q", got, want)
	}
	if got, want := filePathRows[string](t, ctx, database, `select entries::text from ci_check_maps`), []string{`{"compile": ["` + login + `"]}`}; !slices.Equal(got, want) {
		t.Errorf("the map's check names are %q, want %q", got, want)
	}
	if got, want := filePathRows[map[string]string](t, ctx, database, `select workflows from ci_check_maps`), []map[string]string{{login: ".github/workflows/wombat.yaml"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("the checks' workflow files are %q, want %q", got, want)
	}
}

// TestTheDeliverySettingsNameTheCopiedWorkflowFiles holds a private deploy repository's two
// workflow files in the delivery settings, one by its path and one by its name alone, which the
// server reads as a file of .github/workflows. Both take the names that the checks map gives them.
func TestTheDeliverySettingsNameTheCopiedWorkflowFiles(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	writeFilePathProjects(t, ctx, database)
	writeFilePathRows(t, ctx, database,
		`insert into delivery_settings (deploy_repo, deploy_workflow_path, pr_checks_workflow_path, production_job_names, updated_by) values
			('ledger-org/app', '.github/workflows/vault-deploy.yaml', 'vault-checks.yaml', '{deploy}', '{"kind":"user","id":"alice"}')`,
		`insert into ci_check_maps (repo, commit_sha, blob_sha, apps, entries, workflows) values
			('ledger-org/app', 'c1', 'b1', '{}', '{}', '{"checks":".github/workflows/vault-checks.yaml","deploy":".github/workflows/vault-deploy.yaml"}'),
			('octo/app', 'c1', 'b1', '{}', '{}', '{"ci":".github/workflows/ci.yaml"}')`)
	if _, _, err := scrubPrivateData(ctx, database, nil, 7, nil); err != nil {
		t.Fatalf("scrubPrivateData: %v", err)
	}
	if got, want := filePathRows[map[string]string](t, ctx, database, `select workflows from ci_check_maps order by id`)[0], map[string]string{
		"checks": ".github/workflows/p000001", "deploy": ".github/workflows/p000002",
	}; !maps.Equal(got, want) {
		t.Errorf("the checks' workflow files are %q, want %q", got, want)
	}
	if got, want := filePathRows[[]string](t, ctx, database, `select array[deploy_workflow_path, pr_checks_workflow_path] from delivery_settings`), [][]string{
		{".github/workflows/p000002", ".github/workflows/p000001"},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the settings' workflow files are %q, want %q", got, want)
	}
}

// TestTheCopyJudgesOwnersByTheKeysItWrites gives a public CODEOWNERS a pattern that shows a part of
// a private project's key and one that shows the first made-up key drawn for it. The copy may not
// write a key that a row holds, so it draws another, which neither pattern matches, and refuses.
func TestTheCopyJudgesOwnersByTheKeysItWrites(t *testing.T) {
	t.Parallel()
	first, err := (&copyPrivateIDs{seed: 7, taken: map[string]bool{}}).projectKeyImage("FPRIV")
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	ctx := context.Background()
	writeFilePathProjects(t, ctx, database)
	writeFilePathRows(t, ctx, database,
		`insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at) values
			('octo/app', 2, 'head-two', 'main', '{docs/FPRIV-1.md}', '', now())`,
		`insert into merge_window_code_owners (repo, base_sha, path, content, unread, read_at) values
			('octo/app', 'base', 'CODEOWNERS', E'/docs/FPRI* @cut\n/docs/`+first+`* @cut\n', '', now())`)
	_, _, err = scrubPrivateData(ctx, database, nil, 7, nil)
	if err == nil {
		t.Fatal("the copy wrote a key that no pattern matches, and left docs/FPRIV-1.md without its owner")
	}
	if message := err.Error(); !strings.Contains(message, "merge_window_code_owners: the file path "+rowTextHash("docs/FPRIV-1.md")+" of "+rowTextHash("octo/app")) ||
		strings.Contains(message, "octo/app") || strings.Contains(message, "FPRI") {
		t.Errorf("the refusal reads %q, want the table and the hashes of the file and the repository alone", message)
	}
}

// TestAPrivateRootFileGetsAFolderWhereAPatternHoldsItsName holds a private file at the root whose
// name is a word of a public pattern for another file, so nothing public tells that the root holds it.
func TestAPrivateRootFileGetsAFolderWhereAPatternHoldsItsName(t *testing.T) {
	t.Parallel()
	plan, err := planCopyPaths(copyPathInput{
		held:   []copyPathHeld{{path: "Makefile", table: "pull_request_window_files", owner: "octo/app", private: true}},
		owners: map[string]copyPathOwners{"octo/app": {content: "/tools/Makefile @build\n"}},
		names:  sameName,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := plan.path("Makefile"), "p000001/Makefile"; got != want {
		t.Errorf("the private Makefile is copied as %s, want %s", got, want)
	}
}

// TestANameThatPatternsShowTogetherIsCut holds a private name whose every letter some public
// pattern shows. The copy cuts it inside. Where only the whole name fits, it keeps the name if one
// pattern shows all of it, and otherwise refuses.
func TestANameThatPatternsShowTogetherIsCut(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ content, image string }{
		{"*vault* @a\n*_key.go @b\n", "vaultp000001_key.go"},
		{"*vault_key.go @a\n", "p000001vault_key.go"},
		{"*vault_* @a\n*_key.go* @b\n", ""},
	} {
		plan, err := planCopyPaths(copyPathInput{
			held:   []copyPathHeld{{path: "vault_key.go", table: "pull_request_window_files", owner: "octo/app", private: true}},
			owners: map[string]copyPathOwners{"octo/app": {content: c.content}},
			names:  sameName,
		})
		switch {
		case c.image == "" && err == nil:
			t.Errorf("under %q the private name is copied as %s, want a refusal", c.content, plan.path("vault_key.go"))
		case c.image == "" && (!strings.Contains(err.Error(), "pull_request_window_files: the file path "+rowTextHash("vault_key.go")+" of "+rowTextHash("octo/app")) ||
			strings.Contains(err.Error(), "octo/app") || strings.Contains(err.Error(), "vault")):
			t.Errorf("under %q the refusal reads %q, want the table and the hashes of the file and the repository alone", c.content, err)
		case c.image != "" && err != nil:
			t.Errorf("under %q: %v", c.content, err)
		case c.image != "" && plan.path("vault_key.go") != c.image:
			t.Errorf("under %q the private name is copied as %s, want %s", c.content, plan.path("vault_key.go"), c.image)
		}
	}
}

// TestACopiedListKeepsTheOrderOfItsPaths replaces two folders whose names sort one way alone and the
// other way before a slash. A pull request of which no path is replaced keeps its list and its title.
func TestACopiedListKeepsTheOrderOfItsPaths(t *testing.T) {
	t.Parallel()
	shown := &copyPathPull{repo: "octo/app", number: 8, files: []string{"b.go", "a.go"}}
	in := copyPathInput{owners: map[string]copyPathOwners{"octo/app": {content: "*.go @a\n"}}, names: sameName}
	for _, path := range shown.files {
		in.held = append(in.held, copyPathHeld{path: path, table: "pull_request_window_files", owner: "octo/app"})
	}
	for _, path := range []string{"foo-bar/x.go", "foo/x.go"} {
		in.held = append(in.held, copyPathHeld{path: path, table: "pull_request_window_files", owner: "ledger-org/app", private: true})
	}
	plan, err := planCopyPaths(in)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := []string{plan.path("foo-bar/x.go"), plan.path("foo/x.go")}, []string{"p000001/p000003.go", "p000002/p000003.go"}; !slices.Equal(got, want) {
		t.Errorf("the private files are copied in the order %q, want %q", got, want)
	}
	if got, want := plan.files(shown), []string{"b.go", "a.go"}; !slices.Equal(got, want) {
		t.Errorf("the public pull request's files are %q, want %q", got, want)
	}
	title, ok := readCopyTitleLabel("octo/app", "", "Not judged: the owners of b.go in #8", []*copyPathPull{shown})
	if got, want := plan.label(title), "Not judged: the owners of b.go in #8"; !ok || got != want {
		t.Errorf("the public title is %q, want %q", got, want)
	}
}

// TestACopiedCodeOwnersHoldsOneLineForEachException holds 40 folders of three files of one owner and
// a test of another. For a number of files, the copied CODEOWNERS holds at most one line more than
// the files that the most common owners do not have. The server's matcher, asked of the whole file,
// gives each copied file its owner.
func TestACopiedCodeOwnersHoldsOneLineForEachException(t *testing.T) {
	t.Parallel()
	in := copyPathInput{owners: map[string]copyPathOwners{"ledger-org/app": {content: "* @code\n*_test.go @tests\n", private: true}}, names: sameName}
	owners := map[string]string{}
	for folder := range 40 {
		for _, name := range []string{"a.go", "a_test.go", "b.go", "c.go"} {
			path := fmt.Sprintf("part%02d/%s", folder, name)
			owners[path] = "@code"
			if name == "a_test.go" {
				owners[path] = "@tests"
			}
			in.held = append(in.held, copyPathHeld{path: path, table: "pull_request_window_files", owner: "ledger-org/app", private: true})
		}
	}
	plan, err := planCopyPaths(in)
	if err != nil {
		t.Fatal(err)
	}
	content := plan.content["ledger-org/app"]
	if got, want := strings.Count(content, "\n"), 41; got != want {
		t.Errorf("the copied code owners file of 160 files holds %d lines, want %d", got, want)
	}
	copied := mergewindow.ParseCodeOwners(content)
	for path, owner := range owners {
		if got := copied.Owners(plan.path(path)); !slices.Equal(got, []string{owner}) {
			t.Errorf("the copied owners of %s are %q, want %s", path, got, owner)
		}
	}
}

// TestALabelNamesThePathAfterItsFirstLead reads a path that holds a label's own words.
func TestALabelNamesThePathAfterItsFirstLead(t *testing.T) {
	t.Parallel()
	label, ok := readCopyPathLabel("octo/app", "Not judged: the owners of docs/x: the owners of y.md in #4")
	if !ok || label.path != "docs/x: the owners of y.md" || label.number != 4 {
		t.Errorf("the label is read as the path %q of #%d, want the whole path of #4", label.path, label.number)
	}
}

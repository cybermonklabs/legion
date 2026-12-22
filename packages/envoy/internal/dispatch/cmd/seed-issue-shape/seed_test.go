// Package seedissueshape fills a migrated Dispatch database with issues of given shapes: each
// issue with its documents, files and pictures and every version of them, its subtree, the issues
// it blocks, its own comments, its asks in each state, its claim and its route, and the links that
// point at it from other issues' documents, comments, messages and asks, each kind in the count a
// shape gives; and the documents of projects and the files of sessions, each with its owner. A
// shape holds the counts of one real issue or document, read on a production database (the
// census of dispatch://INFRA-7290, which loadgen issue-reads-shapes turns into a shape file), so a
// measurement of the issue reads on a development database reads issues of those shapes.
//
// A shape file is a JSON list of shapes (Shape), or one shape, the form of the seed before,
// which seeds SHAPE-1 of project SHAPE with its sources under SHAPE-2, or one copy of it in each
// project ISSUE_SHAPE_PROJECTS names (SHAPEA-1 with its sources under SHAPEA-2, and so on). It
// writes the rows as SQL, a transaction for each shape, as the count's own tests do, and prints
// what it wrote as JSON.
// The seed is a test, TestSeedIssueShape, so the censuses of the writers of the store and of its
// projections, which read the module's non-test files alone, hold none of its statements to the
// server's writers.
//
// A shape may give facts beside its counts (Shape.Facts, Artifact.Facts and a read's own,
// dispatch://INFRA-7290/artifact/facts-contract-md §4): what production's reads answer of the
// issue and its artifacts beyond the counts, each actor as production stored it. The seed writes
// each (§5, facts_test.go): the issue's row and the issues above it, its links, gates, pull
// request, advances and components, its children's and its asks' tuples, the route roster its
// claim and route are judged by, and its artifacts' creators, versions, reviews and approval
// requests. A shape with no facts is seeded as it was before them.
// The seed makes the live priority union match facts.advances.answered when given, and supplies
// an answered approval ask for a review that names one only when its owner issue has no keyed shape.
//
// The SQL seed writes each version of a document a shape marks as a text target but its newest:
// the run writes that newest through the stack's API (loadgen issue-reads-writes), which stores the
// document's live state as an upload stores it, since the SQL seed writes no live state and a
// text read of a document with none answers empty text. It writes the block index of every other
// document at its newest Markdown version (indexDocuments), as the server's block-index duty
// would, so a server started over the database owes an index only for the text targets' documents,
// whose upload indexes them.
//
// Every item the seed writes to cite an issue - a comment, an issue message, an ask - names it in
// its own text, in the reference form every deployment's parser reads, once for each block that
// must cite it (citingItems). A re-index of that text with the server's grammar, which a server's
// start drains (refs.ReindexOwed), then writes back the links the seed wrote beside it, so a
// server started over a seeded database leaves the shapes as it found them
// (TestTheSeededShapeSurvivesReindex).
//
// To seed a database, name it and the shape file:
//
//	cd packages/envoy && ISSUE_SHAPE_DATABASE_URL=<url> ISSUE_SHAPE_FILE=<shapes.json> go test ./internal/dispatch/cmd/seed-issue-shape -run TestSeedIssueShape -count=1 -v
//
// The test migrates that database, seeds it and prints the report. go test runs a test in its
// package's directory, so a relative ISSUE_SHAPE_FILE is read from the module's root,
// packages/envoy, the nearest directory above the package that holds go.mod, where the command
// above starts; an absolute one is read as it is. More variables shape the run:
// ISSUE_SHAPE_PROJECTS names the projects a one-object file's shape is copied into, one copy in
// each (SHAPEA,SHAPEB,...), where the default is the one project SHAPE;
// ISSUE_SHAPE_MIGRATE_THROUGH names one migration to migrate the database through alone
// (store.Store.MigrateThrough), so a corpus can be seeded at the schema an earlier release left,
// which a later build migrates its own copy of at its start; ISSUE_SHAPE_FILE_STORE names
// the file store a served file version's bytes go to, as Dispatch's DISPATCH_FILE_STORE_BUCKET
// names its own (files.Open: gs://<bucket>, or an S3 bucket's name, which the AWS SDK's own
// variables address, AWS_ENDPOINT_URL_S3 and AWS_REGION among them), and a file whose shapes serve
// a version from the file store is refused without one; and ISSUE_SHAPE_LINKS_READ names a read of
// production's links (census-r7-jsonl@v2's lines links_by_rank and links_spread, its issue keys
// those of the shapes), which makes the seed write the copy of R7: the shapes with the filler of
// links appended (copyOfR7), and ISSUE_SHAPE_FILLER_OUT the file it writes each filler issue's
// links and arms to (fillerRecord), which loadgen issue-reads-copy-gate reads.
//
// With neither the database nor the file set, the test checks the seed instead: it seeds shapes
// of its own into a database of its own on the server DISPATCH_TEST_DATABASE_URL names
// (storetest.Open) and holds each count it reads back to what the shapes imply, through the
// tables and through Dispatch's own routes, and each rule of refusal to a shape that breaks it.
// Where DISPATCH_TEST_DATABASE_URL is unset too, the database's half is skipped with its reason, as
// storetest.Open skips every Postgres test of Dispatch.
package seedissueshape

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/pgdsn"
)

// databaseURLEnv and shapeFileEnv name the database a person seeds and the shape file it is
// seeded with; projectsEnv the projects a one-object file's shape is copied into,
// migrateThroughEnv the one migration it migrates the database through, fileStoreEnv the file
// store a served file version's bytes go to, linksReadEnv the read of production's links the copy
// of R7 is made to, and fillerOutEnv the file of the filler it writes.
const (
	databaseURLEnv    = "ISSUE_SHAPE_DATABASE_URL"
	shapeFileEnv      = "ISSUE_SHAPE_FILE"
	projectsEnv       = "ISSUE_SHAPE_PROJECTS"
	migrateThroughEnv = "ISSUE_SHAPE_MIGRATE_THROUGH"
	fileStoreEnv      = "ISSUE_SHAPE_FILE_STORE"
	linksReadEnv      = "ISSUE_SHAPE_LINKS_READ"
	fillerOutEnv      = "ISSUE_SHAPE_FILLER_OUT"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

// TestSeedIssueShape seeds the database ISSUE_SHAPE_DATABASE_URL names with the shapes
// ISSUE_SHAPE_FILE holds where both are set (seedNamedDatabase), and checks the seed where
// neither is (checkTheRefusals, checkTheCounts, checkTheCopyOfR7). One of them set alone is
// refused: a person who meant to seed a database and named half of what it takes would otherwise
// read the check's pass on a database of the test's own as their seed's.
func TestSeedIssueShape(t *testing.T) {
	databaseURL, shapeFile := os.Getenv(databaseURLEnv), os.Getenv(shapeFileEnv)
	named, shaped := strings.TrimSpace(databaseURL) != "", strings.TrimSpace(shapeFile) != ""
	switch {
	case named && shaped:
		seedNamedDatabase(t, databaseURL, shapeFile)
	case named || shaped:
		t.Fatalf("%s and %s are set together, to seed that database with those shapes, or neither, to check the seed on a database of the test's own",
			databaseURLEnv, shapeFileEnv)
	default:
		t.Run("refusals", checkTheRefusals)
		t.Run("counts", checkTheCounts)
		t.Run("answered_advances", checkAnsweredAdvances)
		t.Run("review_asks", checkReviewedAsks)
		t.Run("the copy of R7 holds the read's totals and ranks", checkTheCopyOfR7)
	}
}

// migrateThroughVersion is the migration ISSUE_SHAPE_MIGRATE_THROUGH names and whether it names
// one: the seed then migrates the database through that version alone, leaving the schema the
// release whose newest migration it is leaves, rather than through every migration this tree
// holds.
func migrateThroughVersion(value string) (int, bool, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return 0, false, nil
	}
	version, err := strconv.Atoi(trimmed)
	if err != nil || version < 1 {
		return 0, false, fmt.Errorf("%s is %q, and a migration's version is the number its file is named with, such as 20261129030553",
			migrateThroughEnv, trimmed)
	}
	return version, true, nil
}

// seedNamedDatabase refuses a database URL it cannot read or parse, without printing it, since it
// can hold a password; refuses the projects ISSUE_SHAPE_PROJECTS names and the migration
// ISSUE_SHAPE_MIGRATE_THROUGH names where they are no project keys or no version; finds the shape
// file and reads it (readShapes), refusing what readShapes refuses, and a file whose shapes serve a
// version from a file store where ISSUE_SHAPE_FILE_STORE names none, before it opens the database;
// where ISSUE_SHAPE_LINKS_READ names a read, makes the copy of R7 of the shapes (copyOfR7),
// refusing what readLinksRead and copyOfR7 refuse; then migrates the database, seeds every shape,
// reads each one back, writes the filler to ISSUE_SHAPE_FILLER_OUT where it names a file and prints
// the report, on stdout and in the test's log. A count read back that differs from the shapes fails
// the test, after the report.
func seedNamedDatabase(t *testing.T, databaseURL, shapeFile string) {
	if err := pgdsn.Refusal(databaseURLEnv, databaseURL); err != nil {
		t.Fatal(err)
	}
	if _, err := pgxpool.ParseConfig(databaseURL); err != nil {
		t.Fatal(pgdsn.ConnectError(databaseURLEnv, databaseURL, err))
	}
	projects, err := seededProjects(os.Getenv(projectsEnv), nil)
	if err != nil {
		t.Fatal(err)
	}
	version, through, err := migrateThroughVersion(os.Getenv(migrateThroughEnv))
	if err != nil {
		t.Fatal(err)
	}
	path, err := shapePath(shapeFile)
	if err != nil {
		t.Fatalf("find the shapes: %v", err)
	}
	shapes, err := readShapes(path, projects)
	if err != nil {
		t.Fatal(err)
	}
	fillerOut := strings.TrimSpace(os.Getenv(fillerOutEnv))
	if named := strings.TrimSpace(os.Getenv(linksReadEnv)); named != "" {
		readPath, err := shapePath(named)
		if err != nil {
			t.Fatalf("find the links read: %v", err)
		}
		read, err := readLinksRead(readPath)
		if err != nil {
			t.Fatal(err)
		}
		if shapes, err = copyOfR7(shapes, read); err != nil {
			t.Fatalf("make the copy of R7: %v", err)
		}
		if fillerOut != "" {
			if fillerOut, err = shapePath(fillerOut); err != nil {
				t.Fatalf("find the filler's file: %v", err)
			}
		}
	} else if fillerOut != "" {
		t.Fatalf("%s names a file of the filler, and %s names no read to make one of", fillerOutEnv, linksReadEnv)
	}
	ctx := t.Context()
	var fileStore files.Store
	if setting := strings.TrimSpace(os.Getenv(fileStoreEnv)); setting != "" {
		if fileStore, err = files.Open(ctx, setting); err != nil {
			t.Fatalf("open the file store %s names: %v", fileStoreEnv, err)
		}
	} else if served := servedObjects(shapes); served > 0 {
		t.Fatalf("the shapes serve %d file versions from the file store, and %s names none to write them to", served, fileStoreEnv)
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	defer database.Pool.Close()
	if through {
		if err := database.MigrateThrough(ctx, version); err != nil {
			t.Fatalf("migrate the database through %d: %v", version, err)
		}
	} else if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate the database: %v", err)
	}
	report, err := seed(ctx, database, fileStore, shapes)
	if err != nil {
		t.Fatal(err)
	}
	if fillerOut != "" {
		records, err := json.Marshal(fillerRecords(shapes))
		if err != nil {
			t.Fatalf("encode the filler: %v", err)
		}
		if err := os.WriteFile(fillerOut, append(records, '\n'), 0o600); err != nil {
			t.Fatalf("write the filler to %s: %v", fillerOut, err)
		}
	}
	printed, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		t.Fatalf("print the report: %v", err)
	}
	fmt.Println(string(printed))
	t.Log(string(printed))
	if len(report.Mismatches) > 0 {
		t.Fatalf("the seed reads back %d counts that differ from the shapes (the report's mismatches)", len(report.Mismatches))
	}
}

// readShapes is the shapes the file at path holds: a JSON list of shapes, or one shape, the
// one-object file of the seed before, whose issue is SHAPE-1 of project SHAPE with its other
// issues in the same project, as that seed wrote them, or with projects named one copy of it in
// each (asProjectCopies). It refuses a file it cannot read, a shape it cannot decode or that names
// a field Shape does not have, a file that holds anything after the list or the shape, a shape the
// seed cannot write (Shape.refusal), two shapes of one issue, and an artifact two shapes give one
// owner: a file of two values would otherwise seed the first and read nothing of the rest. It
// refuses projects beside a list, or beside a one-object shape that names its issue, since each
// names its issues itself.
func readShapes(path string, projects []string) ([]Shape, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the shapes: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var shapes []Shape
	if trimmed := bytes.TrimLeft(raw, " \t\r\n"); len(trimmed) > 0 && trimmed[0] == '[' {
		if err := decoder.Decode(&shapes); err != nil {
			return nil, fmt.Errorf("decode the shapes: %w", err)
		}
		if len(projects) > 0 {
			return nil, fmt.Errorf("the shape file %s is a list, which names its issues itself, and %s copies the one shape of a one-object file", path, projectsEnv)
		}
	} else {
		var shape Shape
		if err := decoder.Decode(&shape); err != nil {
			return nil, fmt.Errorf("decode the shape: %w", err)
		}
		switch {
		case len(projects) == 0:
			shapes = []Shape{asOneObjectFile(shape)}
		case shape.Key != "":
			return nil, fmt.Errorf("the shape of %s names its issue %s, and %s copies a shape that names none", path, shape.Key, projectsEnv)
		default:
			shapes = asProjectCopies(shape, projects)
		}
	}
	var rest json.RawMessage
	switch err := decoder.Decode(&rest); {
	case err == nil:
		return nil, fmt.Errorf("the shape file %s holds a second value after its shapes; a shape file holds one JSON list or object and nothing after it", path)
	case !errors.Is(err, io.EOF):
		return nil, fmt.Errorf("the shape file %s holds more than its shapes (%w); a shape file holds one JSON list or object and nothing after it", path, err)
	}
	if refusal := shapesRefusal(shapes); refusal != "" {
		return nil, fmt.Errorf("the shapes: %s", refusal)
	}
	return shapes, nil
}

// asOneObjectFile is shape as a one-object file holds it: of SHAPE-1, its other issues in
// project SHAPE, where it names no key.
func asOneObjectFile(shape Shape) Shape {
	if shape.Key == "" {
		shape.Key, shape.SourcesProject = defaultKey, defaultProject
	}
	return shape
}

// shapesRefusal is the first rule of a file of shapes that shapes break, or "": each shape's own
// (Shape.refusal), one shape of an issue, and one artifact of an owner's name.
func shapesRefusal(shapes []Shape) string {
	if len(shapes) == 0 {
		return "the file holds no shape"
	}
	keys := map[string]int{}
	artifacts := map[string]int{}
	for index, shape := range shapes {
		if refusal := shape.refusal(); refusal != "" {
			return fmt.Sprintf("shape %d (%s): %s", index+1, shapeName(shape), refusal)
		}
		if shape.Key != "" {
			if first, held := keys[shape.Key]; held {
				return fmt.Sprintf("shapes %d and %d are both of %s", first, index+1, shape.Key)
			}
			keys[shape.Key] = index + 1
		}
		for _, a := range shape.Artifacts {
			kind, owner := a.owner(ownerIssue, shape.Key)
			ref := refKey(kind, owner, a.Name)
			if first, held := artifacts[ref]; held && first != index+1 {
				return fmt.Sprintf("shapes %d and %d both give the artifact %s", first, index+1, ref)
			}
			artifacts[ref] = index + 1
		}
	}
	return ""
}

// shapePath is where the shape file name names stands: an absolute name as it is, and a relative
// one under the module's root, the nearest directory at or above the test's working directory
// that holds go.mod. go test runs the test in its package's directory, and the command that names
// the file starts at the module's root.
func shapePath(name string) (string, error) {
	if filepath.IsAbs(name) {
		return name, nil
	}
	working, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("read the working directory: %w", err)
	}
	for directory := working; ; {
		if _, err := os.Stat(filepath.Join(directory, "go.mod")); err == nil {
			return filepath.Join(directory, name), nil
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			return "", fmt.Errorf("no directory at or above %s holds go.mod, so %s, a relative name, is read from no module root", working, name)
		}
		directory = parent
	}
}

// TestASeedRefusesAShapeFileThatHoldsMoreThanTheShape holds readShapes, the read of the shape
// file a seed makes before it opens the database, to refusing a file that holds anything after
// its shapes: a file of two values, or of a value and anything after it, would otherwise seed the
// first value and read nothing of the rest. It is refused a second value after the shape, and a
// stray `]`, which a read that asked only whether another value follows (json.Decoder.More) would
// take for the file's end, in both of a file's forms. The controls are the one-object form alone,
// read as SHAPE-1 of project SHAPE as the seed before seeded it, and the list form, each ending in
// a newline as an editor or jq writes one, so each refused file differs from its control only by
// the value after it. Each is read as the shapes it was written from, so a refusal is told from a
// read that refuses every file. Two shapes of one issue, and an artifact two shapes give one owner,
// are refused too. With projects named (ISSUE_SHAPE_PROJECTS), the one-object form is read as one
// copy of its shape in each project, and a list, or a one-object shape that names its issue, is
// refused.
func TestASeedRefusesAShapeFileThatHoldsMoreThanTheShape(t *testing.T) {
	t.Parallel()
	one, err := json.Marshal(checkedShape())
	if err != nil {
		t.Fatal(err)
	}
	list, err := json.Marshal(checkedShapes())
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	// write is the path of a file of directory named name that holds content.
	write := func(name string, content []byte) string {
		t.Helper()
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	asOneObject := asOneObjectFile(checkedShape())
	for _, form := range []struct {
		name string
		file []byte
		want []Shape
	}{
		{"object", one, []Shape{asOneObject}},
		{"list", list, checkedShapes()},
	} {
		if read, err := readShapes(write(form.name+".json", slices.Concat(form.file, []byte("\n"))), nil); err != nil || !reflect.DeepEqual(read, form.want) {
			t.Fatalf("readShapes of the %s form alone = %+v, %v; want %+v and no error, so this test cannot tell a refused shape file from a read one",
				form.name, read, err, form.want)
		}
		for _, file := range []struct{ name, holds, after string }{
			{"second.json", "a second value", `{"docs": -1}`},
			{"bracket.json", "a stray ]", `]`},
		} {
			path := write(form.name+"-"+file.name, slices.Concat(form.file, []byte("\n"+file.after+"\n")))
			if read, err := readShapes(path, nil); err == nil {
				t.Errorf("readShapes of a shape file of the %s form that holds %s after its shapes = %+v and no error; want the file refused",
					form.name, file.holds, read)
			}
		}
	}
	if read, err := readShapes(write("projects.json", one), checkedProjects); err != nil ||
		!reflect.DeepEqual(read, asProjectCopies(checkedShape(), checkedProjects)) {
		t.Errorf("readShapes of the one-object form with the projects %v = %+v, %v; want a copy in each and no error",
			checkedProjects, read, err)
	}
	keyed, err := json.Marshal(asOneObject)
	if err != nil {
		t.Fatal(err)
	}
	for _, refused := range []struct {
		holds string
		file  []byte
	}{
		{"a list", list},
		{"a one-object shape that names its issue", keyed},
	} {
		if read, err := readShapes(write("projects-refused.json", refused.file), checkedProjects); err == nil {
			t.Errorf("readShapes of %s with the projects %v = %+v and no error; want it refused", refused.holds, checkedProjects, read)
		}
	}
	twice := checkedShapes()
	twice = append(twice, twice[0])
	sameArtifact := checkedShapes()
	sameArtifact[2].Artifacts = append(sameArtifact[2].Artifacts, sameArtifact[1].Artifacts[0])
	for _, refused := range []struct {
		holds  string
		shapes []Shape
	}{
		{"two shapes of one issue", twice},
		{"an artifact two shapes give one owner", sameArtifact},
	} {
		file, err := json.Marshal(refused.shapes)
		if err != nil {
			t.Fatal(err)
		}
		if read, err := readShapes(write("refused.json", file), nil); err == nil {
			t.Errorf("readShapes of a file of %s = %+v and no error; want it refused", refused.holds, read)
		}
	}
}

// servedObjects counts the shapes' served file versions whose bytes are in the file store.
func servedObjects(shapes []Shape) int {
	count := 0
	for _, shape := range shapes {
		for _, a := range shape.Artifacts {
			for _, r := range a.Reads {
				if r.Served && r.Representation == representationBytes && r.Source == sourceObject {
					count++
				}
			}
		}
	}
	return count
}

// Report is what the seed wrote and read back: how many shapes, issues, artifacts, versions and
// served objects, and the filler's issues and links, how long it took, each count read back of the
// issues of a file of at most reportedIssues issue shapes, and every count read back that differs
// from the shapes.
type Report struct {
	Shapes       int           `json:"shapes"`
	Written      written       `json:"written"`
	Seconds      float64       `json:"seconds"`
	IndexSeconds float64       `json:"index_seconds,omitempty"`
	Issues       []IssueCounts `json:"issues,omitempty"`
	Mismatches   []string      `json:"mismatches"`
}

// reportedIssues is the most issue shapes whose every count the report prints.
const reportedIssues = 10

// queryer is the read surface of a pool and of a transaction.
type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// seed writes shapes into database, which is migrated, and reads each issue and artifact back.
func seed(ctx context.Context, database *store.Store, fileStore files.Store, shapes []Shape) (Report, error) {
	return seedCiting(ctx, database, fileStore, shapes, citingItems)
}

// seedCiting is seed with cites, what each item that cites an issue holds, which the control of
// TestTheSeededShapeSurvivesReindex replaces with text a re-index reads no link from.
func seedCiting(ctx context.Context, database *store.Store, fileStore files.Store, shapes []Shape, cites citing) (Report, error) {
	seeder := newSeeder(database, fileStore)
	seeder.cites = cites
	return seeder.report(ctx, shapes, time.Now())
}

// report writes shapes and reads each issue and artifact back: each issue shape's every count
// (issueReadBacks), and the filler's in one statement (fillerMismatches). started is when the run
// started, which the report's time counts from.
func (s *seeder) report(ctx context.Context, shapes []Shape, started time.Time) (Report, error) {
	if err := s.seed(ctx, shapes); err != nil {
		return Report{}, err
	}
	database := s.database
	report := Report{Shapes: len(shapes), Written: s.written, IndexSeconds: s.indexTime.Seconds(), Mismatches: []string{}}
	owned := newOwnedCounts(shapes)
	issueShapes := 0
	for _, shape := range shapes {
		if shape.Key != "" && !shape.filler {
			issueShapes++
		}
	}
	for _, shape := range shapes {
		if shape.Key == "" || shape.filler {
			continue
		}
		counts, err := readIssueCounts(ctx, database.Pool, shape.Key)
		if err != nil {
			return Report{}, err
		}
		report.Mismatches = append(report.Mismatches, countMismatches(shape.Key, counts, wantCounts(shape, owned))...)
		if issueShapes <= reportedIssues {
			report.Issues = append(report.Issues, IssueCounts{Issue: shape.Key, Counts: counts})
		}
	}
	filler, err := fillerMismatches(ctx, database.Pool, shapes)
	if err != nil {
		return Report{}, err
	}
	report.Mismatches = append(report.Mismatches, filler...)
	artifacts, err := artifactMismatches(ctx, database.Pool, shapes)
	if err != nil {
		return Report{}, err
	}
	report.Mismatches = append(report.Mismatches, artifacts...)
	report.Seconds = time.Since(started).Seconds()
	return report, nil
}

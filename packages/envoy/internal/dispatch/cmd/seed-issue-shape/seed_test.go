// Package seedissueshape fills a migrated Dispatch database with issues of a given shape: for
// each project it seeds, one issue with its documents and files with their versions, its
// children, an issue it blocks, its open asks, and the links that point at it from other issues'
// documents, comments, messages and asks, each kind in the count a shape file gives. A shape file
// holds the counts of one real issue, read on a production database, so a measurement of the
// issue read on a development database reads an issue of that shape: the backlink count's arms
// each read the rows they read there.
//
// It writes the rows as SQL, in one transaction for each project, as the count's own tests do,
// and prints what it wrote as JSON, one report for each project. The issue of project SHAPE is
// SHAPE-1, and the sources that cite it hang under SHAPE-2. The seed is a test,
// TestSeedIssueShape, so the censuses of the writers of the store and of its projections, which
// read the module's non-test files alone, hold none of its statements to the server's writers.
//
// Every item the seed writes to cite the issue - a comment, an issue message, an ask - names it
// in its own text, in the reference form every deployment's parser reads, once for each block
// that must cite it (citingItems). A re-index of that text with the server's grammar, which a
// server's start drains (refs.ReindexOwed), then writes back the links the seed wrote beside it,
// so a server started over a seeded database leaves the shape as it found it
// (TestTheSeededShapeSurvivesReindex).
//
// To seed a database, name it and the shape file:
//
//	cd packages/envoy && ISSUE_SHAPE_DATABASE_URL=<url> ISSUE_SHAPE_FILE=<shape.json> go test ./internal/dispatch/cmd/seed-issue-shape -run TestSeedIssueShape -count=1 -v
//
// The test migrates that database, seeds it and prints the report. go test runs a test in its
// package's directory, so a relative ISSUE_SHAPE_FILE is read from the module's root,
// packages/envoy, the nearest directory above the package that holds go.mod, where the command
// above starts; an absolute one is read as it is. Two more variables shape the run:
// ISSUE_SHAPE_PROJECTS names the projects to seed, one copy of the shape in each
// (SHAPEA,SHAPEB,...), where the default is the one project SHAPE; and
// ISSUE_SHAPE_MIGRATE_THROUGH names one migration to migrate the database through alone
// (store.Store.MigrateThrough), so a corpus can be seeded at the schema an earlier release left,
// which a later build migrates its own copy of at its start.
//
// With neither the database nor the file set, the test checks the seed instead: it seeds a small
// shape of its own (checkedShape) into a database of its own on the server
// DISPATCH_TEST_DATABASE_URL names (storetest.Open), one copy for each of two projects, and holds
// each count it reads back to what that shape implies, and each rule of refusal to a shape that
// breaks it. Where DISPATCH_TEST_DATABASE_URL is unset too, the database's half is skipped with
// its reason, as storetest.Open skips every Postgres test of Dispatch.
package seedissueshape

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/pgdsn"
)

// databaseURLEnv and shapeFileEnv name the database a person seeds and the shape file it is
// seeded with; projectsEnv names the projects the seed writes a copy of the shape into, and
// migrateThroughEnv the one migration it migrates the database through.
const (
	databaseURLEnv    = "ISSUE_SHAPE_DATABASE_URL"
	shapeFileEnv      = "ISSUE_SHAPE_FILE"
	projectsEnv       = "ISSUE_SHAPE_PROJECTS"
	migrateThroughEnv = "ISSUE_SHAPE_MIGRATE_THROUGH"
)

// defaultProject is the project a seed of a named database writes where ISSUE_SHAPE_PROJECTS
// names none, so a run that names no project seeds what it always did.
const defaultProject = "SHAPE"

// checkedProjects are the projects the check seeds, one copy of the small shape each: two of
// them, so a statement that writes a project's key rather than binding it, and a read-back that
// reads another copy's rows, fail here. The shape is small, so the second copy costs CI's leg a
// moment.
var checkedProjects = []string{"SHAPEA", "SHAPEB"}

// projectKeyPattern is a project key as Dispatch writes one (contracts.ProjectKeyPattern):
// projects.key's own check in migration 0001_init.
var projectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)

// seededProjects is the projects a seed writes a copy of the shape into, one transaction and one
// read-back each: those ISSUE_SHAPE_PROJECTS names, or fallback where it names none. A project
// the database would refuse is refused here, before anything is written, and so is a project
// named twice, whose second copy would write the first copy's issues again.
func seededProjects(value string, fallback []string) ([]string, error) {
	if strings.TrimSpace(value) == "" {
		return fallback, nil
	}
	projects := []string{}
	for _, named := range strings.Split(value, ",") {
		project := strings.TrimSpace(named)
		if !projectKeyPattern.MatchString(project) {
			return nil, fmt.Errorf("%s names the project %q, which is no project key (%s)",
				projectsEnv, project, projectKeyPattern)
		}
		if slices.Contains(projects, project) {
			return nil, fmt.Errorf("%s names the project %s twice, and each project holds one copy of the shape",
				projectsEnv, project)
		}
		projects = append(projects, project)
	}
	return projects, nil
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

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// TestSeedIssueShape seeds the database ISSUE_SHAPE_DATABASE_URL names with the shape
// ISSUE_SHAPE_FILE holds where both are set (seedNamedDatabase), and checks the seed where
// neither is (checkTheRefusals, checkTheCounts). One of them set alone is refused: a person who
// meant to seed a database and named half of what it takes would otherwise read the check's pass
// on a database of the test's own as their seed's.
func TestSeedIssueShape(t *testing.T) {
	databaseURL, shapeFile := os.Getenv(databaseURLEnv), os.Getenv(shapeFileEnv)
	named, shaped := strings.TrimSpace(databaseURL) != "", strings.TrimSpace(shapeFile) != ""
	switch {
	case named && shaped:
		seedNamedDatabase(t, databaseURL, shapeFile)
	case named || shaped:
		t.Fatalf("%s and %s are set together, to seed that database with that shape, or neither, to check the seed on a database of the test's own",
			databaseURLEnv, shapeFileEnv)
	default:
		t.Run("refusals", checkTheRefusals)
		t.Run("counts", checkTheCounts)
	}
}

// seedNamedDatabase refuses a database URL it cannot read or parse, without printing it, since it
// can hold a password; refuses the projects and the migration the other variables name; finds the
// shape file and reads it (readShape), refusing what readShape refuses before it opens the
// database; then migrates the database, seeds a copy of the shape into each project and prints
// the reports, on stdout and in the test's log.
func seedNamedDatabase(t *testing.T, databaseURL, shapeFile string) {
	if err := pgdsn.Refusal(databaseURLEnv, databaseURL); err != nil {
		t.Fatal(err)
	}
	if _, err := pgxpool.ParseConfig(databaseURL); err != nil {
		t.Fatal(pgdsn.ConnectError(databaseURLEnv, databaseURL, err))
	}
	projects, err := seededProjects(os.Getenv(projectsEnv), []string{defaultProject})
	if err != nil {
		t.Fatal(err)
	}
	version, through, err := migrateThroughVersion(os.Getenv(migrateThroughEnv))
	if err != nil {
		t.Fatal(err)
	}
	path, err := shapePath(shapeFile)
	if err != nil {
		t.Fatalf("find the shape: %v", err)
	}
	shape, err := readShape(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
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
	written := make([]Report, 0, len(projects))
	for _, project := range projects {
		report, err := seed(ctx, database, project, shape)
		if err != nil {
			t.Fatal(err)
		}
		written = append(written, report)
	}
	report, err := json.MarshalIndent(written, "", "  ")
	if err != nil {
		t.Fatalf("print the report: %v", err)
	}
	fmt.Println(string(report))
	t.Log(string(report))
}

// readShape is the shape the file at path holds. It refuses a file it cannot read, a shape it
// cannot decode or that names a field Shape does not have, a file that holds anything after the
// shape, and a shape the seed cannot write (Shape.refusal): a file of two shapes, or of a shape
// and anything after it, would otherwise seed the first value and read nothing of the rest.
func readShape(path string) (Shape, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Shape{}, fmt.Errorf("read the shape: %w", err)
	}
	var shape Shape
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&shape); err != nil {
		return Shape{}, fmt.Errorf("decode the shape: %w", err)
	}
	var rest json.RawMessage
	switch err := decoder.Decode(&rest); {
	case err == nil:
		return Shape{}, fmt.Errorf("the shape file %s holds a second value after the shape; a shape file holds one JSON object and nothing after it", path)
	case !errors.Is(err, io.EOF):
		return Shape{}, fmt.Errorf("the shape file %s holds more than the shape (%w); a shape file holds one JSON object and nothing after it", path, err)
	}
	if refusal := shape.refusal(); refusal != "" {
		return Shape{}, fmt.Errorf("the shape: %s", refusal)
	}
	return shape, nil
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

// Shape is a shape file: the counts of one issue and of what points at it. Every count is a
// number of rows the seed writes; Versions and VersionBytes shape the documents' histories.
type Shape struct {
	// Source says where the counts were read, which the seed prints back.
	Source string `json:"source"`
	// Docs, Files and Images are the issue's own documents, files and pictures.
	Docs   int `json:"docs"`
	Files  int `json:"files"`
	Images int `json:"images"`
	// Versions is how many versions all of them hold together, LargestVersions the versions of
	// the documents that hold the most, largest first, which the seed gives its first documents.
	// Every other document and file holds one, and the rest go round its documents one at a time.
	Versions        int   `json:"versions"`
	LargestVersions []int `json:"largest_versions"`
	// VersionBytes is the size of each document version's text.
	VersionBytes int `json:"version_bytes"`
	// Children are the issue's children, BlockedIssues the issues it blocks, OpenAsks its open
	// asks.
	Children      int `json:"children"`
	BlockedIssues int `json:"blocked_issues"`
	OpenAsks      int `json:"open_asks"`
	// The links of other issues' document blocks, in the store: CitingDocuments documents hold
	// BlockRelations blocks that state a mention of the issue, CurrentRelations of which state it
	// now while the rest retracted it, in TupleRows tuples in all (a relation's older tuples
	// beside its newest). DocumentMentions of the documents mention the issue themselves too,
	// a mention their blocks hold.
	CitingDocuments  int `json:"citing_documents"`
	BlockRelations   int `json:"block_relations"`
	CurrentRelations int `json:"current_relations"`
	TupleRows        int `json:"tuple_rows"`
	DocumentMentions int `json:"document_mentions"`
	// Comments, Messages and Asks are other issues' items that cite the issue from Links current
	// blocks in all, one or two each, and mention it themselves, a mention their blocks hold.
	Comments ItemLinks `json:"comments"`
	Messages ItemLinks `json:"messages"`
	Asks     ItemLinks `json:"asks"`
}

// ItemLinks is how many items of one kind cite the issue and from how many current blocks.
type ItemLinks struct {
	Items int `json:"items"`
	Links int `json:"links"`
}

// refusal is the first count of the shape that the seed cannot write, or "".
func (s Shape) refusal() string {
	for _, field := range []struct {
		name  string
		count int
	}{
		{"docs", s.Docs},
		{"files", s.Files},
		{"images", s.Images},
		{"versions", s.Versions},
		{"version_bytes", s.VersionBytes},
		{"children", s.Children},
		{"blocked_issues", s.BlockedIssues},
		{"open_asks", s.OpenAsks},
		{"citing_documents", s.CitingDocuments},
		{"block_relations", s.BlockRelations},
		{"current_relations", s.CurrentRelations},
		{"tuple_rows", s.TupleRows},
		{"document_mentions", s.DocumentMentions},
	} {
		if field.count < 0 {
			return field.name + " is below 0"
		}
	}
	largest := 0
	for _, versions := range s.LargestVersions {
		if versions < 1 {
			return "largest_versions holds a document of no version"
		}
		largest += versions
	}
	minimumVersions := largest + (s.Docs + s.Files + s.Images - len(s.LargestVersions))
	switch {
	case s.Docs < 1:
		return "docs must be at least 1: the versions go round the issue's documents"
	case len(s.LargestVersions) > s.Docs:
		return "largest_versions names more documents than docs"
	case s.Versions < minimumVersions:
		return "versions is fewer than largest_versions and one for every other document and file"
	case len(s.LargestVersions) == s.Docs && s.Versions > minimumVersions:
		return "versions is more than largest_versions and one for every file, with no document left to take the rest"
	case s.CurrentRelations > s.BlockRelations:
		return "current_relations is more than block_relations"
	case s.TupleRows < s.BlockRelations || s.TupleRows-s.BlockRelations > s.CurrentRelations:
		return "tuple_rows must be at least block_relations, with at most one older tuple for each current relation"
	case s.BlockRelations > 0 && s.CitingDocuments < 1:
		return "block_relations needs at least one citing document"
	case s.DocumentMentions > s.CitingDocuments || (s.DocumentMentions > 0 && s.CurrentRelations < s.CitingDocuments):
		return "document_mentions needs a citing document with a current block for each"
	}
	for _, item := range []struct {
		kind  string
		links ItemLinks
	}{
		{"comments", s.Comments},
		{"messages", s.Messages},
		{"asks", s.Asks},
	} {
		if item.links.Items < 0 || item.links.Links < item.links.Items || item.links.Links > 2*item.links.Items {
			return item.kind + " needs one or two links for each item"
		}
	}
	return ""
}

// checkedShape is the shape the check seeds: a few documents, files and a picture, the first
// documents holding the most versions and the rest going to the last; two children, one blocked
// issue and two open asks; two citing documents whose blocks state five relations, three of them
// current, two with an older tuple, and whose own mentions their current blocks hold; and
// comments with two links for one of them, a message with two, and asks with two for one of
// them. Every citing kind so holds an item that cites the issue twice, which a comment and a
// message do from two paragraphs and an ask from its question and an option (citingItems). It is
// refused nothing, and each change of checkTheRefusals breaks one rule of refusal. A fresh value
// for each caller, so a change to it reaches no other.
func checkedShape() Shape {
	return Shape{
		Source:           "TestSeedIssueShape's checked shape",
		Docs:             3,
		Files:            2,
		Images:           1,
		Versions:         14,
		LargestVersions:  []int{5, 3},
		VersionBytes:     64,
		Children:         2,
		BlockedIssues:    1,
		OpenAsks:         2,
		CitingDocuments:  2,
		BlockRelations:   5,
		CurrentRelations: 3,
		TupleRows:        7,
		DocumentMentions: 2,
		Comments:         ItemLinks{Items: 2, Links: 3},
		Messages:         ItemLinks{Items: 1, Links: 2},
		Asks:             ItemLinks{Items: 2, Links: 3},
	}
}

// checkTheRefusals holds refusal to every rule it states: checkedShape is refused nothing, and
// each change below breaks one rule and is refused by that rule's words, so a rule taken out of
// refusal, or one that refuses what it should not, fails here.
func checkTheRefusals(t *testing.T) {
	if refusal := checkedShape().refusal(); refusal != "" {
		t.Fatalf("the checked shape is refused: %s", refusal)
	}
	for _, refused := range []struct {
		change func(*Shape)
		want   string
	}{
		{func(s *Shape) { s.Docs = -1 }, "docs is below 0"},
		{func(s *Shape) { s.Files = -1 }, "files is below 0"},
		{func(s *Shape) { s.Images = -1 }, "images is below 0"},
		{func(s *Shape) { s.Versions = -1 }, "versions is below 0"},
		{func(s *Shape) { s.VersionBytes = -1 }, "version_bytes is below 0"},
		{func(s *Shape) { s.Children = -1 }, "children is below 0"},
		{func(s *Shape) { s.BlockedIssues = -1 }, "blocked_issues is below 0"},
		{func(s *Shape) { s.OpenAsks = -1 }, "open_asks is below 0"},
		{func(s *Shape) { s.CitingDocuments = -1 }, "citing_documents is below 0"},
		{func(s *Shape) { s.BlockRelations = -1 }, "block_relations is below 0"},
		{func(s *Shape) { s.CurrentRelations = -1 }, "current_relations is below 0"},
		{func(s *Shape) { s.TupleRows = -1 }, "tuple_rows is below 0"},
		{func(s *Shape) { s.DocumentMentions = -1 }, "document_mentions is below 0"},
		{func(s *Shape) { s.LargestVersions = []int{5, 0} }, "largest_versions holds a document of no version"},
		{func(s *Shape) { s.Docs, s.LargestVersions = 0, nil }, "docs must be at least 1: the versions go round the issue's documents"},
		{func(s *Shape) { s.LargestVersions = []int{5, 3, 2, 1} }, "largest_versions names more documents than docs"},
		// The fewest versions are the largest documents' eight and one for each of the other
		// document, the two files and the picture: twelve.
		{func(s *Shape) { s.Versions = 11 }, "versions is fewer than largest_versions and one for every other document and file"},
		// Every document in largest_versions: their ten and one for each of the two files and the
		// picture leave one of the fourteen versions to no document.
		{func(s *Shape) { s.LargestVersions = []int{5, 3, 2} }, "versions is more than largest_versions and one for every file, with no document left to take the rest"},
		{func(s *Shape) { s.CurrentRelations = 6 }, "current_relations is more than block_relations"},
		{func(s *Shape) { s.TupleRows = 4 }, "tuple_rows must be at least block_relations, with at most one older tuple for each current relation"},
		{func(s *Shape) { s.TupleRows = 9 }, "tuple_rows must be at least block_relations, with at most one older tuple for each current relation"},
		{func(s *Shape) { s.CitingDocuments, s.DocumentMentions = 0, 0 }, "block_relations needs at least one citing document"},
		{func(s *Shape) { s.DocumentMentions = 3 }, "document_mentions needs a citing document with a current block for each"},
		{func(s *Shape) { s.CurrentRelations, s.TupleRows = 1, 6 }, "document_mentions needs a citing document with a current block for each"},
		{func(s *Shape) { s.Comments = ItemLinks{Items: -1, Links: 0} }, "comments needs one or two links for each item"},
		{func(s *Shape) { s.Messages = ItemLinks{Items: 2, Links: 1} }, "messages needs one or two links for each item"},
		{func(s *Shape) { s.Asks = ItemLinks{Items: 1, Links: 3} }, "asks needs one or two links for each item"},
	} {
		shape := checkedShape()
		refused.change(&shape)
		if got := shape.refusal(); got != refused.want {
			t.Errorf("a shape that breaks the rule %q is refused %q", refused.want, got)
		}
	}
}

// checkTheCounts seeds checkedShape into a database of the test's own, one copy for each project
// (checkedProjects, or those ISSUE_SHAPE_PROJECTS names), and holds each count each copy reads
// back to what the shape implies (wantCounts), or to the reason it is held to no number
// (uncheckedCounts). The copies share one database, so a statement that wrote a project's key
// rather than binding it, and a read-back that read another copy's rows, fail here.
func checkTheCounts(t *testing.T) {
	projects, err := seededProjects(os.Getenv(projectsEnv), checkedProjects)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	shape := checkedShape()
	want := wantCounts(shape)
	for _, project := range projects {
		written, err := seed(t.Context(), database, project, shape)
		if err != nil {
			t.Fatal(err)
		}
		if written.Issue != shapeIssue(project) {
			t.Errorf("the report names the issue %s, want %s", written.Issue, shapeIssue(project))
		}
		for name, count := range written.Counts {
			expected, held := want[name]
			if _, unchecked := uncheckedCounts[name]; !held && !unchecked {
				t.Errorf("the seed reads %s back, %d, and this test holds it to nothing: say what the shape implies of it (wantCounts), or why it cannot (uncheckedCounts)",
					name, count)
				continue
			}
			if held && count != expected {
				t.Errorf("the seed of %s reads %s back as %d, and the shape implies %d", project, name, count, expected)
			}
		}
		for name := range want {
			if _, read := written.Counts[name]; !read {
				t.Errorf("the seed reads no %s back, which the shape implies a count of", name)
			}
		}
		t.Logf("the seed of the checked shape into %s reads back %v", project, written.Counts)
	}
}

// TestTheSeededShapeSurvivesReindex holds the seed to the shape after the re-index a server's
// start drains. That drain indexes each comment's, issue message's and ask's text with this
// build's grammar and replaces the source's links with the ones its text states
// (refs.ReindexOwed), so a seed whose items held text naming the issue in no form the parser
// reads would be left with none of their links, and the corpus would be of another shape than
// the one it was seeded with by the time its first server had started.
//
// It seeds the small shape, one copy for each project the check seeds, drains the queues, and
// then, in one REPEATABLE READ snapshot of each copy - the snapshot the settle step of the
// corpus's Job reads it in - holds each arm's rows to what the shape implies and reads the base
// statement's Q(NULL) of the issue (refstest.Base63ade0deBacklinkCountSQL, bound as the oracle
// binds it), which it logs: the plan fixes no count of the seeded issues, and what that read
// answers in the settled template is the baseline of the corpus.
//
// Its control seeds a copy whose first comment holds itemCites, the text the seed wrote in every
// citing item before this build, which names the issue in no form the parser reads: that copy
// holds the shape when its seed commits, and the same drain must leave it holding another, so a
// text the index reads into the shape's links is told from one it reads into none.
func TestTheSeededShapeSurvivesReindex(t *testing.T) {
	t.Parallel()
	projects, err := seededProjects(os.Getenv(projectsEnv), checkedProjects)
	if err != nil {
		t.Fatal(err)
	}
	database := storetest.Open(t)
	shape := checkedShape()
	for _, project := range projects {
		if _, err := seed(t.Context(), database, project, shape); err != nil {
			t.Fatal(err)
		}
	}
	drainTheReindexQueues(t, database)
	for _, project := range projects {
		counts, q := countsInASnapshot(t, database, project)
		for _, failure := range armFailures(counts, shape) {
			t.Errorf("after the drain %s: %s", shapeIssue(project), failure)
		}
		t.Logf("after the drain %s holds %v, and the base statement counts Q(NULL) = %d",
			shapeIssue(project), counts, q)
	}

	control := storetest.Open(t)
	if _, err := seedCiting(t.Context(), control, defaultProject, shape, oneCommentCitesNothing); err != nil {
		t.Fatal(err)
	}
	seeded, _ := countsInASnapshot(t, control, defaultProject)
	if failures := armFailures(seeded, shape); len(failures) != 0 {
		t.Fatalf("the control's seed does not hold the shape before the drain, so what it holds after one says nothing: %v", failures)
	}
	drainTheReindexQueues(t, control)
	drained, _ := countsInASnapshot(t, control, defaultProject)
	if failures := armFailures(drained, shape); len(failures) == 0 {
		t.Errorf("a copy whose comment holds %q still holds the shape after the drain (%v), so this test cannot tell text the index reads into the shape's links from text it reads into none",
			itemCites, drained)
	}
}

// drainListed is how many rows of each queue one pass of drainTheReindexQueues lists, and
// drainPasses how many passes it makes before it calls the drain stuck: the small shape owes one
// row for each item it writes, and a source's re-index settles its row in every queue that holds
// it, so the drain ends in a pass or two.
const (
	drainListed = 500
	drainPasses = 20
)

// seedOrigins is the deployment the drain reads the seeded text against, which a server reads
// from its own settings (text.ServerOrigins). The text names the issue as `dispatch://<key>`,
// which every deployment reads alike, so no origin of the run changes the links the drain writes.
var seedOrigins = text.NewOrigins("https://dispatch.example")

// drainTheReindexQueues re-indexes the text of every comment, issue message and ask the three
// queues of the re-index owe one (refs.ReindexOwed), until none is owed, which is what the drains
// of a running server do: the block index and the reconciliation of the reference forms hand each
// such row to that same call. What is left owed is the rows that name no text of their own, which
// the call refuses and the document service drains: the `artifact` and `scope` rows a document
// version writes. The seed's citing documents hold no version, so no such row names one, and the
// versions of the issue's own documents hold no reference, so the index those rows owe writes no
// link an arm counts. A row of any other kind left owed fails here rather than passing as a row
// the drain may leave.
func drainTheReindexQueues(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	for pass := 1; ; pass++ {
		texts, others := []refs.Owed{}, []refs.Owed{}
		for _, queue := range []refs.OwedQueue{refs.BlockGrammarOwed, refs.RefsGrammarOwed, refs.RefsFormsOwed} {
			listed, err := refs.ListOwed(ctx, database.Pool, queue, drainListed)
			if err != nil {
				t.Fatalf("list what the re-index queues owe: %v", err)
			}
			for _, source := range listed {
				switch source.Kind {
				case "comment", "message", "ask":
					// A source two queues owe is re-indexed once: the re-index settles its row in
					// each of them, and a second call on the row it settled would write nothing.
					if !slices.ContainsFunc(texts, func(held refs.Owed) bool {
						return held.Kind == source.Kind && held.ID == source.ID
					}) {
						texts = append(texts, source)
					}
				default:
					others = append(others, source)
				}
			}
		}
		if len(texts) == 0 {
			for _, source := range others {
				if source.Kind != "artifact" && source.Kind != "scope" {
					t.Errorf("the queues still owe the %s %s an index, and this drain re-indexes every source but a document and a document's scope",
						source.Kind, source.ID)
				}
			}
			return
		}
		if pass > drainPasses {
			t.Fatalf("%d sources are still owed an index after %d passes of the drain", len(texts), drainPasses)
		}
		for _, source := range texts {
			if _, err := refs.ReindexOwed(ctx, database.Pool, source, seedOrigins); err != nil {
				t.Fatalf("re-index the %s %s: %v", source.Kind, source.ID, err)
			}
		}
	}
}

// countsInASnapshot is each count of readBacks of project's copy and the base statement's Q(NULL)
// of its issue, read in one REPEATABLE READ transaction: every arm and the count then read one
// state of the database, as the settle step of the corpus's Job reads each copy in one snapshot
// of the settled template.
func countsInASnapshot(t *testing.T, database *store.Store, project string) (map[string]int64, int) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the snapshot of %s: %v", project, err)
	}
	defer tx.Rollback(ctx)
	issue := shapeIssue(project)
	counts := map[string]int64{}
	for name, statement := range readBacks {
		var count int64
		if err := tx.QueryRow(ctx, statement, issue).Scan(&count); err != nil {
			t.Fatalf("read %s of %s back: %v", name, issue, err)
		}
		counts[name] = count
	}
	return counts, refstest.BacklinkCount(t, tx, issue, nil)
}

// armFailures is a line for each count of one copy that differs from what the shape implies
// (wantCounts), and none where every one holds: what a copy of the corpus must hold before
// anything is timed on it. The counts no number of a shape states (uncheckedCounts) are left out
// of it, as they are left out of the check of the seed.
func armFailures(counts map[string]int64, shape Shape) []string {
	want := wantCounts(shape)
	failures := []string{}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if counts[name] != want[name] {
			failures = append(failures, fmt.Sprintf("%s is %d, and the shape implies %d", name, counts[name], want[name]))
		}
	}
	return failures
}

// wantCounts is each count of readBacks that shape implies: the issue's documents, files and
// pictures, and every version of them; its children, the issues it blocks and its open asks;
// every tuple of the citing blocks, and a block_refs row for each current relation alone; the
// mentions of the citing documents that mention the issue and of every citing item, none of them
// owed an excerpt; and the links of each citing item kind's current blocks.
func wantCounts(shape Shape) map[string]int64 {
	return map[string]int64{
		"issue_artifacts":          int64(shape.Docs + shape.Files + shape.Images),
		"issue_versions":           int64(shape.Versions),
		"children":                 int64(shape.Children),
		"blocked_issues":           int64(shape.BlockedIssues),
		"open_asks":                int64(shape.OpenAsks),
		"block_tuple_rows":         int64(shape.TupleRows),
		"block_refs_carried":       int64(shape.CurrentRelations),
		"mentions":                 int64(shape.DocumentMentions + shape.Comments.Items + shape.Messages.Items + shape.Asks.Items),
		"mentions_owed_an_excerpt": 0,
		"comment_block_links":      int64(shape.Comments.Links),
		"message_block_links":      int64(shape.Messages.Links),
		"ask_block_links":          int64(shape.Asks.Links),
	}
}

// uncheckedCounts are the counts of readBacks no number of a shape states, each with why.
var uncheckedCounts = map[string]string{
	"graph_edges_to_the_issue": "graph_edges is a view of many arms - the mentions, the children, the blocking link, " +
		"the carried block links block_ref_listed lists, each item kind's current block links and more - and which " +
		"of the seed's rows each arm lists is the view's rule, not a count of the shape",
}

// Report is what the seed wrote: the shape it was given, and each count read back from the
// tables, which a measurement records beside its timings.
type Report struct {
	Issue  string           `json:"issue"`
	Shape  Shape            `json:"shape"`
	Counts map[string]int64 `json:"counts"`
}

// seed writes the shape into database, which is migrated, in one transaction for project and
// reads each count back.
func seed(ctx context.Context, database *store.Store, project string, shape Shape) (Report, error) {
	return seedCiting(ctx, database, project, shape, citingItems)
}

// seedCiting is seed with cites, what each item that cites the issue holds, which the control of
// TestTheSeededShapeSurvivesReindex replaces with text a re-index reads no link from.
func seedCiting(ctx context.Context, database *store.Store, project string, shape Shape, cites citing) (Report, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return Report{}, fmt.Errorf("begin the seed: %w", err)
	}
	defer tx.Rollback(ctx)
	for _, step := range steps(project, shape, cites) {
		if _, err := tx.Exec(ctx, step.statement, step.args...); err != nil {
			return Report{}, fmt.Errorf("%s of %s: %w", step.what, project, err)
		}
	}
	if err := openAsks(ctx, tx, project, shape.OpenAsks); err != nil {
		return Report{}, err
	}
	// The citing asks itemSteps wrote under the host get their opening events here: a read that
	// lists an ask without its opening fails (applyOpenedEventIDs in api/asks.go), so without them
	// every read of the host's asks would.
	if err := appendAskOpenings(ctx, tx, shapeHost(project), "open the citing asks",
		`select id::text, question from asks where issue_key = $1 order by id`, shapeHost(project)); err != nil {
		return Report{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Report{}, fmt.Errorf("commit the seed: %w", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		return Report{}, fmt.Errorf("analyze the seeded database: %w", err)
	}
	report := Report{Issue: shapeIssue(project), Shape: shape, Counts: map[string]int64{}}
	for name, statement := range readBacks {
		var count int64
		if err := database.Pool.QueryRow(ctx, statement, shapeIssue(project)).Scan(&count); err != nil {
			return Report{}, fmt.Errorf("read back %s of %s: %w", name, shapeIssue(project), err)
		}
		report.Counts[name] = count
	}
	return report, nil
}

// shapeIssue is the issue the seed shapes in project, shapeHost the issue every source citing it
// hangs under: the project's first two issues, SHAPE-1 and SHAPE-2 of project SHAPE.
func shapeIssue(project string) string { return project + "-1" }
func shapeHost(project string) string  { return project + "-2" }

// shapeActor is who the seed writes every row as.
const shapeActor = `{"kind":"user","id":"shape-seed"}`

// step is one statement of the seed and what it writes, which a failure names.
type step struct {
	what      string
	statement string
	args      []any
}

// steps is every statement of the seed of shape into project, in order. Each writes one kind of
// row with generate_series, its counts bound as arguments and the project's key bound with them,
// so one database holds a copy of the shape for each project the seed is given. cites is what
// the items that cite the issue hold.
func steps(project string, shape Shape, cites citing) []step {
	// pgx binds a nil slice as null, whose cardinality is null, which would give every document
	// one version and drop the spread: a shape without largest_versions binds an empty array.
	largest := shape.LargestVersions
	if largest == nil {
		largest = []int{}
	}
	others := shape.Docs + shape.Files + shape.Images - len(largest)
	spread := shape.Versions
	for _, versions := range largest {
		spread -= versions
	}
	spread -= others
	issue, host := shapeIssue(project), shapeHost(project)
	all := []step{
		{"create the project", `insert into projects (key, name, default_assignee) values ($1, 'Issue shape ' || $1, 'shape-seed')`,
			[]any{project}},
		{"create the issue, the host, the children and the blocked issues", `
			insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			select $5 || '-' || n, $5, n, 'Issue shape ' || n,
			       case when n between 3 and 2 + $1 then $2 end, $3::jsonb, 'U'
			from generate_series(1, 2 + $1 + $4) n`,
			[]any{shape.Children, issue, shapeActor, shape.BlockedIssues, project}},
		// An issue's create takes projects.next_number (api/issue_create.go), so the seed moves it
		// past the issues it wrote: a create in the project after the seed writes the next key,
		// rather than the issue's own, which its unique key refuses.
		{"move the project's next issue number past the seeded issues", `
			update projects set next_number = 3 + $1 + $2 where key = $3`,
			[]any{shape.Children, shape.BlockedIssues, project}},
		{"block the issues the issue blocks", `
			insert into issue_links (issue_key, kind, target_key)
			select $4 || '-' || n, 'blocked_by', $2 from generate_series(3 + $1, 2 + $1 + $3) n`,
			[]any{shape.Children, issue, shape.BlockedIssues, project}},
		// The issue's first document is its primary one: every issue a create writes holds one
		// (api/issue_create.go's spec.md), today's issue page draws nothing of an issue without it,
		// and the shape's document count holds the issue's own.
		{"create the issue's documents, files and pictures", `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select $1, $6, kind || '-' || n, kind || '-' || n, kind, kind = 'doc' and n = 1, $5::jsonb
			from (select 'doc' as kind, n from generate_series(1, $2) n
			      union all select 'file', n from generate_series(1, $3) n
			      union all select 'image', n from generate_series(1, $4) n) a`,
			[]any{issue, shape.Docs, shape.Files, shape.Images, shapeActor, project}},
		{"give each other issue of the project its primary document, as a create does", `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select i.key, $1, 'spec', 'spec.md', 'doc', true, $3::jsonb
			from issues i where i.project_key = $1 and i.key <> $2`,
			[]any{project, issue, shapeActor}},
		{"write each of those primary documents' first version", `
			insert into artifact_versions (artifact_id, number, markdown, mime, authors, summary, named)
			select a.id, 1, '', 'text/markdown', jsonb_build_array($3::jsonb), 'Version 1', true
			from artifacts a where a.project_key = $1 and a.issue_key <> $2 and a.slug = 'spec'`,
			[]any{project, issue, shapeActor}},
		// Each document's version count: largest_versions for the first ones, then one each, and
		// the spread round the documents after the largest, a document at a time.
		{"write the documents' and files' versions", `
			with listed as (
				select a.id, a.kind, row_number() over (order by a.kind, substr(a.slug, strpos(a.slug, '-') + 1)::int) as place
				from artifacts a where a.issue_key = $1
			), counted as (
				select l.id, l.kind,
				       case when l.kind = 'doc' and l.place <= cardinality($2::int[]) then ($2::int[])[l.place]
				            when l.kind = 'doc' and $4 > cardinality($2::int[])
				            then 1 + $3 / ($4 - cardinality($2::int[]))
				                   + case when l.place - cardinality($2::int[]) <= $3 % ($4 - cardinality($2::int[])) then 1 else 0 end
				            else 1 end as versions
				from listed l
			)
			insert into artifact_versions (artifact_id, number, markdown, content, mime, size, authors, summary, named)
			select c.id, v,
			       case when c.kind = 'doc' then repeat('x', $5) end,
			       case when c.kind <> 'doc' then '\x00'::bytea end,
			       case when c.kind = 'doc' then 'text/markdown' when c.kind = 'image' then 'image/png' else 'application/octet-stream' end,
			       case when c.kind <> 'doc' then 1 end,
			       jsonb_build_array($6::jsonb), 'Version ' || v, v = 1
			from counted c cross join lateral generate_series(1, c.versions) v`,
			[]any{issue, largest, spread, shape.Docs, shape.VersionBytes, shapeActor}},
		{"create the citing documents", `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select $1, $4, 'cite-' || n, 'cite-' || n, 'doc', $3::jsonb from generate_series(1, $2) n`,
			[]any{host, shape.CitingDocuments, shapeActor, project}},
		// Block b of the citing documents is the (b mod documents)'th document's: the current
		// relations come first, so every document holds a current one where there are enough.
		{"list the citing blocks", `
			create temporary table shape_blocks on commit drop as
			select a.id as artifact_id, a.ref_key || '#b' || b as node_id, 'b' || b as block_id,
			       b <= $3 as current, b <= $4 as twice
			from generate_series(1, $2) b
			join artifacts a on a.issue_key = $5 and a.slug = 'cite-' || ((b - 1) % $1 + 1)`,
			[]any{shape.CitingDocuments, shape.BlockRelations, shape.CurrentRelations, shape.TupleRows - shape.BlockRelations, host}},
		{"index the citing blocks", `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select artifact_id, block_id, node_id, 'paragraph', 'sha', 'excerpt', 1, now() from shape_blocks`, nil},
		{"store the citing blocks' nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			select 'block', node_id, 'paragraph', 'project', 'live', now(), $1::jsonb, 0 from shape_blocks`,
			[]any{shapeActor}},
		// A current relation's older tuple first where it has one, then each relation's newest:
		// a current relation states the mention, any other has retracted it.
		{"state the blocks' tuples", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'block', node_id, 'mentions', 'issue', $1, now(), $2::jsonb, 0, asserted
			from (select node_id, 1 as turn, true as asserted from shape_blocks where twice
			      union all select node_id, 2, current from shape_blocks) t
			order by turn, node_id`,
			[]any{issue, shapeActor}},
		{"carry the current relations", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			select artifact_id, block_id, node_id, 'issue', $1, 'mentions', 1, 'block', node_id from shape_blocks where current`,
			[]any{issue}},
		// Each mention holds the excerpt version the reference-excerpt reconciliation records for a
		// citing document with no version, 0 with no excerpt, so the corpus starts settled. A
		// mention left owed one (excerpt_version null) is work the reconciliation does 20
		// documents at a time every 2 s (docs' referenceExcerptBatch) for as long as the corpus's
		// citing documents last, an update of refs every 0.1 s that production, whose every version
		// write records its excerpts, never runs, under every timing a Job reads on the corpus.
		{"mention the issue from the citing documents, their excerpts recorded", `
			insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version)
			select 'artifact', a.id::text, 'issue', $1, 0 from artifacts a
			where a.issue_key = $2 and a.slug = any (select 'cite-' || n from generate_series(1, $3) n)`,
			[]any{issue, host, shape.DocumentMentions}},
	}
	all = append(all, itemSteps(project, "comment", "body", true, cites(project, "comment", shape.Comments))...)
	all = append(all, itemSteps(project, "message", "body", false, cites(project, "message", shape.Messages))...)
	all = append(all, itemSteps(project, "ask", "question", true, cites(project, "ask", shape.Asks))...)
	return all
}

// openAsks writes the issue's own open asks, each with the event that opened it, which the issue
// read reads an open ask's identity from.
func openAsks(ctx context.Context, tx pgx.Tx, project string, count int) error {
	return appendAskOpenings(ctx, tx, shapeIssue(project), "open the issue's asks", `
		insert into asks (issue_key, author, question)
		select $1, $2::jsonb, 'An open question of the issue ' || n || '?' from generate_series(1, $3) n
		returning id::text, question`, shapeIssue(project), shapeActor, count)
}

// appendAskOpenings runs statement, which answers (id::text, question) of asks under issueKey,
// and appends each ask's opening event through the broker, the one writer of the event log
// (events.Broker.Append), which takes the issue's next sequence under its row lock. A failure
// names what.
func appendAskOpenings(ctx context.Context, tx pgx.Tx, issueKey, what, statement string, args ...any) error {
	rows, err := tx.Query(ctx, statement, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	opened, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ ID, Question string }])
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	broker := events.NewBroker()
	issue := issueKey
	actor := model.Actor{Kind: "user", ID: "shape-seed"}
	for _, ask := range opened {
		if _, err := broker.Append(ctx, tx, model.Event{
			IssueKey: &issue, Type: "ask.opened", Actor: actor,
			Payload: model.NewAskEventPayload(model.Ask{
				ID: ask.ID, IssueKey: &issue, Author: actor, Question: ask.Question, State: "open",
			}, model.ReferenceChanges{}),
		}); err != nil {
			return fmt.Errorf("append the opening of ask %s: %w", ask.ID, err)
		}
	}
	return nil
}

// itemCites is the text the seed wrote in every citing item before this build, which names the
// issue in no form the index's parser reads: the control of TestTheSeededShapeSurvivesReindex
// writes it in one comment, whose links a re-index of that text then takes out.
const itemCites = "Cites the shaped issue."

// citing is what the items of one kind that cite the issue of a project hold (citingItems), which
// that control replaces.
type citing func(project, kind string, links ItemLinks) []citingItem

// citingItem is one item the seed writes under the host to cite the issue: the text its own text
// column holds, the label of the option an ask cites the issue from a second time, and how many
// blocks of the item's index cite it.
type citingItem struct {
	text   string
	label  string
	blocks int
}

// citingItems is the items of kind that cite the issue of project: one for each of links.Items,
// the first (Links - Items) of them citing it twice and the rest once, which is every way a shape
// may count them (Shape.refusal). Each text names its kind and its number, so no two items of a
// copy hold one text and the seed reads each item's rows back by its own.
//
// A comment's and a message's second citation is a second paragraph, since the blocks of their
// index are the paragraphs the body splits into (itemblocks.Split); an ask's is an option, since
// the blocks of an ask's index are its question, each of its options and its answer, one each
// (refs.AskParts), so a question of two paragraphs would still hold one link.
func citingItems(project, kind string, links ItemLinks) []citingItem {
	items := make([]citingItem, 0, links.Items)
	for number := 1; number <= links.Items; number++ {
		item := citingItem{text: citingLine(project, kind, number, ""), blocks: 1}
		if number <= links.Links-links.Items {
			second := citingLine(project, kind, number, " a second time")
			item.blocks = 2
			if kind == "ask" {
				item.label = second
			} else {
				item.text += "\n\n" + second
			}
		}
		items = append(items, item)
	}
	return items
}

// citingLine is one line of an item's text: the kind and the number of the item, so the line is
// that item's alone, and the issue as `dispatch://<key>`, the reference form every deployment's
// parser reads, with again the words that tell a second citation from the first. A re-index of
// the line writes the link the seed writes beside it.
func citingLine(project, kind string, number int, again string) string {
	return fmt.Sprintf("Shape %s %d cites dispatch://%s%s.", kind, number, shapeIssue(project), again)
}

// oneCommentCitesNothing is citingItems with the first comment holding itemCites: the seed writes
// that comment's mention and its blocks' links as the shape asks, and a re-index of its text
// writes neither back. It is the control of TestTheSeededShapeSurvivesReindex.
func oneCommentCitesNothing(project, kind string, links ItemLinks) []citingItem {
	items := citingItems(project, kind, links)
	if kind == "comment" && len(items) > 0 {
		items[0].text, items[0].label = itemCites, ""
	}
	return items
}

// itemSteps writes an item of kind under the host for each of items: its text column holds that
// item's text, and an ask's options column the option it cites the issue from; then the item's
// own mention of the issue, and one block for each of the item's blocks, in its blocks and
// block-refs tables, each citing the issue. column names the item's text column and revised says
// the blocks table carries the revision a block changed at. The citing asks' opening events are
// seed's to append, after every step.
//
// The items are read back by their text, which is each item's own, so each item takes the blocks
// its own text holds: the index a re-index of that text writes holds one block where this writes
// one (TestTheSeededShapeSurvivesReindex).
func itemSteps(project, kind, column string, revised bool, items []citingItem) []step {
	table := kind + "s"
	blocks := kind + "_blocks"
	blockRefs := kind + "_block_refs"
	revision, revisionValue := "", ""
	if revised {
		revision, revisionValue = ", changed_revision", ", 1"
	}
	listed := "shape_" + kind + "_blocks"
	texts, labels, counts := make([]string, 0, len(items)), make([]string, 0, len(items)), make([]int, 0, len(items))
	for _, item := range items {
		texts = append(texts, item.text)
		labels = append(labels, item.label)
		counts = append(counts, item.blocks)
	}
	host, issue := shapeHost(project), shapeIssue(project)
	write := step{"create the citing " + table, `
		insert into ` + table + ` (issue_key, author, ` + column + `)
		select $1, $2::jsonb, t.cites from unnest($3::text[]) t(cites)`,
		[]any{host, shapeActor, texts}}
	if kind == "ask" {
		write = step{"create the citing asks", `
			insert into asks (issue_key, author, question, options)
			select $1, $2::jsonb, t.cites,
			       case when t.label = '' then '[]'::jsonb
			            else jsonb_build_array(jsonb_build_object('label', t.label)) end
			from unnest($3::text[], $4::text[]) t(cites, label)`,
			[]any{host, shapeActor, texts, labels}}
	}
	return []step{
		write,
		{"mention the issue from the citing " + table, `
			insert into refs (from_kind, from_id, to_kind, to_id)
			select '` + kind + `', id::text, 'issue', $1 from ` + table + `
			where issue_key = $2 and ` + column + ` = any($3::text[])`,
			[]any{issue, host, texts}},
		{"list the citing " + table + "' blocks", `
			create temporary table ` + listed + ` on commit drop as
			select s.id, 'b' || b as block_id, '` + kind + `/' || s.id || '#b' || b as node_id, b - 1 as position
			from ` + table + ` s
			join unnest($2::text[], $3::int[]) t(cites, blocks) on t.cites = s.` + column + `
			cross join lateral generate_series(1, t.blocks) b
			where s.issue_key = $1`,
			[]any{host, texts, counts}},
		{"index the citing " + table + "' blocks", `
			insert into ` + blocks + ` (` + kind + `_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at` + revision + `)
			select id, block_id, node_id, position, 'paragraph', 'sha', 'excerpt', now(), now()` + revisionValue + ` from ` + listed, nil},
		{"cite the issue from the citing " + table + "' blocks", `
			insert into ` + blockRefs + ` (` + kind + `_id, block_id, from_node, to_kind, to_id, kind)
			select id, block_id, node_id, 'issue', $1, 'mentions' from ` + listed,
			[]any{issue}},
	}
}

// readBacks are the counts the seed reads back from the tables, each over the issue's key as $1,
// named as the report prints them.
var readBacks = map[string]string{
	"issue_artifacts":          `select count(*) from artifacts where issue_key = $1`,
	"issue_versions":           `select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.issue_key = $1`,
	"children":                 `select count(*) from issues where parent_key = $1`,
	"blocked_issues":           `select count(*) from issue_links where target_key = $1 and kind = 'blocked_by'`,
	"open_asks":                `select count(*) from asks where issue_key = $1 and state = 'open'`,
	"block_tuple_rows":         `select count(*) from graph_tuples where to_kind = 'issue' and to_id = $1 and from_kind = 'block'`,
	"block_refs_carried":       `select count(*) from block_refs where to_kind = 'issue' and to_id = $1 and node_kind = 'block'`,
	"mentions":                 `select count(*) from refs where to_kind = 'issue' and to_id = $1`,
	"mentions_owed_an_excerpt": `select count(*) from refs where to_kind = 'issue' and to_id = $1 and from_kind = 'artifact' and excerpt_version is null`,
	"comment_block_links":      `select count(*) from comment_block_refs where to_kind = 'issue' and to_id = $1`,
	"message_block_links":      `select count(*) from message_block_refs where to_kind = 'issue' and to_id = $1`,
	"ask_block_links":          `select count(*) from ask_block_refs where to_kind = 'issue' and to_id = $1`,
	"graph_edges_to_the_issue": `select count(*) from graph_edges where to_kind = 'issue' and to_id = $1`,
}

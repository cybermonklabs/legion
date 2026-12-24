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

type Report struct {
	Shapes       int           `json:"shapes"`
	Written      written       `json:"written"`
	Seconds      float64       `json:"seconds"`
	IndexSeconds float64       `json:"index_seconds,omitempty"`
	Issues       []IssueCounts `json:"issues,omitempty"`
	Mismatches   []string      `json:"mismatches"`
}

const reportedIssues = 10

type queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func seed(ctx context.Context, database *store.Store, fileStore files.Store, shapes []Shape) (Report, error) {
	return seedCiting(ctx, database, fileStore, shapes, citingItems)
}

func seedCiting(ctx context.Context, database *store.Store, fileStore files.Store, shapes []Shape, cites citing) (Report, error) {
	seeder := newSeeder(database, fileStore)
	seeder.cites = cites
	return seeder.report(ctx, shapes, time.Now())
}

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

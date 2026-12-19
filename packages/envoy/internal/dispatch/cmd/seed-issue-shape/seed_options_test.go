package seedissueshape

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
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

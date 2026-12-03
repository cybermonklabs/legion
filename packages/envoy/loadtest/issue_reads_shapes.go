package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// loadgen issue-reads-shapes turns the census (testdata/issue-reads/census.sql, run on
// production's database, one file or several) into the shape file of seed-issue-shape
// (internal/dispatch/cmd/seed-issue-shape): one shape for each issue line, holding the issue's
// counts and every artifact it owns, and one for each artifact line and each project or session
// page whose artifacts no issue shape holds. Every production name becomes its placeholder
// (placeholders), the same one the rates' map gives it where -map-out already holds one, and the
// map is written back to -map-out, which stays on Dispatch and is never committed. The shape file
// itself names placeholders and sizes alone.
//
// The census gives each artifact a line or a page member names one by one: its kind, its
// versions, its sizes, the versions a read targets with their representation, size and source,
// and every version of a session's file. An issue's other artifacts it gives as counts by kind
// (documents, files, images), their versions, their mean sizes and its five deepest documents'
// versions (largest_versions); the converter makes those artifacts of the counts the known ones
// leave, each named by a placeholder of its own. Where two reads of the census disagree (a page
// read later than the issue's line holds a version more, say) the converter keeps the issue's
// own counts where it can and counts each adjustment it makes, which it prints.

// The shape file's form, which seed-issue-shape reads with every unknown field refused: its
// Shape, Artifact and VersionRead (internal/dispatch/cmd/seed-issue-shape/shape_test.go).
type seedShape struct {
	Source           string         `json:"source"`
	Key              string         `json:"key,omitempty"`
	SourcesProject   string         `json:"sources_project,omitempty"`
	CreatedAt        *time.Time     `json:"created_at,omitempty"`
	Artifacts        []seedArtifact `json:"artifacts,omitempty"`
	Children         int            `json:"children,omitempty"`
	Subtree          *seedSubtree   `json:"subtree,omitempty"`
	BlockedIssues    int            `json:"blocked_issues,omitempty"`
	OpenAsks         int            `json:"open_asks,omitempty"`
	AnsweredAsks     int            `json:"answered_asks,omitempty"`
	ResolvedAsks     int            `json:"resolved_asks,omitempty"`
	OwnComments      int            `json:"own_comments,omitempty"`
	Claim            *seedClaim     `json:"claim,omitempty"`
	Route            string         `json:"route,omitempty"`
	CitingDocuments  int            `json:"citing_documents,omitempty"`
	BlockRelations   int            `json:"block_relations,omitempty"`
	CurrentRelations int            `json:"current_relations,omitempty"`
	TupleRows        int            `json:"tuple_rows,omitempty"`
	DocumentMentions int            `json:"document_mentions,omitempty"`
	Comments         seedItemLinks  `json:"comments,omitzero"`
	Messages         seedItemLinks  `json:"messages,omitzero"`
	Asks             seedItemLinks  `json:"asks,omitzero"`
}

type seedItemLinks struct {
	Items int `json:"items"`
	Links int `json:"links"`
}

type seedSubtree struct {
	Depth int `json:"depth"`
	Size  int `json:"size"`
}

type seedClaim struct {
	Kind   string `json:"kind"`
	Holder string `json:"holder"`
}

type seedArtifact struct {
	Name       string     `json:"name"`
	Filename   string     `json:"filename"`
	Kind       string     `json:"kind"`
	OwnerKind  string     `json:"owner_kind,omitempty"`
	Owner      string     `json:"owner,omitempty"`
	Primary    bool       `json:"primary,omitempty"`
	Role       string     `json:"role,omitempty"`
	CreatedAt  *time.Time `json:"created_at,omitempty"`
	Versions   int        `json:"versions"`
	Newest     int        `json:"newest,omitempty"`
	Bytes      int64      `json:"bytes"`
	Mime       string     `json:"mime,omitempty"`
	Source     string     `json:"source,omitempty"`
	Reads      []seedRead `json:"reads,omitempty"`
	TextTarget bool       `json:"text_target,omitempty"`
}

type seedRead struct {
	Number         int    `json:"number"`
	Representation string `json:"representation"`
	Mime           string `json:"mime,omitempty"`
	Bytes          int64  `json:"bytes"`
	Source         string `json:"source,omitempty"`
	Served         bool   `json:"served,omitempty"`
	GzipBytes      int64  `json:"gzip_bytes,omitempty"`
}

// newest is the number of the artifact's newest version.
func (a seedArtifact) newest() int {
	if a.Newest != 0 {
		return a.Newest
	}
	return a.Versions
}

// sourcesProject is the project every shape's other issues take (its host, its subtree, the
// issues it blocks): a project no placeholder names (PRJ and letters), so no request of the run
// reads it and none of its documents is a member of a project's list the run reads.
const sourcesProject = "SRC"

// shapesCensusLine is one census line, as much of each part as the shapes take.
type shapesCensusLine struct {
	Part      string     `json:"part"`
	Key       string     `json:"key"`
	Found     *bool      `json:"found"`
	CreatedAt *time.Time `json:"created_at"`
	Documents struct {
		Count            int      `json:"count"`
		Versions         int      `json:"versions"`
		MarkdownVersions int      `json:"markdown_versions"`
		MeanMarkdown     *float64 `json:"mean_markdown_version_bytes"`
		BytesVersions    int      `json:"bytes_versions"`
		MeanBytes        *float64 `json:"mean_bytes_version_bytes"`
	} `json:"documents"`
	Files           censusKindCounts `json:"files"`
	Images          censusKindCounts `json:"images"`
	LargestVersions []int            `json:"largest_versions"`
	Children        int              `json:"children"`
	Subtree         struct {
		Depth int `json:"depth"`
		Size  int `json:"size"`
	} `json:"subtree"`
	Asks struct {
		Open     int `json:"open"`
		Answered int `json:"answered"`
		Resolved int `json:"resolved"`
	} `json:"asks"`
	Comments int    `json:"comments"`
	Blocks   int    `json:"blocks"`
	Claim    string `json:"claim"`
	Routed   bool   `json:"routed"`
	Shape    struct {
		CitingDocuments  int           `json:"citing_documents"`
		BlockRelations   int           `json:"block_relations"`
		CurrentRelations int           `json:"current_relations"`
		TupleRows        int           `json:"tuple_rows"`
		DocumentMentions int           `json:"document_mentions"`
		Comments         seedItemLinks `json:"comments"`
		Messages         seedItemLinks `json:"messages"`
		Asks             seedItemLinks `json:"asks"`
	} `json:"shape"`
	Artifact     *censusArtifactRow `json:"artifact"`
	VersionReads []struct {
		Number         int    `json:"number"`
		Exists         bool   `json:"exists"`
		Representation string `json:"representation"`
		Mime           string `json:"mime"`
		Bytes          int64  `json:"bytes"`
		Source         string `json:"source"`
	} `json:"version_reads"`
	Project string            `json:"project"`
	Session string            `json:"session"`
	After   json.RawMessage   `json:"after"`
	Members []json.RawMessage `json:"members"`
}

type censusKindCounts struct {
	Count    int      `json:"count"`
	Versions int      `json:"versions"`
	Mean     *float64 `json:"mean_version_bytes"`
}

// censusArtifactRow is an artifact as a part artifact line or a project page's member gives it.
type censusArtifactRow struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind"`
	Role      *string    `json:"role"`
	Slug      string     `json:"slug"`
	Filename  string     `json:"filename"`
	Primary   bool       `json:"is_primary"`
	OwnerKind string     `json:"owner_kind"`
	Owner     string     `json:"owner_key"`
	CreatedAt *time.Time `json:"created_at"`
	Versions  int        `json:"versions"`
	Newest    int        `json:"newest"`
	Bytes     int64      `json:"version_bytes_total"`
}

// censusSessionMember is a member of a session's page: every version of it, one by one.
type censusSessionMember struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind"`
	Slug      string     `json:"slug"`
	Filename  string     `json:"filename"`
	CreatedAt *time.Time `json:"created_at"`
	Versions  []struct {
		Number         int    `json:"number"`
		Representation string `json:"representation"`
		Mime           string `json:"mime"`
		Bytes          int64  `json:"bytes"`
		Source         string `json:"source"`
	} `json:"versions"`
}

// knownArtifact is one artifact as every line of the census that names it gives it, merged:
// where it came from first (where), its own facts, and each version read one by one.
type knownArtifact struct {
	row   censusArtifactRow
	where string
	reads map[int]seedRead
}

// shapesCensus is the census read for the shapes: each issue line by key in the order the lines
// came, each artifact the census names one by one, and the artifact lines and pages in order.
type shapesCensus struct {
	issues    []shapesCensusLine
	issueKeys map[string]bool
	artifacts map[string]*knownArtifact
	order     []string
	// lines and pages name their artifacts in census order: an artifact line's artifact, a
	// project's or a session's page's members.
	lines []censusGroup
	// failed counts the census's error lines: batches whose targets it did not answer.
	failed int
}

// censusGroup is the artifacts one artifact line or one page names, which become one shape where
// no issue shape holds them.
type censusGroup struct {
	source string
	ids    []string
}

func newShapesCensus() *shapesCensus {
	return &shapesCensus{issueKeys: map[string]bool{}, artifacts: map[string]*knownArtifact{}}
}

// readShapesCensus reads census files in order, one JSON object a line; a target two lines name
// (an issue, an artifact, a page's member) is read once, its facts merged.
func readShapesCensus(files []string) (*shapesCensus, *issueCensus, error) {
	census, placeholderCensus := newShapesCensus(), newIssueCensus()
	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			return nil, nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<30)
		for n := 1; sc.Scan(); n++ {
			text := strings.TrimSpace(sc.Text())
			if text == "" {
				continue
			}
			if err := placeholderCensus.add([]byte(text)); err != nil {
				f.Close()
				return nil, nil, fmt.Errorf("%s line %d: %w", path, n, err)
			}
			if err := census.add([]byte(text), fmt.Sprintf("%s line %d", filepath.Base(path), n)); err != nil {
				f.Close()
				return nil, nil, fmt.Errorf("%s line %d: %w", path, n, err)
			}
		}
		err = sc.Err()
		f.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return census, placeholderCensus, nil
}

// add reads one census line.
func (c *shapesCensus) add(raw []byte, where string) error {
	var head struct {
		Part  string `json:"part"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return err
	}
	if head.Error != "" {
		c.failed++
		return nil
	}
	switch head.Part {
	case "issue", "artifact", "project", "session":
	default:
		return nil
	}
	var line shapesCensusLine
	if err := json.Unmarshal(raw, &line); err != nil {
		return err
	}
	switch line.Part {
	case "issue":
		if line.Found == nil || !*line.Found || c.issueKeys[line.Key] {
			return nil
		}
		c.issueKeys[line.Key] = true
		c.issues = append(c.issues, line)
	case "artifact":
		if line.Artifact == nil {
			return nil
		}
		known := c.know(*line.Artifact, where)
		// The artifact line's own facts stand over a page's, which names no primary and no role.
		known.row.Primary, known.row.Role = line.Artifact.Primary, line.Artifact.Role
		for _, r := range line.VersionReads {
			if !r.Exists {
				continue
			}
			known.reads[r.Number] = seedRead{Number: r.Number, Representation: r.Representation, Mime: r.Mime,
				Bytes: r.Bytes, Source: r.Source, Served: true}
		}
		c.lines = append(c.lines, censusGroup{source: "census " + where + ", an artifact line", ids: []string{line.Artifact.ID}})
	case "project":
		group := censusGroup{source: "census " + where + ", a page of a project's membership"}
		for _, raw := range line.Members {
			var member censusArtifactRow
			if err := json.Unmarshal(raw, &member); err != nil {
				return fmt.Errorf("a project's member: %w", err)
			}
			c.know(member, where)
			group.ids = append(group.ids, member.ID)
		}
		c.lines = append(c.lines, group)
	case "session":
		group := censusGroup{source: "census " + where + ", a page of a session's membership"}
		for _, raw := range line.Members {
			var member censusSessionMember
			if err := json.Unmarshal(raw, &member); err != nil {
				return fmt.Errorf("a session's member: %w", err)
			}
			row := censusArtifactRow{ID: member.ID, Kind: member.Kind, Slug: member.Slug, Filename: member.Filename,
				OwnerKind: "session", Owner: line.Session, CreatedAt: member.CreatedAt, Versions: len(member.Versions)}
			for _, v := range member.Versions {
				row.Bytes += v.Bytes
				row.Newest = max(row.Newest, v.Number)
			}
			known := c.know(row, where)
			for _, v := range member.Versions {
				if _, held := known.reads[v.Number]; !held {
					known.reads[v.Number] = seedRead{Number: v.Number, Representation: v.Representation, Mime: v.Mime,
						Bytes: v.Bytes, Source: v.Source}
				}
			}
			group.ids = append(group.ids, member.ID)
		}
		c.lines = append(c.lines, group)
	}
	return nil
}

// know records an artifact the census names, the first line's facts standing, and answers it.
func (c *shapesCensus) know(row censusArtifactRow, where string) *knownArtifact {
	if known, held := c.artifacts[row.ID]; held {
		return known
	}
	known := &knownArtifact{row: row, where: where, reads: map[int]seedRead{}}
	c.artifacts[row.ID] = known
	c.order = append(c.order, row.ID)
	return known
}

// shapesBuild is one conversion: the census, the placeholders, the shapes made so far, which
// artifact each shape took, and each adjustment the census's disagreements needed, by kind.
type shapesBuild struct {
	census      *shapesCensus
	ph          *placeholders
	shapes      []seedShape
	placed      map[string]bool
	adjustments map[string]int
}

// buildShapes is the shape file of census, its names taken from ph.
func buildShapes(census *shapesCensus, ph *placeholders) ([]seedShape, map[string]int) {
	b := &shapesBuild{census: census, ph: ph, placed: map[string]bool{}, adjustments: map[string]int{}}
	owned := map[string][]string{}
	for _, id := range census.order {
		known := census.artifacts[id]
		if known.row.OwnerKind == "issue" && census.issueKeys[known.row.Owner] {
			owned[known.row.Owner] = append(owned[known.row.Owner], id)
		}
	}
	for _, line := range census.issues {
		b.shapes = append(b.shapes, b.issueShape(line, owned[line.Key]))
	}
	for _, group := range census.lines {
		shape := seedShape{Source: group.source}
		for _, id := range group.ids {
			if b.placed[id] {
				continue
			}
			known := census.artifacts[id]
			a := b.knownArtifact(known)
			a.OwnerKind, a.Owner = known.row.OwnerKind, b.owner(known.row.OwnerKind, known.row.Owner)
			shape.Artifacts = append(shape.Artifacts, a)
		}
		if len(shape.Artifacts) > 0 {
			b.shapes = append(b.shapes, shape)
		}
	}
	return b.shapes, b.adjustments
}

// owner is an owner's placeholder.
func (b *shapesBuild) owner(kind, owner string) string {
	switch kind {
	case "issue":
		return b.ph.issue(owner)
	case "project":
		return b.ph.project(owner)
	default:
		return b.ph.session(owner)
	}
}

// adjust counts one adjustment of kind.
func (b *shapesBuild) adjust(kind string) { b.adjustments[kind]++ }

// issueShape is one issue line's shape: its counts, and its artifacts, the known ones (known,
// production ids) and those its counts leave (restArtifacts).
func (b *shapesBuild) issueShape(line shapesCensusLine, known []string) seedShape {
	key := b.ph.issue(line.Key)
	shape := seedShape{
		Source: "census issue line", Key: key, SourcesProject: sourcesProject, CreatedAt: line.CreatedAt,
		Children: line.Children, BlockedIssues: line.Blocks,
		OpenAsks: line.Asks.Open, AnsweredAsks: line.Asks.Answered, ResolvedAsks: line.Asks.Resolved,
		OwnComments: line.Comments,
	}
	if line.Children > 0 || line.Subtree.Size > 0 {
		tree := seedSubtree{Depth: line.Subtree.Depth, Size: line.Subtree.Size}
		if tree.Size < line.Children+max(tree.Depth-1, 0) || (tree.Depth == 1 && tree.Size > line.Children) || tree.Depth < 1 || tree.Depth > 32 {
			b.adjust("subtree")
			tree.Depth = min(max(tree.Depth, 1), 32)
			if tree.Size > line.Children && tree.Depth == 1 {
				tree.Depth = 2
			}
			tree.Size = max(tree.Size, line.Children+tree.Depth-1)
		}
		if line.Children == 0 {
			b.adjust("subtree without children")
			tree = seedSubtree{}
		}
		if tree != (seedSubtree{}) {
			shape.Subtree = &tree
		}
	}
	switch line.Claim {
	case "session":
		shape.Claim = &seedClaim{Kind: "session", Holder: "session-" + strconv.Itoa(b.ph.next("session"))}
	case "person":
		shape.Claim = &seedClaim{Kind: "person", Holder: "person-" + strconv.Itoa(b.ph.next("claim person"))}
	}
	if line.Routed {
		shape.Route = "route-" + strconv.Itoa(b.ph.next("route"))
	}
	s := line.Shape
	shape.CitingDocuments, shape.BlockRelations, shape.CurrentRelations = s.CitingDocuments, s.BlockRelations, s.CurrentRelations
	shape.TupleRows, shape.DocumentMentions = s.TupleRows, s.DocumentMentions
	shape.Comments, shape.Messages, shape.Asks = s.Comments, s.Messages, s.Asks
	if shape.TupleRows < shape.BlockRelations {
		b.adjust("tuple rows below block relations")
		shape.TupleRows = shape.BlockRelations
	}
	if shape.CurrentRelations > shape.BlockRelations {
		b.adjust("current relations above block relations")
		shape.CurrentRelations = shape.BlockRelations
	}
	if shape.CitingDocuments > shape.BlockRelations {
		b.adjust("citing documents above block relations")
		shape.CitingDocuments = shape.BlockRelations
	}
	if limit := min(shape.CitingDocuments, shape.CurrentRelations); shape.DocumentMentions > limit {
		b.adjust("document mentions above the citing documents with a current block")
		shape.DocumentMentions = limit
	}
	for _, links := range []*seedItemLinks{&shape.Comments, &shape.Messages, &shape.Asks} {
		if links.Items == 0 && links.Links > 0 {
			b.adjust("item links with no item")
			links.Links = 0
		}
	}
	sort.SliceStable(known, func(i, j int) bool {
		return artifactOrder(b.census.artifacts[known[i]].row, b.census.artifacts[known[j]].row)
	})
	for _, id := range known {
		shape.Artifacts = append(shape.Artifacts, b.knownArtifact(b.census.artifacts[id]))
	}
	shape.Artifacts = append(shape.Artifacts, b.restArtifacts(line, shape.Artifacts)...)
	return shape
}

// artifactOrder orders artifacts by their created_at, then their id.
func artifactOrder(x, y censusArtifactRow) bool {
	switch {
	case x.CreatedAt != nil && y.CreatedAt != nil && !x.CreatedAt.Equal(*y.CreatedAt):
		return x.CreatedAt.Before(*y.CreatedAt)
	default:
		return x.ID < y.ID
	}
}

// knownArtifact is one known artifact as the shape file holds it, under its placeholders, its
// reads within its history, its bytes at least theirs; and it is taken, so no other shape holds it.
func (b *shapesBuild) knownArtifact(known *knownArtifact) seedArtifact {
	b.placed[known.row.ID] = true
	row := known.row
	ph := b.ph.artifact(row.ID)
	a := seedArtifact{
		Name: ph.Name, Filename: ph.Filename, Kind: row.Kind, Primary: row.Primary && row.Kind == "doc" && row.OwnerKind == "issue",
		CreatedAt: row.CreatedAt, Versions: row.Versions, Newest: row.Newest, Bytes: row.Bytes,
	}
	if row.Kind == "doc" && row.OwnerKind == "issue" {
		if row.Role != nil {
			a.Role = *row.Role
		} else {
			a.Role = model.RoleOfDocumentSlug(row.Slug)
		}
	}
	if a.Newest < a.Versions {
		b.adjust("newest below the version count")
		a.Newest = a.Versions
	}
	var read int64
	for _, number := range slices.Sorted(maps.Keys(known.reads)) {
		r := known.reads[number]
		first := a.Newest - a.Versions + 1
		switch {
		case number > a.Newest:
			b.adjust("a read above the newest version")
			a.Newest, a.Versions = number, a.Versions+number-a.Newest
		case number < first:
			b.adjust("a read below the first version")
			a.Versions += first - number
		}
		if r.Representation == "markdown" && a.Kind != "doc" {
			b.adjust("markdown of a file")
			r.Representation = "bytes"
		}
		if r.Served && r.Representation == "bytes" && r.Source == "none" {
			b.adjust("a served version whose bytes are nowhere")
			r.Served = false
		}
		if r.Served && r.Representation == "bytes" && r.Bytes > 25<<20 {
			b.adjust("a served version past the store's size")
			r.Served = false
		}
		read += r.Bytes
		a.Reads = append(a.Reads, r)
	}
	if a.Newest == a.Versions {
		a.Newest = 0
	}
	switch {
	case len(a.Reads) == a.Versions && a.Bytes != read:
		b.adjust("bytes not the sum of every version read")
		a.Bytes = read
	case a.Bytes < read:
		b.adjust("bytes below the versions read")
		a.Bytes = read
	}
	for _, r := range a.Reads {
		if r.Representation == "bytes" {
			a.Mime, a.Source = r.Mime, cmpOrString(r.Source, "object")
			if a.Source == "none" {
				a.Source = "object"
			}
		}
	}
	return a
}

func cmpOrString(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

// restArtifacts is the artifacts an issue line's counts leave beside the known ones: of each
// kind, the count less the known ones', holding the versions less theirs and the bytes less
// theirs (the census's mean of each kind times its versions). A kind's versions are dealt one to
// each artifact and the rest one at a time, but for documents, whose largest_versions less the
// known documents' versions go to the first ones. The first of the documents, the deepest, is the
// issue's primary document where no known one is.
func (b *shapesBuild) restArtifacts(line shapesCensusLine, known []seedArtifact) []seedArtifact {
	var rest []seedArtifact
	primary := slices.ContainsFunc(known, func(a seedArtifact) bool { return a.Primary })
	for _, kind := range []struct {
		name     string
		count    int
		versions int
		bytes    int64
	}{
		{"doc", line.Documents.Count, line.Documents.Versions,
			meanTimes(line.Documents.MeanMarkdown, line.Documents.MarkdownVersions) + meanTimes(line.Documents.MeanBytes, line.Documents.BytesVersions)},
		{"file", line.Files.Count, line.Files.Versions, meanTimes(line.Files.Mean, line.Files.Versions)},
		{"image", line.Images.Count, line.Images.Versions, meanTimes(line.Images.Mean, line.Images.Versions)},
	} {
		count, versions, bytes := kind.count, kind.versions, kind.bytes
		var largest []int
		if kind.name == "doc" {
			largest = slices.Clone(line.LargestVersions)
		}
		for _, a := range known {
			if a.Kind != kind.name {
				continue
			}
			count, versions, bytes = count-1, versions-a.Versions, bytes-a.Bytes
			if at := slices.Index(largest, a.Versions); at >= 0 {
				largest = slices.Delete(largest, at, at+1)
			}
		}
		if count < 0 {
			b.adjust("known artifacts above the issue's count")
			count = 0
		}
		if count == 0 {
			if versions != 0 || bytes > 0 {
				b.adjust("versions or bytes the known artifacts leave to no artifact")
			}
			continue
		}
		if versions < 0 {
			b.adjust("known versions above the issue's count")
			versions = 0
		}
		if bytes < 0 {
			b.adjust("known bytes above the issue's")
			bytes = 0
		}
		largest = largest[:min(len(largest), count)]
		taken := 0
		for _, v := range largest {
			taken += v
		}
		if taken > versions {
			b.adjust("largest versions above the versions left")
			largest, taken = nil, 0
		}
		dealt := make([]int, count)
		spread := versions - taken
		for index := range dealt {
			if index < len(largest) {
				dealt[index] = largest[index]
			}
		}
		others := count - len(largest)
		if others > 0 {
			for index := len(largest); index < count; index++ {
				place := index - len(largest)
				dealt[index] = spread / others
				if place < spread%others {
					dealt[index]++
				}
			}
		} else if spread > 0 {
			b.adjust("versions left to no document past the largest")
			dealt[count-1] += spread
		}
		for index, n := range dealt {
			number := b.ph.next("artifact")
			ph := placeholderArtifact(number, kind.name, restFilename(kind.name))
			a := seedArtifact{Name: ph.Name, Filename: ph.Filename, Kind: kind.name, Versions: n, CreatedAt: line.CreatedAt}
			if versions > 0 {
				a.Bytes = bytes * int64(n) / int64(versions)
			}
			if kind.name == "doc" && index == 0 && !primary && n > 0 {
				a.Primary, primary = true, true
			}
			rest = append(rest, a)
		}
	}
	return rest
}

// restFilename is the production filename a made artifact of kind takes its extension from.
func restFilename(kind string) string {
	if kind == "image" {
		return "image.png"
	}
	return ""
}

// meanTimes is the census's mean size times versions, 0 where it gives no mean.
func meanTimes(mean *float64, versions int) int64 {
	if mean == nil {
		return 0
	}
	return int64(*mean * float64(versions))
}

// markTextTargets marks each document writes.json writes the newest version of through the
// stack's API, its text targets' and each coverage target's spec, so the SQL seed writes every
// version of it but that newest; and sets on each served JSON file version the gzip size the
// capture measured. A document writes.json names at a newest other than the shape's is refused.
//
// An issue document's newest version holding ask blocks makes an open ask of each when the
// writes upload it (docs' createAskBlock), which the census counted among the issue's asks; so
// the issue's shape seeds that many open asks fewer, as far as its open count goes, and
// adjustments counts each ask block beyond it.
func markTextTargets(shapes []seedShape, writes writesFile) (map[string]int, error) {
	adjustments := map[string]int{}
	type ref struct{ ownerKind, owner, name string }
	at := map[ref]*seedArtifact{}
	primary := map[string]*seedArtifact{}
	issues := map[string]*seedShape{}
	for s := range shapes {
		if shapes[s].Key != "" {
			issues[shapes[s].Key] = &shapes[s]
		}
		for a := range shapes[s].Artifacts {
			artifact := &shapes[s].Artifacts[a]
			kind, owner := artifact.OwnerKind, artifact.Owner
			if kind == "" {
				kind, owner = "issue", shapes[s].Key
			}
			at[ref{kind, owner, artifact.Name}] = artifact
			if artifact.Primary {
				primary[owner] = artifact
			}
		}
	}
	for _, d := range writes.Documents {
		artifact := at[ref{d.OwnerKind, d.Owner, d.Artifact}]
		if artifact == nil {
			return nil, fmt.Errorf("writes.json writes %s of %s %s, which no shape holds", d.Artifact, d.OwnerKind, d.Owner)
		}
		if artifact.Kind != "doc" || d.Newest.Number != artifact.newest() {
			return nil, fmt.Errorf("writes.json writes version %d of %s of %s %s, a %s whose newest version is %d",
				d.Newest.Number, d.Artifact, d.OwnerKind, d.Owner, artifact.Kind, artifact.newest())
		}
		artifact.TextTarget = true
		if shape := issues[d.Owner]; d.OwnerKind == "issue" && shape != nil {
			for _, block := range d.Newest.Blocks {
				if block.Type != "ask" {
					continue
				}
				if shape.OpenAsks > 0 {
					shape.OpenAsks--
				} else {
					adjustments["an uploaded ask block beyond the issue's open asks (an open ask more than the census)"]++
				}
			}
		}
	}
	for _, c := range writes.Coverage {
		if spec := primary[c.Issue]; spec != nil && spec.Versions > 0 && len(c.Requirements) > 0 {
			spec.TextTarget = true
		}
	}
	for _, f := range writes.Files {
		artifact := at[ref{f.OwnerKind, f.Owner, f.Artifact}]
		if artifact == nil {
			return nil, fmt.Errorf("writes.json measures %s of %s %s, which no shape holds", f.Artifact, f.OwnerKind, f.Owner)
		}
		held := false
		for r := range artifact.Reads {
			if artifact.Reads[r].Number == f.Number {
				artifact.Reads[r].GzipBytes, held = f.GzipBytes, true
			}
		}
		if !held {
			return nil, fmt.Errorf("writes.json measures version %d of %s, which no read of the census names", f.Number, f.Artifact)
		}
	}
	return adjustments, nil
}

// censusFiles is -census, given once for each census file.
type censusFiles []string

func (c *censusFiles) String() string     { return strings.Join(*c, ",") }
func (c *censusFiles) Set(v string) error { *c = append(*c, v); return nil }

// runIssueReadsShapes is loadgen issue-reads-shapes.
func runIssueReadsShapes(args []string) error {
	fs := flag.NewFlagSet("issue-reads-shapes", flag.ExitOnError)
	var census censusFiles
	fs.Var(&census, "census", "a census file (census.sh's JSON lines); give it once for each, every target named twice read once")
	mapOut := fs.String("map-out", "", "map.json: each production name and its placeholder, read where it exists (the rates' map) and written back; never committed")
	shapesOut := fs.String("shapes-out", "", "the shape file seed-issue-shape seeds (ISSUE_SHAPE_FILE)")
	textTargets := fs.String("text-targets", "", "writes.json (loadgen issue-reads-capture-writes): the documents whose newest version the run writes through the API, and the gzip size of each served JSON file version")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if len(census) == 0 || *mapOut == "" || *shapesOut == "" {
		return errors.New("-census, -map-out and -shapes-out are required")
	}
	read, placeholderCensus, err := readShapesCensus(census)
	if err != nil {
		return err
	}
	if read.failed > 0 {
		return fmt.Errorf("the census holds %d error lines, batches whose targets it did not answer", read.failed)
	}
	ph, err := readPlaceholders(*mapOut, placeholderCensus)
	if err != nil {
		return err
	}
	shapes, adjustments := buildShapes(read, ph)
	if *textTargets != "" {
		var writes writesFile
		if err := readJSONFile(*textTargets, &writes); err != nil {
			return err
		}
		marked, err := markTextTargets(shapes, writes)
		if err != nil {
			return err
		}
		for kind, count := range marked {
			adjustments[kind] += count
		}
	}
	if err := writeJSONOut(*mapOut, ph, true); err != nil {
		return err
	}
	if err := writeJSONOut(*shapesOut, shapes, false); err != nil {
		return err
	}
	summary := shapesSummary(shapes)
	fmt.Printf("issue-reads-shapes: %d shapes (%d issues), %d artifacts, %d versions, %d bytes; %d served versions (%d bytes), %d text targets\n",
		len(shapes), summary.issues, summary.artifacts, summary.versions, summary.bytes, summary.served, summary.servedBytes, summary.textTargets)
	for _, kind := range slices.Sorted(maps.Keys(adjustments)) {
		fmt.Printf("adjusted %5d: %s\n", adjustments[kind], kind)
	}
	return nil
}

type shapeTotals struct {
	issues, artifacts, versions, served, textTargets int
	bytes, servedBytes                               int64
}

func shapesSummary(shapes []seedShape) shapeTotals {
	var t shapeTotals
	for _, shape := range shapes {
		if shape.Key != "" {
			t.issues++
		}
		for _, a := range shape.Artifacts {
			t.artifacts++
			t.versions += a.Versions
			t.bytes += a.Bytes
			if a.TextTarget {
				t.textTargets++
			}
			for _, r := range a.Reads {
				if r.Served {
					t.served++
					t.servedBytes += r.Bytes
				}
			}
		}
	}
	return t
}

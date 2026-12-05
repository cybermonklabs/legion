package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
	Source         string         `json:"source"`
	Key            string         `json:"key,omitempty"`
	SourcesProject string         `json:"sources_project,omitempty"`
	CreatedAt      *time.Time     `json:"created_at,omitempty"`
	Artifacts      []seedArtifact `json:"artifacts,omitempty"`
	Children       int            `json:"children,omitempty"`
	Subtree        *seedSubtree   `json:"subtree,omitempty"`
	BlockedIssues  int            `json:"blocked_issues,omitempty"`
	OpenAsks       int            `json:"open_asks,omitempty"`
	AnsweredAsks   int            `json:"answered_asks,omitempty"`
	ResolvedAsks   int            `json:"resolved_asks,omitempty"`
	OwnComments    int            `json:"own_comments,omitempty"`
	// CensusOpenAsks is the census line's own count of open asks, which markTextTargets leaves as
	// it is while it takes from OpenAsks the open ask blocks the writes' uploads make again: the
	// read-back holds production's open asks to the census alone (movedCensus.issueMoved).
	CensusOpenAsks   *int          `json:"census_open_asks,omitempty"`
	Claim            *seedClaim    `json:"claim,omitempty"`
	Route            string        `json:"route,omitempty"`
	CitingDocuments  int           `json:"citing_documents,omitempty"`
	BlockRelations   int           `json:"block_relations,omitempty"`
	CurrentRelations int           `json:"current_relations,omitempty"`
	TupleRows        int           `json:"tuple_rows,omitempty"`
	DocumentMentions int           `json:"document_mentions,omitempty"`
	Comments         seedItemLinks `json:"comments,omitzero"`
	Messages         seedItemLinks `json:"messages,omitzero"`
	Asks             seedItemLinks `json:"asks,omitzero"`
	// Facts is the census's issue facts (the facts contract,
	// dispatch://INFRA-7290/artifact/facts-contract-md, §4), where its line gives them.
	Facts *seedIssueFacts `json:"facts,omitempty"`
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
	// Facts is the census's facts of the artifact, less the versions a read names with its own
	// (netReads), where the census gives them.
	Facts *seedArtifactFacts `json:"facts,omitempty"`
	// BlockAsks is, for a document the writes upload, the census ask group takeBlockAsks took for
	// each ask block of its newest version, in document order, null for a block it took none for,
	// and none where it took no group: the writes give that block its group's options, multiple and
	// urgency (askOptioned), and its ask the group's author, edit and replies (writeBlockAskFacts).
	// The seed writes nothing of it.
	BlockAsks []*seedAskGroup `json:"block_asks,omitempty"`
}

type seedRead struct {
	Number         int    `json:"number"`
	Representation string `json:"representation"`
	Mime           string `json:"mime,omitempty"`
	Bytes          int64  `json:"bytes"`
	Source         string `json:"source,omitempty"`
	Served         bool   `json:"served,omitempty"`
	GzipBytes      int64  `json:"gzip_bytes,omitempty"`
	// Authors, Summary, Named and StoredMime are the version's own facts where the census read
	// them, or the writes capture did (markTextTargets): then authors (null where the stored authors
	// is no array), summary and named are all given, and stored_mime where the mime column is not
	// null. A read without them gives none. A read the seed does not serve may be there for its own
	// facts alone, of the size and representation the seed gives its version (takeListedFacts).
	Authors    *[]actor `json:"authors,omitempty"`
	Summary    *bool    `json:"summary,omitempty"`
	Named      *bool    `json:"named,omitempty"`
	StoredMime *string  `json:"stored_mime,omitempty"`
}

// seedIssueFacts is a shape's facts (seed IssueFacts): the census line's facts, each signature an
// actor (materialiseIssueFacts), the claim's actor named by the shape's claim holder, and no
// artifacts, each of which carries its own. markTextTargets takes from Asks the asks the writes'
// uploads make again.
type seedIssueFacts struct {
	issueFacts
	CreatedBy actor            `json:"created_by"`
	Claim     *seedFactsClaim  `json:"claim"`
	Children  []seedChildGroup `json:"children"`
	Asks      []seedAskGroup   `json:"asks"`
}

type seedFactsClaim struct {
	Actor  actor   `json:"actor"`
	Holder *string `json:"holder"`
}

type seedChildGroup struct {
	childGroupFacts
	Claim actor `json:"claim"`
}

type seedAskGroup struct {
	askGroupFacts
	Author    actor `json:"author"`
	LastReply actor `json:"last_reply"`
}

// seedArtifactFacts is an artifact's facts (seed ArtifactFacts), each signature an actor
// (materialiseArtifactFacts): an authors group holds one list of actors for its n versions.
type seedArtifactFacts struct {
	CreatedBy actor              `json:"created_by"`
	Authors   []seedAuthorsGroup `json:"authors"`
	versionFacts
	Approval *seedApproval `json:"approval"`
}

type seedAuthorsGroup struct {
	N       int     `json:"n"`
	Authors []actor `json:"authors"`
}

type seedApproval struct {
	Reviews int                  `json:"reviews"`
	Latest  *seedReview          `json:"latest"`
	Request *seedApprovalRequest `json:"request"`
}

type seedReview struct {
	reviewFacts
	Actor actor `json:"actor"`
}

type seedApprovalRequest struct {
	approvalRequestFacts
	Author actor `json:"author"`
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
		// The version's own facts (the facts contract, §3), which a census without facts does
		// not give: summary then never null for a version that exists.
		Authors    authorsSignature `json:"authors"`
		Summary    *bool            `json:"summary"`
		Named      bool             `json:"named"`
		StoredMime *string          `json:"stored_mime"`
	} `json:"version_reads"`
	Project string            `json:"project"`
	Session string            `json:"session"`
	After   json.RawMessage   `json:"after"`
	Members []json.RawMessage `json:"members"`
	// Facts is an issue line's facts (the facts contract, §2), nil in a census without them.
	Facts *censusIssueFacts `json:"facts"`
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
	// Facts is the artifact's facts (the facts contract, §3), nil in a census without them.
	Facts *censusArtifactFacts `json:"facts"`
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
	Facts *censusArtifactFacts `json:"facts"`
}

// knownArtifact is one artifact as every line of the census that names it gives it, merged:
// where it came from first (where), its own facts, each version read one by one, and the own
// facts of each version an artifact line read with them (readFacts).
type knownArtifact struct {
	row       censusArtifactRow
	where     string
	reads     map[int]seedRead
	readFacts map[int]censusReadFacts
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
				_ = f.Close()
				return nil, nil, fmt.Errorf("%s line %d: %w", path, n, err)
			}
			if err := census.add([]byte(text), fmt.Sprintf("%s line %d", filepath.Base(path), n)); err != nil {
				_ = f.Close()
				return nil, nil, fmt.Errorf("%s line %d: %w", path, n, err)
			}
		}
		err = sc.Err()
		_ = f.Close()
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
		// The artifact line's own facts stand over a page's, which names no primary (and in a
		// census without facts no role).
		known.row.Primary, known.row.Role = line.Artifact.Primary, line.Artifact.Role
		for _, r := range line.VersionReads {
			if !r.Exists {
				continue
			}
			known.reads[r.Number] = seedRead{Number: r.Number, Representation: r.Representation, Mime: r.Mime,
				Bytes: r.Bytes, Source: r.Source, Served: true}
			if r.Summary != nil {
				known.readFacts[r.Number] = censusReadFacts{authors: r.Authors, summary: *r.Summary, named: r.Named, storedMime: r.StoredMime}
			}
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
				OwnerKind: "session", Owner: line.Session, CreatedAt: member.CreatedAt, Versions: len(member.Versions), Facts: member.Facts}
			for _, v := range member.Versions {
				row.Bytes += v.Bytes
				row.Newest = max(row.Newest, v.Number)
			}
			known := c.know(row, where)
			// Every version of a session's file is read (the session's version route, a read of
			// the run), so each is served where the store can serve its bytes (storeServes), as a
			// version an artifact line reads is: the seed then writes its bytes, not a row whose
			// object is missing from the file store.
			for _, v := range member.Versions {
				if _, held := known.reads[v.Number]; !held {
					known.reads[v.Number] = seedRead{Number: v.Number, Representation: v.Representation, Mime: v.Mime,
						Bytes: v.Bytes, Source: v.Source, Served: storeServes(v.Representation, v.Source, v.Bytes)}
				}
			}
			group.ids = append(group.ids, member.ID)
		}
		c.lines = append(c.lines, group)
	}
	return nil
}

// know records an artifact the census names, the first line's facts standing (the first line that
// gives the artifact's facts, for those), and answers it.
func (c *shapesCensus) know(row censusArtifactRow, where string) *knownArtifact {
	if known, held := c.artifacts[row.ID]; held {
		if known.row.Facts == nil {
			known.row.Facts = row.Facts
		}
		return known
	}
	known := &knownArtifact{row: row, where: where, reads: map[int]seedRead{}, readFacts: map[int]censusReadFacts{}}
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
	owned := census.ownedArtifacts()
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
			a := b.knownArtifact(known, nil)
			a.OwnerKind, a.Owner = known.row.OwnerKind, b.ph.ownerPlaceholder(ownerRef{ownerKind: known.row.OwnerKind, owner: known.row.Owner})
			shape.Artifacts = append(shape.Artifacts, a)
		}
		if len(shape.Artifacts) > 0 {
			b.shapes = append(b.shapes, shape)
		}
	}
	return b.shapes, b.adjustments
}

// ownedArtifacts is the ids of the artifacts the census names one by one that an issue line of it
// owns, by the issue's key, in census order.
func (c *shapesCensus) ownedArtifacts() map[string][]string {
	owned := map[string][]string{}
	for _, id := range c.order {
		known := c.artifacts[id]
		if known.row.OwnerKind == "issue" && c.issueKeys[known.row.Owner] {
			owned[known.row.Owner] = append(owned[known.row.Owner], id)
		}
	}
	return owned
}

// knowMadeArtifacts adds to the census each artifact the shapes make of an issue line's counts
// (restArtifacts) that took an entry of the line's facts naming a production id the census does
// not know and the map holds (as restArtifacts records it), as the census would know it: of its
// kind, owned by the issue, primary where its shape's is, of its shape's versions and newest, and
// read nowhere. So the writes capture resolves the id as it resolves a known artifact's
// (placeholderOf, captureNames): a v2 list's include=text form that lists the issue's primary
// document the builder made names that id. The shapes are built on a copy of ph, which stays as
// issue-reads-shapes wrote it. It answers how many it added.
func (c *shapesCensus) knowMadeArtifacts(ph *placeholders) int {
	b := &shapesBuild{census: c, ph: ph.clone(), placed: map[string]bool{}, adjustments: map[string]int{}}
	owned := c.ownedArtifacts()
	var found []*knownArtifact
	for _, line := range c.issues {
		ids := map[string]string{}
		for _, e := range factsArtifacts(line) {
			if held, ok := ph.Artifacts[e.ID]; ok && c.artifacts[e.ID] == nil {
				ids[held.Name] = e.ID
			}
		}
		if len(ids) == 0 {
			continue
		}
		for _, a := range b.issueShape(line, owned[line.Key]).Artifacts {
			if id, made := ids[a.Name]; made {
				found = append(found, &knownArtifact{row: censusArtifactRow{ID: id, Kind: a.Kind, Primary: a.Primary,
					OwnerKind: "issue", Owner: line.Key, CreatedAt: a.CreatedAt, Versions: a.Versions, Newest: a.newest(), Bytes: a.Bytes},
					where: "made of the census's issue line " + line.Key, reads: map[int]seedRead{}, readFacts: map[int]censusReadFacts{}})
			}
		}
	}
	for _, known := range found {
		c.artifacts[known.row.ID] = known
	}
	return len(found)
}

// factsArtifacts is the artifacts an issue line's facts name, none for a line without facts.
func factsArtifacts(line shapesCensusLine) []censusIssueArtifact {
	if line.Facts == nil {
		return nil
	}
	return line.Facts.Artifacts
}

// clone is a copy of p whose maps are its own, so a build on it (knowMadeArtifacts) leaves p as it
// is.
func (p *placeholders) clone() *placeholders {
	c := *p
	c.Projects, c.Issues, c.Sessions, c.Refs = maps.Clone(p.Projects), maps.Clone(p.Issues), maps.Clone(p.Sessions), maps.Clone(p.Refs)
	c.Blocks, c.Addresses, c.UserAgents = maps.Clone(p.Blocks), maps.Clone(p.Addresses), maps.Clone(p.UserAgents)
	c.Artifacts, c.Identities, c.Next = maps.Clone(p.Artifacts), maps.Clone(p.Identities), maps.Clone(p.Next)
	return &c
}

// adjust counts one adjustment of kind.
func (b *shapesBuild) adjust(kind string) { b.adjustments[kind]++ }

// actorNumber is the next materialised actor's placeholder number (materialiseActor).
func (b *shapesBuild) actorNumber() int { return b.ph.next("actor") }

// issueShape is one issue line's shape: its counts and its facts, and its artifacts, the known
// ones (known, production ids) and those its counts leave (restArtifacts). A known artifact takes
// the facts of its own census row, else those the issue line's facts give of its id; a made one
// takes those of the line's other artifacts.
func (b *shapesBuild) issueShape(line shapesCensusLine, known []string) seedShape {
	key := b.ph.issue(line.Key)
	shape := seedShape{
		Source: "census issue line", Key: key, SourcesProject: sourcesProject, CreatedAt: line.CreatedAt,
		Children: line.Children, BlockedIssues: line.Blocks,
		OpenAsks: line.Asks.Open, AnsweredAsks: line.Asks.Answered, ResolvedAsks: line.Asks.Resolved, CensusOpenAsks: new(line.Asks.Open),
		OwnComments: line.Comments,
	}
	if line.Children > 0 || line.Subtree.Size > 0 {
		tree := seedSubtree{Depth: line.Subtree.Depth, Size: line.Subtree.Size}
		if tree.Size < line.Children+max(tree.Depth-1, 0) || (tree.Depth == 1 && tree.Size > line.Children) || tree.Depth < 1 || tree.Depth > refs.IssueDepthCap {
			b.adjust("subtree")
			tree.Depth = min(max(tree.Depth, 1), refs.IssueDepthCap)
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
	if line.Facts != nil {
		shape.Facts = materialiseIssueFacts(*line.Facts, b.actorNumber)
		// The claim's actor is the shape's claim holder, whom the route roster names.
		switch claim := shape.Facts.Claim; {
		case (claim == nil) != (shape.Claim == nil):
			b.adjust("a claim the issue's facts and its counts disagree on")
		case claim != nil:
			if _, named := claim.Actor["id"].(string); named {
				claim.Actor["id"] = shape.Claim.Holder
			}
		}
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
	entries := factsArtifacts(line)
	entryOf := make(map[string]int, len(entries))
	for at, e := range entries {
		entryOf[e.ID] = at
	}
	taken := make([]bool, len(entries))
	for _, id := range known {
		var facts *censusArtifactFacts
		if at, held := entryOf[id]; held {
			facts, taken[at] = entries[at].Facts, true
		}
		shape.Artifacts = append(shape.Artifacts, b.knownArtifact(b.census.artifacts[id], facts))
	}
	var left []censusIssueArtifact
	for at, e := range entries {
		if !taken[at] {
			left = append(left, e)
		}
	}
	shape.Artifacts = append(shape.Artifacts, b.restArtifacts(line, shape.Artifacts, left)...)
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
// reads within its history, its bytes at least theirs, each read's own facts where the census
// gives them, and the facts of its census row, else entry (the issue line's of its id), less its
// reads (netReads); and it is taken, so no other shape holds it.
func (b *shapesBuild) knownArtifact(known *knownArtifact, entry *censusArtifactFacts) seedArtifact {
	b.placed[known.row.ID] = true
	row := known.row
	ph := b.ph.artifact(row.ID)
	a := seedArtifact{
		Name: ph.Name, Filename: ph.Filename, Kind: row.Kind, Primary: row.Primary && row.Kind == "doc" && row.OwnerKind == "issue",
		CreatedAt: row.CreatedAt, Versions: row.Versions, Newest: row.Newest, Bytes: row.Bytes,
	}
	// The role is the row's own, null included: an issue read answers the column (a document a
	// rolling deploy left with no role, such as a decisions-md of 2026-11, answers role null though
	// the role predicates take it by its slug, api's documentRolePredicate), and a seeded slug is a
	// placeholder, so a role taken from the slug would answer one production does not.
	if row.Kind == "doc" && row.OwnerKind == "issue" && row.Role != nil {
		a.Role = *row.Role
	}
	if a.Newest < a.Versions {
		b.adjust("newest below the version count")
		a.Newest = a.Versions
	}
	for _, number := range slices.Sorted(maps.Keys(known.reads)) {
		r := withinHistory(&a, known.reads[number], b.adjust)
		if own, held := known.readFacts[number]; held {
			authors := materialiseAuthors(own.authors, b.actorNumber)
			r.Authors, r.Summary, r.Named, r.StoredMime = &authors, &own.summary, &own.named, own.storedMime
		}
		a.Reads = append(a.Reads, r)
	}
	settleReads(&a, b.adjust)
	if facts := cmp.Or(row.Facts, entry); facts != nil {
		a.Facts = materialiseArtifactFacts(b.netReads(*facts, a.Reads, known.readFacts), b.actorNumber)
	}
	return a
}

// withinHistory is r, a read of a, as the shape holds it, a's history made to hold it: a read
// above the newest version raises the newest and the version count with it, and one below the
// first version raises the count; Markdown of a file is bytes; and a served version whose bytes
// are nowhere or past the store's size is not served (storeServes). Each is an adjustment. a.Newest
// is the newest version itself (never 0) while its reads are placed; settleReads then sets it.
func withinHistory(a *seedArtifact, r seedRead, adjust func(kind string)) seedRead {
	first := a.Newest - a.Versions + 1
	switch {
	case r.Number > a.Newest:
		adjust("a read above the newest version")
		a.Newest, a.Versions = r.Number, a.Versions+r.Number-a.Newest
	case r.Number < first:
		adjust("a read below the first version")
		a.Versions += first - r.Number
	}
	if r.Representation == "markdown" && a.Kind != "doc" {
		adjust("markdown of a file")
		r.Representation = "bytes"
	}
	if r.Served && r.Representation == "bytes" && r.Source == "none" {
		adjust("a served version whose bytes are nowhere")
		r.Served = false
	}
	if r.Served && r.Representation == "bytes" && r.Bytes > storeMaxObjectSize {
		adjust("a served version past the store's size")
		r.Served = false
	}
	return r
}

// settleReads sets what a's reads decide, once withinHistory placed them: its newest, 0 where it
// is its version count; its bytes, the sum of its reads' where it reads every version and at least
// that sum otherwise, each change an adjustment; and the mime and the source of its versions
// stored as bytes that no read names, those of its last read stored as bytes.
func settleReads(a *seedArtifact, adjust func(kind string)) {
	if a.Newest == a.Versions {
		a.Newest = 0
	}
	var read int64
	for _, r := range a.Reads {
		read += r.Bytes
	}
	switch {
	case len(a.Reads) == a.Versions && a.Bytes != read:
		adjust("bytes not the sum of every version read")
		a.Bytes = read
	case a.Bytes < read:
		adjust("bytes below the versions read")
		a.Bytes = read
	}
	for _, r := range a.Reads {
		if r.Representation == "bytes" {
			a.Mime, a.Source = r.Mime, cmp.Or(r.Source, "object")
			if a.Source == "none" {
				a.Source = "object"
			}
		}
	}
}

// storeMaxObjectSize is the file store's cap, files.MaxObjectSize, a package loadgen does not
// import: it would build the file store's AWS and GCS clients into loadgen for one constant.
const storeMaxObjectSize = 25 << 20

// storeServes says a version of the representation, source and size can be served: a Markdown
// version, or bytes somewhere (a row or an object) within the store's cap (storeMaxObjectSize),
// as knownArtifact holds each served read.
func storeServes(representation, source string, bytes int64) bool {
	return representation != "bytes" || source != "none" && bytes <= storeMaxObjectSize
}

// netReads is an artifact's facts less the versions its reads name with their own facts (the
// facts contract, §5, Versions), whose own facts the seed writes: each such read's authors out of
// the group of its signature, its summary and its name out of the counts, and its mime out of the
// Markdown versions' count or the group of its mime among the versions stored as bytes. So the
// facts describe the versions no read names, which the seed deals them over. A read the facts
// hold no room for is an adjustment.
func (b *shapesBuild) netReads(facts censusArtifactFacts, reads []seedRead, own map[int]censusReadFacts) censusArtifactFacts {
	facts.Authors, facts.Mimes = slices.Clone(facts.Authors), slices.Clone(facts.Mimes)
	for _, r := range reads {
		f, held := own[r.Number]
		if !held {
			continue
		}
		if at := slices.IndexFunc(facts.Authors, func(g censusAuthorsGroup) bool { return reflect.DeepEqual(g.Sig, f.authors) }); at < 0 {
			b.adjust("a read's authors in no authors group of its artifact's facts")
		} else if facts.Authors[at].N--; facts.Authors[at].N <= 0 {
			facts.Authors = slices.Delete(facts.Authors, at, at+1)
		}
		facts.netRead(r.Representation, f, b.adjust)
	}
	return facts
}

// netRead takes one read's own facts out of v's counts, as netReads does: its summary and its name
// out of the counts, and its mime out of the Markdown versions' count or the group of its mime
// among the versions stored as bytes, which it deletes where none is left. A read the counts hold
// no room for is an adjustment.
func (v *versionFacts) netRead(representation string, own censusReadFacts, adjust func(kind string)) {
	for _, count := range []struct {
		holds bool
		n     *int
		what  string
	}{
		{own.summary, &v.Summaries, "summary"},
		{own.named, &v.Named, "name"},
		{representation == "markdown" && own.storedMime != nil, &v.MarkdownMimes, "Markdown mime"},
	} {
		switch {
		case !count.holds:
		case *count.n > 0:
			*count.n--
		default:
			adjust("a read's " + count.what + " beyond its artifact's facts")
		}
	}
	if representation != "bytes" {
		return
	}
	if at := slices.IndexFunc(v.Mimes, func(g mimeGroup) bool {
		return (g.Mime == nil) == (own.storedMime == nil) && (g.Mime == nil || *g.Mime == *own.storedMime)
	}); at < 0 {
		adjust("a read's mime in no mime group of its artifact's facts")
	} else if v.Mimes[at].N--; v.Mimes[at].N <= 0 {
		v.Mimes = slices.Delete(v.Mimes, at, at+1)
	}
}

// takeOwnFacts makes f, a version's own facts the writes capture read (writes.json), the own facts
// of r, a read of a, its authors materialised and numbered by next, and takes them out of a's facts
// as netReads takes a census read's (the facts contract,
// dispatch://INFRA-7290/artifact/facts-contract-md §5, Versions): its authors out of the group of
// their signature, the rest out of the counts (netRead). So the seed writes r's version with them,
// and deals a's facts over the versions no read names. An artifact whose census gives no facts
// takes none, an adjustment: the seed writes its versions as it writes them without facts.
func takeOwnFacts(a *seedArtifact, r *seedRead, f writesVersionFacts, next func() int, adjust func(kind string)) {
	if a.Facts == nil {
		adjust("a version's own facts the capture read, of an artifact whose census gives no facts (left out)")
		return
	}
	authors := materialiseAuthors(f.Authors, next)
	summary, named := f.Summary, f.Named
	r.Authors, r.Summary, r.Named, r.StoredMime = &authors, &summary, &named, f.StoredMime
	facts := a.Facts
	if at := slices.IndexFunc(facts.Authors, func(g seedAuthorsGroup) bool { return reflect.DeepEqual(authorsSignatureOf(g.Authors), f.Authors) }); at < 0 {
		adjust("a read's authors in no authors group of its artifact's facts")
	} else if facts.Authors[at].N--; facts.Authors[at].N <= 0 {
		facts.Authors = slices.Delete(facts.Authors, at, at+1)
	}
	// The groups may be the census's own (a made artifact's facts are its entry's, materialised).
	facts.Mimes = slices.Clone(facts.Mimes)
	facts.netRead(r.Representation, censusReadFacts{authors: f.Authors, summary: f.Summary, named: f.Named, storedMime: f.StoredMime}, adjust)
}

// authorsSignatureOf is the signature of a version's authors as the shapes hold them: each actor's
// signature, nil for nil (JSON null).
func authorsSignatureOf(authors []actor) authorsSignature {
	if authors == nil {
		return nil
	}
	s := make(authorsSignature, len(authors))
	for i, a := range authors {
		s[i] = actorSignature(a)
	}
	return s
}

// takeListedFacts makes l's facts, those production's v2 version list answered of one version of
// a (captureListedVersions), that version's own facts (takeOwnFacts): the facts of the read that
// names it where that read has none of its own (one that has keeps them), else of a read the seed
// does not serve, of the representation and the size the seed gives that version where no read
// names it (unreadVersion): the version's size and representation are the census's. So the seed
// writes the versions of production's page with production's facts where the dealing rule would
// have guessed which versions hold a summary or which authors. A version outside a's history
// (production wrote it after the census) is an adjustment, as is a text target's newest that no
// read names: the seed writes no row of it, the writes upload it at a size of their own, which a
// read of the census's size would contradict (the read-back's checkText), and the writes' plan
// deals it the groups.
func takeListedFacts(a *seedArtifact, l writesListedVersion, next func() int, adjust func(kind string)) {
	newest := a.newest()
	if l.Number > newest || l.Number < newest-a.Versions+1 {
		adjust("a listed version outside its artifact's history (production wrote it after the census)")
		return
	}
	if at := slices.IndexFunc(a.Reads, func(r seedRead) bool { return r.Number == l.Number }); at >= 0 {
		if !a.Reads[at].ownFacts() {
			takeOwnFacts(a, &a.Reads[at], l.Facts, next, adjust)
		}
		return
	}
	if a.TextTarget && l.Number == newest {
		adjust("a listed version the writes upload that no read names (left to the groups)")
		return
	}
	r := unreadVersion(*a, l.Number)
	takeOwnFacts(a, &r, l.Facts, next, adjust)
	if !r.ownFacts() {
		return
	}
	a.Reads = append(a.Reads, r)
	slices.SortFunc(a.Reads, func(x, y seedRead) int { return cmp.Compare(x.Number, y.Number) })
}

// unreadVersion is version number of a, which no read of a names, as seed-issue-shape writes it
// (its plannedVersions): stored as a's kind stores a version (a document's Markdown in its row,
// else bytes of a's mime from a's source), of an equal share of the bytes a's reads leave its other
// versions, the remainder going a byte each to the lowest numbers among them; not served.
func unreadVersion(a seedArtifact, number int) seedRead {
	first := a.newest() - a.Versions + 1
	var read int64
	place := number - first + 1
	for _, r := range a.Reads {
		read += r.Bytes
		if r.Number < number {
			place--
		}
	}
	r := seedRead{Number: number, Representation: "markdown", Mime: "text/markdown", Source: "row"}
	if a.Kind != "doc" {
		r.Representation, r.Mime, r.Source = "bytes", cmp.Or(a.Mime, fillerMime(a.Kind)), cmp.Or(a.Source, "object")
	}
	if rest := int64(a.Versions - len(a.Reads)); rest > 0 {
		left := a.Bytes - read
		r.Bytes = left / rest
		if int64(place) <= left%rest {
			r.Bytes++
		}
	}
	return r
}

// fillerMime is the mime seed-issue-shape gives a version stored as bytes of an artifact of kind
// that names none (its defaultMime).
func fillerMime(kind string) string {
	if kind == "image" {
		return "image/png"
	}
	return "application/octet-stream"
}

// restArtifacts makes the artifacts an issue line's counts leave after the known ones. Each
// artifact takes an unused facts entry of its kind, in order; the first made document takes the
// primary entry when no known document is primary. Missing and unused entries are adjustments.
//
// An entry's author groups count all its versions, so the made artifact takes their sum rather
// than an unrelated positional count. Those counts and the known documents consume matching
// largest_versions entries. The other artifacts take the remaining largest counts, then equal
// shares of the versions left. Excess author-group counts are an adjustment, trimmed from the
// last made artifacts to preserve the issue total. Bytes are proportional to version counts.
//
// An entry naming an unknown production id uses its existing placeholder, or records a new one
// (madePlaceholder). This lets the writes capture resolve the same id in production's lists
// (knowMadeArtifacts), and rebuilding from the same census and map preserves it.
func (b *shapesBuild) restArtifacts(line shapesCensusLine, known []seedArtifact, left []censusIssueArtifact) []seedArtifact {
	const leftOver = "an artifact the issue's facts name that no artifact of its shape takes"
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
		var described []censusIssueArtifact
		for _, e := range left {
			if e.Kind == kind.name {
				described = append(described, e)
			}
		}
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
			for range described {
				b.adjust(leftOver)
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
		// Each made artifact's entry of the line's facts, in order, the first document, the issue's
		// primary where no known one is, taking the primary's.
		leads := kind.name == "doc" && !primary
		entries := make([]*censusIssueArtifact, count)
		for index := range entries {
			if len(described) == 0 {
				if line.Facts != nil {
					b.adjust("a made artifact that no artifact of the issue's facts describes")
				}
				continue
			}
			at := 0
			if index == 0 && leads {
				at = max(slices.IndexFunc(described, func(e censusIssueArtifact) bool { return e.Primary }), 0)
			}
			taken := described[at]
			entries[index], described = &taken, slices.Delete(described, at, at+1)
		}
		// One whose entry gives its author groups holds the versions they group, every version of
		// it, and takes that count out of the largest versions; the others are dealt the rest.
		dealt, owned := make([]int, count), 0
		var others []int
		for index, e := range entries {
			if e == nil || e.Facts == nil || e.Facts.Authors == nil {
				others = append(others, index)
				continue
			}
			for _, g := range e.Facts.Authors {
				dealt[index] += g.N
			}
			owned += dealt[index]
			if at := slices.Index(largest, dealt[index]); at >= 0 {
				largest = slices.Delete(largest, at, at+1)
			}
		}
		spare := versions - owned
		if spare < 0 {
			b.adjust("versions the issue's facts group of its made artifacts above those its counts leave")
			// Keep the issue line's total when its facts disagree, taking the excess from the
			// last made artifacts first.
			for index := len(dealt) - 1; spare < 0; index-- {
				take := min(dealt[index], -spare)
				dealt[index], spare = dealt[index]-take, spare+take
			}
		}
		largest = largest[:min(len(largest), len(others))]
		taken := 0
		for _, v := range largest {
			taken += v
		}
		if taken > spare {
			b.adjust("largest versions above the versions left")
			largest, taken = nil, 0
		}
		spread, past := spare-taken, len(others)-len(largest)
		for place, index := range others {
			if place < len(largest) {
				dealt[index] = largest[place]
				continue
			}
			dealt[index] = spread / past
			if place-len(largest) < spread%past {
				dealt[index]++
			}
		}
		if past == 0 && spread > 0 {
			b.adjust("versions left to no document past the largest")
			last := count - 1
			if len(others) > 0 {
				last = others[len(others)-1]
			}
			dealt[last] += spread
		}
		for index, n := range dealt {
			a := seedArtifact{Kind: kind.name, Versions: n, CreatedAt: line.CreatedAt}
			if versions > 0 {
				a.Bytes = bytes * int64(n) / int64(versions)
			}
			if index == 0 && leads && n > 0 {
				a.Primary, primary = true, true
			}
			e := entries[index]
			ph := b.madePlaceholder(kind.name, e)
			a.Name, a.Filename = ph.Name, ph.Filename
			if e != nil && e.Facts != nil {
				a.Facts = materialiseArtifactFacts(*e.Facts, b.actorNumber)
			}
			if e != nil && e.Role != nil {
				a.Role = *e.Role
			}
			rest = append(rest, a)
		}
		for range described {
			b.adjust(leftOver)
		}
	}
	return rest
}

// madePlaceholder is the placeholder of a made artifact of kind that takes e, the entry of its
// issue line's facts it takes (nil for none): the map's of e's production id where it holds one,
// else one of its own, which the map then holds of that id; and one of its own the map does not
// hold where e names no id or one the census knows, the artifact of another shape.
func (b *shapesBuild) madePlaceholder(kind string, e *censusIssueArtifact) artifactPlaceholder {
	if e == nil || e.ID == "" || b.census.artifacts[e.ID] != nil {
		return placeholderArtifact(b.ph.next("artifact"), kind, restFilename(kind))
	}
	if held, ok := b.ph.Artifacts[e.ID]; ok {
		return held
	}
	ph := placeholderArtifact(b.ph.next("artifact"), kind, restFilename(kind))
	b.ph.Artifacts[e.ID] = ph
	return ph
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
// version of it but that newest; sets on each served JSON file version the gzip size the capture
// measured; and makes each version writes.json records (versions, files) that no read of the
// census names, a version a version route of the workload targets (captureUnreadVersions), a
// served read of its artifact at the size and the representation captured, within the artifact's
// history as knownArtifact places a census read (withinHistory, settleReads, each disagreement an
// adjustment), so the seed writes it at its size, the writes give a Markdown one its structure
// (writeVersions) and the read-back holds its download to that size
// (dispatch://INFRA-7290/artifact/facts-contract-md §6), and with the own facts the capture read
// of it (takeOwnFacts), which the census never read. Each version a v2 version list of production's
// lists (listed_versions, captureListedVersions) takes the facts the list answered of it as its own
// (takeListedFacts). Each own fact's authors are materialised numbered by ph, as buildShapes
// numbers a census read's. A document writes.json names at a newest other than the shape's is
// refused, as is a version it records that no shape holds, and a version no read names at or past
// the newest version the writes upload.
//
// An issue document's newest version holding ask blocks makes an ask of each when the writes
// upload it (docs' createAskBlock), which the writes then set to the state captured of the ask
// block at its place, and which the census counted among the issue's asks. So where the shape has
// facts it seeds those asks fewer (takeBlockAsks), and the document keeps the group each ask block
// took for the writes (BlockAsks); where it has none, as many open asks fewer, as far as its open
// count goes, every ask block counted open. adjustments counts each ask block beyond what the shape
// holds.
func markTextTargets(shapes []seedShape, writes writesFile, ph *placeholders) (map[string]int, error) {
	adjustments := map[string]int{}
	at := shapeArtifacts(shapes)
	primary := map[string]*seedArtifact{}
	issues := map[string]*seedShape{}
	for s := range shapes {
		if shapes[s].Key != "" {
			issues[shapes[s].Key] = &shapes[s]
		}
		for a := range shapes[s].Artifacts {
			if artifact := &shapes[s].Artifacts[a]; artifact.Primary {
				owner := artifact.Owner
				if artifact.OwnerKind == "" {
					owner = shapes[s].Key
				}
				primary[owner] = artifact
			}
		}
	}
	for _, d := range writes.Documents {
		artifact := at[artifactRef{d.OwnerKind, d.Owner, d.Artifact}]
		if artifact == nil {
			return nil, fmt.Errorf("writes.json writes %s of %s %s, which no shape holds", d.Artifact, d.OwnerKind, d.Owner)
		}
		if artifact.Kind != "doc" || d.Newest.Number != artifact.newest() {
			return nil, fmt.Errorf("writes.json writes version %d of %s of %s %s, a %s whose newest version is %d",
				d.Newest.Number, d.Artifact, d.OwnerKind, d.Owner, artifact.Kind, artifact.newest())
		}
		if !d.uploadsNewest() {
			// An empty document: the SQL seed writes its one version, empty (uploadsNewest).
			adjustments["an empty document whose version the SQL seed writes, not the writes"]++
			continue
		}
		artifact.TextTarget = true
		switch shape := issues[d.Owner]; {
		case d.OwnerKind != "issue" || shape == nil:
		case shape.Facts != nil:
			takeBlockAsks(shape, artifact, d, adjustments)
		default:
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
	adjust := func(kind string) { adjustments[kind]++ }
	next := func() int { return ph.next("actor") }
	for _, v := range writes.Versions {
		artifact := at[artifactRef{v.OwnerKind, v.Owner, v.Artifact}]
		if artifact == nil {
			return nil, fmt.Errorf("writes.json gives version %d of %s of %s %s its structure, which no shape holds", v.Number, v.Artifact, v.OwnerKind, v.Owner)
		}
		if slices.ContainsFunc(artifact.Reads, func(r seedRead) bool { return r.Number == v.Number }) {
			continue
		}
		// As the census reads a Markdown version (census.sql's version_reads): text/markdown, in its row.
		if err := addCapturedRead(artifact, seedRead{Number: v.Number, Representation: "markdown", Mime: "text/markdown",
			Bytes: int64(v.Bytes), Source: "row", Served: true}, v.Facts, next, adjust); err != nil {
			return nil, err
		}
	}
	for _, f := range writes.Files {
		artifact := at[artifactRef{f.OwnerKind, f.Owner, f.Artifact}]
		if artifact == nil {
			return nil, fmt.Errorf("writes.json measures %s of %s %s, which no shape holds", f.Artifact, f.OwnerKind, f.Owner)
		}
		if r := slices.IndexFunc(artifact.Reads, func(r seedRead) bool { return r.Number == f.Number }); r >= 0 {
			artifact.Reads[r].GzipBytes = f.GzipBytes
			continue
		}
		if f.Mime == "" {
			return nil, fmt.Errorf("writes.json measures version %d of %s, which no read of the census names, and gives no media type of it", f.Number, f.Artifact)
		}
		// Production's answer does not say where it keeps the bytes: where the artifact's other versions are.
		if err := addCapturedRead(artifact, seedRead{Number: f.Number, Representation: "bytes", Mime: f.Mime, Bytes: f.Bytes,
			Source: cmp.Or(artifact.Source, "object"), Served: true, GzipBytes: f.GzipBytes}, f.Facts, next, adjust); err != nil {
			return nil, err
		}
	}
	for _, l := range writes.Listed {
		artifact := at[artifactRef{l.OwnerKind, l.Owner, l.Artifact}]
		if artifact == nil {
			return nil, fmt.Errorf("writes.json lists version %d of %s of %s %s, which no shape holds", l.Number, l.Artifact, l.OwnerKind, l.Owner)
		}
		takeListedFacts(artifact, l, next, adjust)
	}
	return adjustments, nil
}

// addCapturedRead makes r, a version the writes capture read that no read of the census names, a
// read of a, placed within its history as knownArtifact places a census read (withinHistory, then
// settleReads), its reads in order of number, and facts, where the capture read them, its own
// (takeOwnFacts, its authors numbered by next). A version at or past the newest of a text target
// is refused: the seed writes no row of it, and the writes upload that newest's text of their own.
func addCapturedRead(a *seedArtifact, r seedRead, facts *writesVersionFacts, next func() int, adjust func(kind string)) error {
	if a.TextTarget && r.Number >= a.newest() {
		return fmt.Errorf("writes.json records version %d of %s, at or past version %d, the newest the writes upload", r.Number, a.Name, a.newest())
	}
	a.Newest = a.newest()
	r = withinHistory(a, r, adjust)
	if facts != nil {
		takeOwnFacts(a, &r, *facts, next, adjust)
	}
	a.Reads = append(a.Reads, r)
	slices.SortFunc(a.Reads, func(x, y seedRead) int { return cmp.Compare(x.Number, y.Number) })
	settleReads(a, adjust)
	return nil
}

// takeBlockAsks takes from shape's block ask groups (asks an ask block of a document made, the
// facts contract §4) one ask of each ask block of d, the uploaded document, in the state the
// capture read of the ask block at its place (blockAskState), and that ask from the shape's count
// of its state: the writes' upload makes those asks again, and the seed writes the rest. a, the
// document's artifact, keeps the group each ask block took, one ask of it, in block order and null
// for a block that took none (BlockAsks), so the writes give that block's ask the facts production's
// held: none where no block took a group. An ask block no block ask group of its state holds, and
// captured asks that are not one for each ask block, are counted in adjustments.
func takeBlockAsks(shape *seedShape, a *seedArtifact, d writesDocument, adjustments map[string]int) {
	counts := map[string]*int{"open": &shape.OpenAsks, "answered": &shape.AnsweredAsks, "resolved": &shape.ResolvedAsks}
	var taken []*seedAskGroup
	held := false
	for _, block := range d.Newest.Blocks {
		if block.Type != "ask" {
			continue
		}
		state := blockAskState(d, len(taken))
		groups := shape.Facts.Asks
		at := slices.IndexFunc(groups, func(g seedAskGroup) bool { return g.Block && g.State == state })
		if at < 0 {
			adjustments["an uploaded ask block beyond the issue's block asks of its state (an ask more than the census)"]++
			taken = append(taken, nil)
			continue
		}
		group := groups[at]
		group.N = 1
		taken, held = append(taken, &group), true
		if groups[at].N--; groups[at].N <= 0 {
			shape.Facts.Asks = slices.Delete(groups, at, at+1)
		}
		if count := counts[state]; count != nil && *count > 0 {
			*count--
		}
	}
	if held {
		a.BlockAsks = taken
	}
	if d.Asks != nil && len(d.Asks) != len(taken) {
		adjustments["an uploaded document whose captured asks are not one for each of its ask blocks"]++
	}
}

// blockAskState is the state the capture read of the place'th ask block of d's newest version, in
// document order (d.Asks, one entry for each ask block; "" for a block no ask indexed in
// production): open where an older writes.json read none.
func blockAskState(d writesDocument, place int) string {
	if place < len(d.Asks) {
		return d.Asks[place].State
	}
	return "open"
}

// answerAdvances copies the union size answered by an issue read in skeletons.json into that
// issue's own advances facts. The census counts live priorities at each level but not their
// overlap; the seed uses Answered to choose that overlap. A v1 issue read wins a disagreement,
// with its plain form preferred over a read at a cut.
func answerAdvances(shapes []seedShape, entries []skeletonEntry) {
	type answer struct{ n, rank int }
	answers := map[string]answer{}
	for _, e := range entries {
		if e.TargetKind != targetIssue || e.Target.Issue == "" {
			continue
		}
		rank := 2
		switch e.Variant {
		case "v1-issue-read":
			rank = 0
			if e.Query != "" {
				rank = 1
			}
		case "v2-issue-read", "v2-boot-read", "v2-children-read":
		default:
			continue
		}
		facts := e.Skeleton.Nodes["$.advances"]
		if len(facts) != 1 {
			continue
		}
		for fact := range facts {
			length, isArray := strings.CutPrefix(fact, "array[")
			length, closed := strings.CutSuffix(length, "]")
			n, err := strconv.Atoi(length)
			if held, ok := answers[e.Target.Issue]; isArray && closed && err == nil && (!ok || rank < held.rank) {
				answers[e.Target.Issue] = answer{n: n, rank: rank}
			}
		}
	}
	for _, shape := range shapes {
		if held, ok := answers[shape.Key]; shape.Key != "" && shape.Facts != nil && ok {
			shape.Facts.Advances.Answered = held.n
		}
	}
}

// runIssueReadsShapes is loadgen issue-reads-shapes.
func runIssueReadsShapes(args []string) error {
	fs := flag.NewFlagSet("issue-reads-shapes", flag.ExitOnError)
	var census fileList
	fs.Var(&census, "census", "a census file (census.sh's JSON lines); give it once for each, every target named twice read once")
	mapOut := fs.String("map-out", "", "map.json: each production name and its placeholder, read where it exists (the rates' map) and written back; never committed")
	shapesOut := fs.String("shapes-out", "", "the shape file seed-issue-shape seeds (ISSUE_SHAPE_FILE)")
	textTargets := fs.String("text-targets", "", "writes.json (loadgen issue-reads-capture-writes): the documents whose newest version the run writes through the API, the gzip size of each served JSON file version, each version the workload targets that the census never read, a served read at its captured size with its own facts, and the own facts of each version production's v2 version lists list")
	skeletons := fs.String("skeletons", "", "skeletons.json (loadgen issue-reads-skeleton capture): how many advances production's issue reads answer of each issue, the union of its own and its ancestors' live priorities the seed makes (facts.advances.answered)")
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
	if *skeletons != "" {
		var file skeletonsFile
		if err := readJSONFile(*skeletons, &file); err != nil {
			return err
		}
		answerAdvances(shapes, file.Entries)
	}
	if *textTargets != "" {
		var writes writesFile
		if err := readJSONFile(*textTargets, &writes); err != nil {
			return err
		}
		marked, err := markTextTargets(shapes, writes, ph)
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

package seedissueshape

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// Shape is one shape of a shape file: an issue and what it holds and what points at it, or, with
// no key, artifacts alone, each naming its owner (a project's document, a session's file, the
// members of a project's list whose issue no other shape names). Every count is a number of rows
// the seed writes.
//
// A shape names its issue's artifacts in one of two forms. The aggregate form, the only form of
// the one-object file of the seed before (and of the census's `shape`), gives counts: Docs, Files
// and Images, Versions over them with LargestVersions on the first documents, and VersionBytes for
// each document version (aggregateArtifacts expands it). The list form gives each artifact
// (Artifacts), which is how the census's own artifacts are carried: their kinds, sizes, the
// versions a read targets and how each is stored.
type Shape struct {
	// Source says where the counts were read, which the seed prints back.
	Source string `json:"source"`
	// Key is the issue the shape is of (a placeholder such as PRJA-1), "" for a shape of artifacts
	// alone; the one-object file names none and seeds SHAPE-1. SourcesProject is the project the
	// shape's other issues take: its host, which every source citing the issue hangs under, its
	// subtree and the issues it blocks. Each of those is numbered after every issue of that
	// project the file names, so none takes a key the file gives another.
	Key            string `json:"key,omitempty"`
	SourcesProject string `json:"sources_project,omitempty"`
	// CreatedAt is when the issue was created: its row's created_at and its issue.created event's,
	// and its subtree's and blocked issues' too. Absent, the seed's own time.
	CreatedAt *time.Time `json:"created_at,omitempty"`
	// The aggregate form of the issue's documents, files and pictures (see above).
	Docs            int   `json:"docs"`
	Files           int   `json:"files"`
	Images          int   `json:"images"`
	Versions        int   `json:"versions"`
	LargestVersions []int `json:"largest_versions"`
	VersionBytes    int   `json:"version_bytes"`
	// Artifacts is the list form. An artifact of an issue shape belongs to the issue unless it
	// names another owner; one of a shape with no key names its owner.
	Artifacts []Artifact `json:"artifacts,omitempty"`
	// Children are the issue's children; Subtree, where given, the depth and the size of the whole
	// subtree under it (refs.IssueDepthCap's walk), which holds the children. BlockedIssues are the
	// issues it blocks.
	Children      int      `json:"children"`
	Subtree       *Subtree `json:"subtree,omitempty"`
	BlockedIssues int      `json:"blocked_issues"`
	// OpenAsks, AnsweredAsks and ResolvedAsks are the issue's own asks in each state, each written
	// as the ask writers store it: its node, its row and its ask.opened event, and for an answered
	// or a resolved one its answer state on the node (asks.Settle) and its ask.answered or
	// ask.resolved event. OwnComments are its own comments.
	OpenAsks     int `json:"open_asks"`
	AnsweredAsks int `json:"answered_asks,omitempty"`
	ResolvedAsks int `json:"resolved_asks,omitempty"`
	OwnComments  int `json:"own_comments,omitempty"`
	// CensusOpenAsks is the census's own count of the issue's open asks, before the writes'
	// uploads took the open ask blocks they make again from OpenAsks: the read-back holds
	// production's open asks to it (loadgen's movedCensus). The seed writes nothing of it.
	CensusOpenAsks *int `json:"census_open_asks,omitempty"`
	// Claim is who holds the issue, nil for nobody; Route its route's placeholder (route-<n>),
	// stored as the session route session:route-<n>, "" for none.
	Claim *Claim `json:"claim,omitempty"`
	Route string `json:"route,omitempty"`
	// The links of other issues' document blocks, in the store: CitingDocuments documents hold
	// BlockRelations blocks that state a mention of the issue, CurrentRelations of which state it
	// now while the rest retracted it, in TupleRows tuples in all (a relation's older tuples beside
	// its newest, spread over the relations one at a time). DocumentMentions of the documents
	// mention the issue themselves too, a mention their current blocks hold.
	CitingDocuments  int `json:"citing_documents"`
	BlockRelations   int `json:"block_relations"`
	CurrentRelations int `json:"current_relations"`
	TupleRows        int `json:"tuple_rows"`
	DocumentMentions int `json:"document_mentions"`
	// Comments, Messages and Asks are other issues' items that cite the issue from Links blocks in
	// all, spread over the items one at a time, each item mentioning the issue itself, a mention
	// its blocks hold. An item that gets no current block (Links below Items) holds one block that
	// is no longer in its text.
	Comments ItemLinks `json:"comments"`
	Messages ItemLinks `json:"messages"`
	Asks     ItemLinks `json:"asks"`
	// Facts is what production's reads answer of the issue beyond these counts
	// (dispatch://INFRA-7290/artifact/facts-contract-md §4, IssueFacts), nil for a shape that
	// gives none, which is seeded as every shape was before the facts. OpenAsks, AnsweredAsks and
	// ResolvedAsks stay the count of each state, whose asks take the facts' groups of that state
	// (plannedAsks), and OwnComments the count of the issue's comments, its asks' replies among them.
	Facts *IssueFacts `json:"facts,omitempty"`
	// filler marks a shape of the filler of the copy of R7 (copyOfR7), which no file gives: its
	// sources share a host with the rest of the filler's (writeFiller).
	filler bool
}

// ItemLinks is how many items of one kind cite the issue and from how many current blocks.
type ItemLinks struct {
	Items int `json:"items"`
	Links int `json:"links"`
}

// Subtree is the depth and the size of the subtree under an issue.
type Subtree struct {
	Depth int `json:"depth"`
	Size  int `json:"size"`
}

// Claim is who holds an issue: a session (Kind session, Holder its placeholder) or a person
// (Kind person, Holder a login).
type Claim struct {
	Kind   string `json:"kind"`
	Holder string `json:"holder"`
}

// Artifact is one document, file or picture, its versions and how a read of each is served.
type Artifact struct {
	// Name is the artifact's slug and Filename its name (doc-3, doc-3.md; file-4, file-4.pdf).
	Name     string `json:"name"`
	Filename string `json:"filename"`
	Kind     string `json:"kind"`
	// OwnerKind and Owner are its owner: an issue's key, a project's key or a session's
	// placeholder. An artifact of an issue shape may leave them out.
	OwnerKind string `json:"owner_kind,omitempty"`
	Owner     string `json:"owner,omitempty"`
	// Primary marks an issue's primary document, Role a document's role (plan, verification,
	// decisions).
	Primary   bool       `json:"primary,omitempty"`
	Role      string     `json:"role,omitempty"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	// Versions is how many versions it holds, Bytes their served sizes together: each version
	// Reads names at its own size, the rest at an equal share of what is left. They are numbered
	// up to Newest, the number of its newest version, which is Versions where it names none: an
	// import that kept the numbers its events named, or a removal, leaves a history that starts
	// above 1.
	Versions int   `json:"versions"`
	Newest   int   `json:"newest,omitempty"`
	Bytes    int64 `json:"bytes"`
	// Mime is the media type of its versions stored as bytes that Reads does not name, and Source
	// where their bytes are: object (the row holds the size and the hash, the file store the bytes)
	// or row (the row holds the bytes). They default to the kind's (defaultMime) and to object.
	Mime   string `json:"mime,omitempty"`
	Source string `json:"source,omitempty"`
	// Reads are the versions the census read one by one: a version a line targets by its number,
	// the newest, and every version of a session's file.
	Reads []VersionRead `json:"reads,omitempty"`
	// TextTarget marks a document the run reads as text: the SQL seed writes each of its versions
	// but the newest, which the run writes through the stack's API (loadgen issue-reads-writes),
	// so the newest stores the live state an upload stores.
	TextTarget bool `json:"text_target,omitempty"`
	// Facts is what production's reads answer of the artifact beyond its sizes (§4,
	// ArtifactFacts): its creator, its versions' authors, summaries, names and mimes, less those of
	// the versions Reads names with facts of their own, and a document's approval. nil for an
	// artifact that gives none, whose versions are written as every version was before the facts.
	Facts *ArtifactFacts `json:"facts,omitempty"`
	// BlockAsks is, for a text target, the census ask group of its issue each ask block of its
	// newest version took (null for a block that took none), which loadgen's shapes took out of
	// the issue's facts.asks: the run's writes read it, for the block's options and its ask's
	// author, edit and replies. The seed writes nothing of it.
	BlockAsks json.RawMessage `json:"block_asks,omitempty"`
}

// VersionRead is one version as the census read it: its representation (markdown, or bytes with
// their mime type), its served size and where its bytes are (row, object, none). Served marks a
// version a read of the run downloads, whose bytes the seed writes in full: a file's of its
// exact size, into the file store for an object-backed one (or into the row), and for a JSON file
// bytes whose gzip size is GzipBytes where the capture measured one. Every other version is
// filler of its size: text that compresses well, and for an object-backed file a row holding a
// size and a hash with no object behind them.
type VersionRead struct {
	Number         int    `json:"number"`
	Representation string `json:"representation"`
	Mime           string `json:"mime,omitempty"`
	Bytes          int64  `json:"bytes"`
	Source         string `json:"source,omitempty"`
	Served         bool   `json:"served,omitempty"`
	GzipBytes      int64  `json:"gzip_bytes,omitempty"`
	// Authors, Summary, Named and StoredMime are the version's own facts where the census read
	// them (§4): then summary and named are present, authors too (a list of actors, or JSON null
	// where the stored authors is no array), and stored_mime, the mime column, where it is not null.
	// A read without them takes the dealing rule like any version no read names (dealing).
	Authors    json.RawMessage `json:"authors,omitempty"`
	Summary    *bool           `json:"summary,omitempty"`
	Named      *bool           `json:"named,omitempty"`
	StoredMime *string         `json:"stored_mime,omitempty"`
}

// The representations of a version and where a version's bytes are.
const (
	representationMarkdown = "markdown"
	representationBytes    = "bytes"
	sourceRow              = "row"
	sourceObject           = "object"
	sourceNone             = "none"
)

// The owner kinds of an artifact (0071_agent_artifacts.up.sql, artifacts_one_owner).
const (
	ownerIssue   = "issue"
	ownerProject = "project"
	ownerSession = "session"
)

// The defaults of the one-object file: its issue, the project it and its sources take.
const (
	defaultKey     = "SHAPE-1"
	defaultProject = "SHAPE"
)

// projectKeyPattern is a project key as Dispatch writes one (contracts.ProjectKeyPattern), and
// issueKeyPattern an issue key of such a project.
var (
	projectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)
	issueKeyPattern   = regexp.MustCompile(`^([A-Z][A-Z0-9]{1,9})-([1-9][0-9]{0,8})$`)
	slugPattern       = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	routePattern      = regexp.MustCompile(`^route-[1-9][0-9]*$`)
	sessionPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

// splitKey is an issue key's project and number.
func splitKey(key string) (string, int, bool) {
	match := issueKeyPattern.FindStringSubmatch(key)
	if match == nil {
		return "", 0, false
	}
	number, err := strconv.Atoi(match[2])
	return match[1], number, err == nil
}

// project is the project of the shape's issue.
func (s Shape) project() string {
	project, _, _ := splitKey(s.Key)
	return project
}

// aggregate says the shape names its issue's artifacts by counts.
func (s Shape) aggregate() bool {
	return s.Docs != 0 || s.Files != 0 || s.Images != 0 || s.Versions != 0 || len(s.LargestVersions) > 0 || s.VersionBytes != 0
}

// subtree is the shape's subtree: as given, or its children alone.
func (s Shape) subtree() Subtree {
	if s.Subtree != nil {
		return *s.Subtree
	}
	if s.Children > 0 {
		return Subtree{Depth: 1, Size: s.Children}
	}
	return Subtree{}
}

// refusal is the first count of the shape that the seed cannot write, or "". Each rule refuses
// a shape no production issue can hold; the shapes production holds that the seed before refused
// (the census's README, "What it could not compute": a relation with more than one older tuple,
// an item citing from three or more blocks, a held mention with no current block, an artifact
// with no version, a document mention beside fewer current relations than citing documents) are
// written, and checkTheRefusals holds each.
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
		{"answered_asks", s.AnsweredAsks},
		{"resolved_asks", s.ResolvedAsks},
		{"own_comments", s.OwnComments},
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
	if s.Key == "" {
		return s.artifactsAloneRefusal()
	}
	if _, _, ok := splitKey(s.Key); !ok {
		return fmt.Sprintf("key %q is no issue key", s.Key)
	}
	if s.SourcesProject != "" && !projectKeyPattern.MatchString(s.SourcesProject) {
		return fmt.Sprintf("sources_project %q is no project key", s.SourcesProject)
	}
	if s.aggregate() {
		if len(s.Artifacts) > 0 {
			return "a shape names its issue's artifacts by docs, files, images and versions or by artifacts, not both"
		}
		if refusal := s.aggregateRefusal(); refusal != "" {
			return refusal
		}
	}
	tree := s.subtree()
	switch {
	case tree.Depth < 0 || tree.Size < 0:
		return "subtree is below 0"
	case s.Children == 0 && (tree.Depth != 0 || tree.Size != 0):
		return "subtree holds issues under an issue with no children"
	case s.Children > 0 && tree.Depth < 1:
		return "subtree has no depth under an issue with children"
	case tree.Size < s.Children+max(tree.Depth-1, 0):
		return "subtree is smaller than its children and one issue at each level below them"
	case tree.Depth == 1 && tree.Size > s.Children:
		return "subtree holds issues below its children at a depth of 1"
	case tree.Depth > refs.IssueDepthCap:
		return "subtree is deeper than refs.IssueDepthCap, " + strconv.Itoa(refs.IssueDepthCap)
	}
	if claim := s.Claim; claim != nil {
		switch {
		case claim.Kind != "session" && claim.Kind != "person":
			return fmt.Sprintf("claim kind %q is neither session nor person", claim.Kind)
		case claim.Kind == "session" && !sessionPattern.MatchString(claim.Holder):
			return fmt.Sprintf("claim holder %q is no session id", claim.Holder)
		case claim.Kind == "person" && claim.Holder == "":
			return "a person's claim names no holder"
		}
	}
	if s.Route != "" && !routePattern.MatchString(s.Route) {
		return fmt.Sprintf("route %q is no route placeholder (route-<n>)", s.Route)
	}
	switch {
	case s.CurrentRelations > s.BlockRelations:
		return "current_relations is more than block_relations"
	case s.TupleRows < s.BlockRelations:
		return "tuple_rows must be at least block_relations, a tuple for each relation"
	case s.BlockRelations > 0 && s.CitingDocuments < 1:
		return "block_relations needs at least one citing document"
	case s.CitingDocuments > s.BlockRelations:
		return "citing_documents is more than block_relations, and a citing document holds a block that states one"
	case s.DocumentMentions > min(s.CitingDocuments, s.CurrentRelations):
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
		if item.links.Items < 0 || item.links.Links < 0 || (item.links.Items == 0 && item.links.Links > 0) {
			return item.kind + " needs an item for its links"
		}
	}
	if refusal := artifactsRefusal(s.Artifacts, ownerIssue, s.Key); refusal != "" {
		return refusal
	}
	return s.factsRefusal()
}

// aggregateRefusal is the first rule of the aggregate form a shape breaks, or "": every
// document holds a version, the versions go round the documents after the largest, and every
// other document, file and picture holds one.
func (s Shape) aggregateRefusal() string {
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
	}
	return ""
}

// artifactsAloneRefusal is the first rule a shape of artifacts alone breaks, or "": it states
// nothing of an issue, and each of its artifacts names an owner.
func (s Shape) artifactsAloneRefusal() string {
	if s.aggregate() || s.Children != 0 || s.Subtree != nil || s.BlockedIssues != 0 || s.OpenAsks != 0 ||
		s.AnsweredAsks != 0 || s.ResolvedAsks != 0 || s.OwnComments != 0 || s.Claim != nil || s.Route != "" ||
		s.CitingDocuments != 0 || s.BlockRelations != 0 || s.TupleRows != 0 || s.DocumentMentions != 0 ||
		s.Comments != (ItemLinks{}) || s.Messages != (ItemLinks{}) || s.Asks != (ItemLinks{}) || s.CreatedAt != nil ||
		s.Facts != nil {
		return "a shape with no key holds artifacts alone, and states nothing of an issue"
	}
	if len(s.Artifacts) == 0 {
		return "a shape with no key holds no artifact"
	}
	return artifactsRefusal(s.Artifacts, "", "")
}

// artifactsRefusal is the first artifact of artifacts the seed cannot write, or "". An artifact
// names no owner only in an issue's shape (ownerKind and owner, the issue's).
func artifactsRefusal(artifacts []Artifact, ownerKind, owner string) string {
	seen := map[string]bool{}
	for _, a := range artifacts {
		kind, holder := a.owner(ownerKind, owner)
		name := fmt.Sprintf("artifact %s of %s %s", a.Name, kind, holder)
		switch kind {
		case ownerIssue:
			if _, _, ok := splitKey(holder); !ok {
				return fmt.Sprintf("%s: %q is no issue key", name, holder)
			}
		case ownerProject:
			if !projectKeyPattern.MatchString(holder) {
				return fmt.Sprintf("%s: %q is no project key", name, holder)
			}
		case ownerSession:
			if !sessionPattern.MatchString(holder) {
				return fmt.Sprintf("%s: %q is no session id", name, holder)
			}
		default:
			return fmt.Sprintf("artifact %s names no owner", a.Name)
		}
		if !slugPattern.MatchString(a.Name) || a.Filename == "" {
			return fmt.Sprintf("%s: a slug of lower-case letters and digits and a filename are needed", name)
		}
		ref := refKey(kind, holder, a.Name)
		if seen[ref] {
			return name + " is named twice"
		}
		seen[ref] = true
		switch {
		case a.Kind != "doc" && a.Kind != "file" && a.Kind != "image":
			return fmt.Sprintf("%s: kind %q is not doc, file or image", name, a.Kind)
		case kind == ownerSession && a.Kind == "doc":
			return name + ": a session holds files and images only"
		case a.Primary && (a.Kind != "doc" || kind != ownerIssue):
			return name + ": only an issue's document is primary"
		case a.Role != "" && a.Role != "plan" && a.Role != "verification" && a.Role != "decisions":
			return fmt.Sprintf("%s: role %q is no document role", name, a.Role)
		case a.Role != "" && (a.Kind != "doc" || kind != ownerIssue):
			return name + ": only an issue's document plays a role"
		case a.Versions < 0 || a.Bytes < 0:
			return name + ": versions or bytes is below 0"
		case a.Newest != 0 && a.Newest < a.Versions:
			return fmt.Sprintf("%s: its newest version, %d, is below its count of %d versions", name, a.Newest, a.Versions)
		case a.Source != "" && a.Source != sourceObject && a.Source != sourceRow:
			return fmt.Sprintf("%s: source %q is neither object nor row", name, a.Source)
		case a.TextTarget && (a.Kind != "doc" || a.Versions < 1):
			return name + ": a text target is a document with a version"
		}
		numbers := map[int]bool{}
		var read int64
		for _, r := range a.Reads {
			switch {
			case r.Number < a.first() || r.Number > a.newest():
				return fmt.Sprintf("%s: it reads version %d of %d to %d", name, r.Number, a.first(), a.newest())
			case numbers[r.Number]:
				return fmt.Sprintf("%s: it reads version %d twice", name, r.Number)
			case r.Representation != representationMarkdown && r.Representation != representationBytes:
				return fmt.Sprintf("%s: version %d is neither markdown nor bytes", name, r.Number)
			case r.Representation == representationMarkdown && a.Kind != "doc":
				return fmt.Sprintf("%s: version %d is markdown of a %s", name, r.Number, a.Kind)
			case r.Bytes < 0 || r.GzipBytes < 0:
				return fmt.Sprintf("%s: version %d's size is below 0", name, r.Number)
			case r.Representation == representationBytes && r.Source != sourceObject && r.Source != sourceRow && r.Source != sourceNone:
				return fmt.Sprintf("%s: version %d's source %q is not row, object or none", name, r.Number, r.Source)
			case r.Served && r.Representation == representationBytes && r.Source == sourceNone:
				return fmt.Sprintf("%s: version %d is served and its bytes are nowhere", name, r.Number)
			case r.Served && r.Representation == representationBytes && r.Bytes > maxServedBytes:
				return fmt.Sprintf("%s: version %d is served at %d bytes, past the store's %d", name, r.Number, r.Bytes, maxServedBytes)
			}
			numbers[r.Number] = true
			read += r.Bytes
		}
		if read > a.Bytes {
			return fmt.Sprintf("%s: bytes %d is less than the %d of the versions it reads", name, a.Bytes, read)
		}
		if a.Versions == len(a.Reads) && read != a.Bytes {
			return fmt.Sprintf("%s: bytes %d is not the %d of its versions, every one of which it reads", name, a.Bytes, read)
		}
		if a.Versions > len(a.Reads) && a.Bytes-read > int64(a.Versions-len(a.Reads))*maxFillerBytes {
			return fmt.Sprintf("%s: its versions it does not read are past %d bytes each", name, maxFillerBytes)
		}
		if refusal := a.factsRefusal(name); refusal != "" {
			return refusal
		}
	}
	return ""
}

// maxServedBytes is the largest file the seed writes whole: the upload route's cap
// (files.MaxObjectSize). maxFillerBytes is the largest filler version, which Postgres holds in one
// integer size column and one text value.
const (
	maxServedBytes = files.MaxObjectSize
	maxFillerBytes = 1 << 30
)

// owner is the artifact's owner, the issue's where it names none.
func (a Artifact) owner(ownerKind, owner string) (string, string) {
	if a.OwnerKind != "" {
		return a.OwnerKind, a.Owner
	}
	return ownerKind, owner
}

// defaultMime is the media type of a kind's versions stored as bytes that no read names.
func defaultMime(kind string) string {
	if kind == "image" {
		return "image/png"
	}
	return "application/octet-stream"
}

// aggregateArtifacts is the aggregate form as artifacts, as the seed before wrote them: the
// documents doc-1, doc-2, ..., the first holding largest_versions and the rest one version each
// with the spread going round the documents after the largest one at a time, every version of
// version_bytes; doc-1 primary, as an issue's create makes its spec; and the files file-1, ... and
// pictures image-1, ..., each of one version of one byte held in the row.
func (s Shape) aggregateArtifacts() []Artifact {
	others := s.Docs - len(s.LargestVersions)
	spread := s.Versions - (s.Files + s.Images) - others
	for _, versions := range s.LargestVersions {
		spread -= versions
	}
	artifacts := make([]Artifact, 0, s.Docs+s.Files+s.Images)
	for n := 1; n <= s.Docs; n++ {
		versions := 1
		if n <= len(s.LargestVersions) {
			versions = s.LargestVersions[n-1]
		} else if others > 0 {
			place := n - len(s.LargestVersions)
			versions += spread / others
			if place <= spread%others {
				versions++
			}
		}
		artifacts = append(artifacts, Artifact{
			Name: "doc-" + strconv.Itoa(n), Filename: "doc-" + strconv.Itoa(n), Kind: "doc", Primary: n == 1,
			Versions: versions, Bytes: int64(versions) * int64(s.VersionBytes),
		})
	}
	for _, kind := range []struct {
		name  string
		count int
	}{{"file", s.Files}, {"image", s.Images}} {
		for n := 1; n <= kind.count; n++ {
			name := kind.name + "-" + strconv.Itoa(n)
			artifacts = append(artifacts, Artifact{
				Name: name, Filename: name, Kind: kind.name, Versions: 1, Bytes: 1, Source: sourceRow,
			})
		}
	}
	return artifacts
}

// plannedVersion is one version the seed writes: its number, how it is stored and how big it is,
// for a served one the read it serves, and its row's authors, summary, name and mime column.
type plannedVersion struct {
	number int
	// markdown is set for a version stored as markdown, which is then size bytes of text; any other
	// is size bytes stored in the row (row) or by its hash (object, or none for neither), whose
	// media type is mime.
	markdown bool
	size     int64
	mime     string
	source   string
	served   *VersionRead
	// authors is the authors jsonb, summary and named the summary and the name, and storedMime the
	// mime column (dealing.rowFacts).
	authors    string
	summary    *string
	named      bool
	storedMime *string
}

// newest and first are the numbers of the artifact's newest version and of its first.
func (a Artifact) newest() int {
	if a.Newest != 0 {
		return a.Newest
	}
	return a.Versions
}

func (a Artifact) first() int { return a.newest() - a.Versions + 1 }

// plannedVersions is each version of a the seed writes, newest first: every number from first
// to newest but the newest of a text target, each the read that names it where one does, and
// otherwise stored as the kind's (markdown for a document, else bytes of a.Mime from a.Source),
// at an equal share of the bytes the reads leave, the remainder going to the lowest numbers; each
// with the authors, summary, name and mime column a's facts deal it (dealing).
func (a Artifact) plannedVersions() []plannedVersion {
	reads := map[int]VersionRead{}
	var read int64
	for _, r := range a.Reads {
		reads[r.Number] = r
		read += r.Bytes
	}
	rest := a.Versions - len(a.Reads)
	var share, remainder int64
	if rest > 0 {
		share, remainder = (a.Bytes-read)/int64(rest), (a.Bytes-read)%int64(rest)
	}
	deal := a.newDealing(reads)
	last := a.newest()
	if a.TextTarget {
		last--
	}
	planned := make([]plannedVersion, 0, max(last-a.first()+1, 0))
	for number := last; number >= a.first(); number-- {
		if r, held := reads[number]; held {
			version := plannedVersion{number: number, markdown: r.Representation == representationMarkdown, size: r.Bytes,
				mime: r.Mime, source: r.Source}
			if r.Served {
				version.served = &r
			}
			deal.rowFacts(&version, &r)
			planned = append(planned, version)
			continue
		}
		version := plannedVersion{number: number, markdown: a.Kind == "doc", size: share}
		if place := int64(unreadPlace(number-a.first()+1, a.first(), reads)); place <= remainder {
			version.size++
		}
		if !version.markdown {
			version.mime = cmp.Or(a.Mime, defaultMime(a.Kind))
			version.source = cmp.Or(a.Source, sourceObject)
		}
		deal.rowFacts(&version, nil)
		planned = append(planned, version)
	}
	return planned
}

// unreadPlace is the place, from 1, among the versions reads does not name, of the version at
// place (from 1) of a history whose first version is first.
func unreadPlace(place, first int, reads map[int]VersionRead) int {
	unread := place
	for n := range reads {
		if n < first+place-1 {
			unread--
		}
	}
	return unread
}

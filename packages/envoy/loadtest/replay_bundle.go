package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const (
	bundleStateFile  = "state.json"
	bundleWindowFile = "window.jsonl"
	bundleRosterFile = "roster.json"
	bundleMetaFile   = "bundle.meta.json"
	bundleDocsDir    = "docs"
	bundleCreatedDir = "created-docs"
	bundleRawDir     = "raw"
)

type replayState struct {
	Project   string                     `json:"project"`
	At        time.Time                  `json:"at"`
	Until     time.Time                  `json:"until"`
	Issues    []replayIssue              `json:"issues"`
	BlockMaps map[string]*replayBlockMap `json:"block_maps,omitempty"`
}

type replayIssue struct {
	Key               string           `json:"key"`
	Number            int              `json:"number"`
	Exists            bool             `json:"exists"`
	Title             string           `json:"title,omitempty"`
	Status            string           `json:"status,omitempty"`
	Parent            *string          `json:"parent,omitempty"`
	Priority          *int             `json:"priority,omitempty"`
	Labels            []string         `json:"labels,omitempty"`
	Route             *string          `json:"route,omitempty"`
	Claim             *replayClaim     `json:"claim,omitempty"`
	BlockedBy         []string         `json:"blocked_by,omitempty"`
	PrimaryArtifactID string           `json:"primary_artifact_id,omitempty"`
	CreatedAt         time.Time        `json:"created_at"`
	CreatedBy         *replayActor     `json:"created_by,omitempty"`
	Artifacts         []replayArtifact `json:"artifacts,omitempty"`
	Comments          []replayComment  `json:"comments,omitempty"`
	Asks              []replayAsk      `json:"asks,omitempty"`
}

type replayClaim struct {
	Actor replayActor `json:"actor"`
	At    time.Time   `json:"at"`
}

type replayActor struct {
	Kind   string        `json:"kind"`
	ID     string        `json:"id"`
	Origin *replayOrigin `json:"origin,omitempty"`
}

type replayOrigin struct {
	SessionTitle string `json:"session_title,omitempty"`
	Machine      string `json:"machine,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
}

type replayArtifact struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Slug         string    `json:"slug"`
	Kind         string    `json:"kind"`
	Primary      bool      `json:"primary"`
	CreatedAt    time.Time `json:"created_at"`
	Version      int       `json:"version"`
	Size         *int      `json:"size,omitempty"`
	MIME         *string   `json:"mime,omitempty"`
	TextPath     string    `json:"text_path,omitempty"`
	TextVersion  int       `json:"text_version,omitempty"`
	VersionSizes []int     `json:"version_sizes,omitempty"`
}

type replayBlockMap struct {
	Version int           `json:"version"`
	Blocks  []replayBlock `json:"blocks"`
}

type replayBlock struct {
	ID    string             `json:"id"`
	Type  string             `json:"type"`
	Text  string             `json:"text"`
	Inner []replayInnerBlock `json:"inner,omitempty"`
}

type replayInnerBlock struct {
	ID   string `json:"id"`
	Text string `json:"text,omitempty"`
}

type replayComment struct {
	ID           string        `json:"id"`
	CreatedAt    time.Time     `json:"created_at"`
	Actor        replayActor   `json:"actor"`
	Body         string        `json:"body"`
	ArtifactID   *string       `json:"artifact_id,omitempty"`
	ReplyTo      *string       `json:"reply_to,omitempty"`
	ThreadRootID *string       `json:"thread_root_id,omitempty"`
	Anchor       *replayAnchor `json:"anchor,omitempty"`
	AskID        *string       `json:"ask_id,omitempty"`
	Open         bool          `json:"open"`
	ResolvedAt   *string       `json:"resolved_at,omitempty"`
	ResolvedBy   *replayActor  `json:"resolved_by,omitempty"`
	DeletedAt    *time.Time    `json:"deleted_at,omitempty"`
	WindowRefs   bool          `json:"window_refs"`
}

type replayAnchor struct {
	ArtifactID string  `json:"artifact_id"`
	Quote      string  `json:"quote"`
	BlockID    *string `json:"block_id,omitempty"`
	Orphaned   bool    `json:"orphaned"`
}

type replayAsk struct {
	ID              string               `json:"id"`
	Kind            string               `json:"kind"`
	State           string               `json:"state"`
	Question        string               `json:"question"`
	Options         []replayAskOption    `json:"options,omitempty"`
	Multiple        bool                 `json:"multiple"`
	Urgency         string               `json:"urgency,omitempty"`
	Author          replayActor          `json:"author"`
	CreatedAt       time.Time            `json:"created_at"`
	ArtifactID      *string              `json:"artifact_id,omitempty"`
	Anchor          *replayAnchor        `json:"anchor,omitempty"`
	BlockID         *string              `json:"block_id,omitempty"`
	BlockArtifactID *string              `json:"block_artifact_id,omitempty"`
	Answer          *replayAskAnswer     `json:"answer,omitempty"`
	Approval        *replayAskApproval   `json:"approval,omitempty"`
	AnswerVersion   int                  `json:"answer_version,omitempty"`
	Resolution      *replayAskResolution `json:"resolution,omitempty"`
	ResolveVersion  int                  `json:"resolve_version,omitempty"`
}

type replayAskOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type replayAskAnswer struct {
	User     string    `json:"user"`
	Selected []string  `json:"selected,omitempty"`
	Text     *string   `json:"text,omitempty"`
	At       time.Time `json:"at"`
}

type replayAskResolution struct {
	Kind   string      `json:"kind"`
	Reason string      `json:"reason"`
	By     replayActor `json:"by"`
	At     time.Time   `json:"at"`
}

type replayAskApproval struct {
	ArtifactID       string `json:"artifact_id"`
	Version          int    `json:"version"`
	RequestedVersion int    `json:"requested_version"`
}

type replayRosterEntry struct {
	SessionID    string `json:"session_id"`
	Source       string `json:"source"`
	SessionTitle string `json:"session_title,omitempty"`
	Machine      string `json:"machine,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
}

type replayMeta struct {
	Project      string            `json:"project"`
	At           time.Time         `json:"at"`
	Until        time.Time         `json:"until"`
	FetchedAt    time.Time         `json:"fetched_at"`
	Counts       replayCounts      `json:"counts"`
	CreatedSpecs map[string]string `json:"created_specs,omitempty"`
	Files        map[string]string `json:"files"`
}

type replayCounts struct {
	Issues                     int            `json:"issues"`
	Placeholders               int            `json:"placeholders"`
	Documents                  int            `json:"documents"`
	DocBytes                   int            `json:"doc_bytes"`
	DocsFellBack               int            `json:"docs_fell_back"`
	DocsUnreadable             int            `json:"docs_unreadable"`
	Files                      int            `json:"files"`
	ArtifactsUnlisted          int            `json:"artifacts_unlisted"`
	CommentsOpen               int            `json:"comments_open"`
	CommentsResolved           int            `json:"comments_resolved"`
	CommentsDeleted            int            `json:"comments_deleted"`
	AnchoredOpen               int            `json:"anchored_open"`
	AsksOpen                   int            `json:"asks_open"`
	AsksResolvedBlocks         int            `json:"asks_resolved_blocks"`
	WindowEvents               int            `json:"window_events"`
	WindowByType               map[string]int `json:"window_by_type"`
	CreatedDocs                int            `json:"created_docs"`
	CreatedDocsUnreadable      int            `json:"created_docs_unreadable"`
	CreatedSpecs               int            `json:"created_specs"`
	CreatedSpecsUnreadable     int            `json:"created_specs_unreadable"`
	Roster                     int            `json:"roster"`
	WrittenDocs                int            `json:"written_docs"`
	WrittenDocsOpenRootsMedian float64        `json:"written_docs_open_roots_median"`
	WrittenDocsOpenRootsSum    int            `json:"written_docs_open_roots_sum"`
	VersionSizesMissing        int            `json:"version_sizes_missing"`
	BlockMaps                  int            `json:"block_maps"`
	BlockMapsUnavailable       int            `json:"block_maps_unavailable"`
	AnchorRules                map[string]int `json:"anchor_rules"`
}

const (
	evIssueCreated  = "issue.created"
	evIssueUpdated  = "issue.updated"
	evIssueClosed   = "issue.closed"
	evIssueClaimed  = "issue.claimed"
	evIssueReleased = "issue.released"

	evCommentCreated         = "comment.created"
	evCommentEdited          = "comment.edited"
	evCommentResolved        = "comment.resolved"
	evCommentReopened        = "comment.reopened"
	evCommentAnchorRefreshed = "comment.anchor_refreshed"
	evCommentDeleted         = "comment.deleted"

	evArtifactCreated = "artifact.created"
	evArtifactVersion = "artifact.version"

	evAskOpened   = "ask.opened"
	evAskAnswered = "ask.answered"
	evAskResolved = "ask.resolved"

	evMessageCreated   = "message.created"
	evMessageDeleted   = "message.deleted"
	evMessageDelivery  = "message.delivery"
	evMessageAccepted  = "message.accepted"
	evMessageWithdrawn = "message.withdrawn"

	evChildStatus = "child.status"

	evPrefixIssue     = "issue."
	evPrefixAsk       = "ask."
	evPrefixUserState = "user_state."
)

func decodePayload[T any](ev replayEvent) (T, error) {
	var v T
	if err := json.Unmarshal(ev.Payload, &v); err != nil {
		return v, fmt.Errorf("event %d (%s): %w", ev.ID, ev.Type, err)
	}
	return v, nil
}

type replayEvent struct {
	ID         int64           `json:"id"`
	IssueKey   *string         `json:"issue_key"`
	ArtifactID *string         `json:"artifact_id"`
	Project    string          `json:"project"`
	Seq        int             `json:"seq"`
	Type       string          `json:"type"`
	Actor      replayActor     `json:"actor"`
	Notify     bool            `json:"notify"`
	CreatedAt  time.Time       `json:"created_at"`
	Payload    json.RawMessage `json:"payload"`
	Raw        []byte          `json:"-"`
}

func parseReplayEvent(b []byte) (replayEvent, error) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		return replayEvent{}, err
	}
	var ev replayEvent
	if err := json.Unmarshal(buf.Bytes(), &ev); err != nil {
		return replayEvent{}, err
	}
	ev.Raw = buf.Bytes()
	return ev, nil
}

type replayBundle struct {
	Dir        string
	State      replayState
	Roster     []replayRosterEntry
	Meta       replayMeta
	MetaSHA256 string
	Window     []replayEvent
}

func (b *replayBundle) readFile(rel string) ([]byte, error) {
	return os.ReadFile(filepath.Join(b.Dir, filepath.FromSlash(rel)))
}

func readBundle(dir string) (*replayBundle, error) {
	b := &replayBundle{Dir: dir}
	metaBytes, err := os.ReadFile(filepath.Join(dir, bundleMetaFile))
	if err != nil {
		return nil, err
	}
	b.MetaSHA256 = sha256Hex(metaBytes)
	if err := json.Unmarshal(metaBytes, &b.Meta); err != nil {
		return nil, fmt.Errorf("%s: %w", bundleMetaFile, err)
	}
	for _, need := range []string{bundleStateFile, bundleRosterFile, bundleWindowFile} {
		if _, ok := b.Meta.Files[need]; !ok {
			return nil, fmt.Errorf("%s does not list %s", bundleMetaFile, need)
		}
	}
	paths := slices.Sorted(maps.Keys(b.Meta.Files))
	for _, p := range paths {
		data, err := b.readFile(p)
		if err != nil {
			return nil, fmt.Errorf("bundle file %s: %w", p, err)
		}
		if got := sha256Hex(data); got != b.Meta.Files[p] {
			return nil, fmt.Errorf("bundle file %s: sha256 %s, bundle.meta.json says %s", p, got, b.Meta.Files[p])
		}
		switch p {
		case bundleStateFile:
			err = json.Unmarshal(data, &b.State)
		case bundleRosterFile:
			err = json.Unmarshal(data, &b.Roster)
		case bundleWindowFile:
			b.Window, err = parseWindow(data)
		}
		if err != nil {
			return nil, fmt.Errorf("bundle file %s: %w", p, err)
		}
	}
	return b, nil
}

func parseWindow(data []byte) ([]replayEvent, error) {
	var out []replayEvent
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for line := 1; sc.Scan(); line++ {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		ev, err := parseReplayEvent(sc.Bytes())
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		out = append(out, ev)
	}
	return out, sc.Err()
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func keepIssue(rngSeed uint64, issueKey string, f float64) bool {
	if f >= 1 {
		return true
	}
	if f <= 0 || math.IsNaN(f) {
		return false
	}
	h := fnv.New64a()
	var seed [8]byte
	binary.LittleEndian.PutUint64(seed[:], rngSeed)
	_, _ = h.Write(seed[:])
	_, _ = h.Write([]byte(issueKey))
	x := splitmix64(h.Sum64())
	return float64(x>>11)/float64(1<<53) < f
}

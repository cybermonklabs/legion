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
	servedIssue
	Exists    bool             `json:"exists"`
	Artifacts []replayArtifact `json:"artifacts,omitempty"`
	Comments  []replayComment  `json:"comments,omitempty"`
	Asks      []replayAsk      `json:"asks,omitempty"`
}

type replayArtifact struct {
	servedArtifact
	Version      int     `json:"version"`
	Size         *int    `json:"size,omitempty"`
	MIME         *string `json:"mime,omitempty"`
	TextPath     string  `json:"text_path,omitempty"`
	TextVersion  int     `json:"text_version,omitempty"`
	VersionSizes []int   `json:"version_sizes,omitempty"`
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
	servedComment
	Actor        servedActor `json:"actor"`
	ThreadRootID *string     `json:"thread_root_id,omitempty"`
	Open         bool        `json:"open"`
	WindowRefs   bool        `json:"window_refs"`
}

type replayAsk struct {
	servedAsk
	AnswerVersion  int `json:"answer_version,omitempty"`
	ResolveVersion int `json:"resolve_version,omitempty"`
}

func (a *replayAsk) blockDocument() *string {
	if a.BlockArtifact == nil {
		return nil
	}
	return &a.BlockArtifact.ID
}

// UnmarshalJSON reads a bundle replay-fetch wrote at 4a5720f4 or later. A bundle of 4a5720f4 and
// before kept a typed ask block's document as block_artifact_id and a resolution's actor as by,
// where the server's ask carries block_artifact.id and resolution.actor; each is read into the
// server's field, and a bundle of the server's shape reads as it is.
func (a *replayAsk) UnmarshalJSON(data []byte) error {
	type plain replayAsk
	var legacy struct {
		BlockArtifactID *string `json:"block_artifact_id"`
		Resolution      *struct {
			By *servedActor `json:"by"`
		} `json:"resolution"`
	}
	if err := json.Unmarshal(data, (*plain)(a)); err != nil {
		return err
	}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	if a.BlockArtifact == nil && legacy.BlockArtifactID != nil {
		a.BlockArtifact = &servedAskBlockArtifact{ID: *legacy.BlockArtifactID}
	}
	if a.Resolution != nil && a.Resolution.Actor == (servedActor{}) && legacy.Resolution != nil && legacy.Resolution.By != nil {
		a.Resolution.Actor = *legacy.Resolution.By
	}
	return nil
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

	evPrefixAsk       = "ask."
	evPrefixUserState = "user_state."
)

func decodePayload(ev replayEvent, v any) error {
	if err := json.Unmarshal(ev.Payload, v); err != nil {
		return fmt.Errorf("event %d (%s): %w", ev.ID, ev.Type, err)
	}
	return nil
}

type replayEvent struct {
	servedEvent
	Payload json.RawMessage `json:"payload"`
	Raw     []byte          `json:"-"`
}

type artifactCreatedPayload struct {
	Artifact servedArtifact `json:"artifact"`
}

type artifactVersionPayload struct {
	ArtifactID string        `json:"artifact_id"`
	Name       string        `json:"name"`
	Version    servedVersion `json:"version"`
	Diff       *string       `json:"diff"`
}

func parseReplayEvent(b []byte) (replayEvent, error) {
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		return replayEvent{}, err
	}
	b = buf.Bytes()
	var ev replayEvent
	if err := json.Unmarshal(b, &ev); err != nil {
		return replayEvent{}, err
	}
	ev.Raw = b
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

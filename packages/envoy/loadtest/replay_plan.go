package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"math/rand/v2"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	defaultReplayReadMix   = "read=0.55,docread=0.30,commentref=0.10,search=0.05"
	replayActionDeadline   = 60 * time.Second
	replayDrainCap         = 300 * time.Second
	replayIdleBefore       = 30 * time.Second
	replayReadSpacing      = time.Second
	replayRosterEntryBytes = 458
	replayDiffCap          = 4094
	replayDaemonPrefix     = cipheroauth.LegionDaemonSessionPrefix
)

const (
	rkAnchored      = "anchored"
	rkReply         = "reply"
	rkPlain         = "plain"
	rkUpload        = "upload"
	rkEdit          = "edit"
	rkEditUnnamed   = "edit-unnamed"
	rkStatus        = "status"
	rkDaemon        = "daemon"
	rkFields        = "fields"
	rkDaemonMessage = "daemon-message"
	rkMessage       = "message"
	rkIssueCreate   = "issue-create"
	rkDocCreate     = "doc-create"
	rkFileCreate    = "file-create"
	rkFileVersion   = "file-version"
	rkResolve       = "resolve"
	rkAskOpen       = "ask-open"
	rkAskAnswer     = "ask-answer"
	rkAskWithdraw   = "ask-withdraw"
	rkAskResolve    = "ask-resolve"
	rkClaim         = "claim"
	rkCommentDelete = "comment-delete"
	rkMessageDelete = "message-delete"

	rkRead       = "read"
	rkDocRead    = "docread"
	rkCommentRef = "commentref"
	rkSearch     = "search"
)

var replayReadKinds = []string{rkRead, rkDocRead, rkCommentRef, rkSearch}

var replayDerived = map[string]bool{
	evChildStatus: true, evCommentAnchorRefreshed: true, evCommentReopened: true,
	evMessageDelivery: true, evMessageAccepted: true, evMessageWithdrawn: true,
}

type readMix struct {
	Kinds  []string
	Shares []float64
}

func parseReadMix(s string) (readMix, error) {
	var m readMix
	sum := 0.0
	for part := range strings.SplitSeq(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			return m, fmt.Errorf("-replay-read-mix: %q is not kind=weight", part)
		}
		if !slices.Contains(replayReadKinds, k) {
			return m, fmt.Errorf("-replay-read-mix: unknown read kind %q (kinds: %s)", k, strings.Join(replayReadKinds, ", "))
		}
		if slices.Contains(m.Kinds, k) {
			return m, fmt.Errorf("-replay-read-mix: %s is given twice", k)
		}
		w, err := strconv.ParseFloat(v, 64)
		if err != nil || !finite(w) || w < 0 {
			return m, fmt.Errorf("-replay-read-mix: %s's weight %q is not a number of 0 or more", k, v)
		}
		m.Kinds = append(m.Kinds, k)
		m.Shares = append(m.Shares, w)
		sum += w
	}
	if sum <= 0 {
		return m, fmt.Errorf("-replay-read-mix: the weights sum to 0")
	}
	for i := range m.Shares {
		m.Shares[i] /= sum
	}
	return m, nil
}

func (m readMix) pick(u float64) string {
	acc := 0.0
	for i, s := range m.Shares {
		acc += s
		if u < acc {
			return m.Kinds[i]
		}
	}
	return m.Kinds[len(m.Kinds)-1]
}

func (m readMix) asMap() map[string]float64 {
	out := map[string]float64{}
	for i, k := range m.Kinds {
		out[k] = m.Shares[i]
	}
	return out
}

type replayOptions struct {
	inputs   string
	rate     float64
	reads    float64
	mix      readMix
	uploads  float64
	from, to time.Duration
	roster   int
	keys     map[string]bool
	docTexts map[string]string
	rngSeed  uint64
}

type replayFlags struct {
	cmd                   string
	inputs, mix, keysFile *string
	rate, reads, uploads  *float64
	from, to              *time.Duration
	roster                *int
}

func registerReplayFlags(fs *flag.FlagSet) *replayFlags {
	return &replayFlags{
		cmd:      fs.Name(),
		inputs:   fs.String("replay-inputs", "", "replay bundle directory (required by replay-plan, and by run with -source replay)"),
		rate:     fs.Float64("replay-rate", 0.05, "configured probability F of selecting each whole issue (0 < F <= 1); -replay-keys-file further restricts the selected issues, and CPU divided by F extrapolates only that restricted workload"),
		reads:    fs.Float64("replay-reads", 1, "read actions before each write (a fraction is a Bernoulli draw)"),
		mix:      fs.String("replay-read-mix", defaultReplayReadMix, "read action mix kind=weight,... over "+strings.Join(replayReadKinds, ", ")),
		uploads:  fs.Float64("replay-uploads", 0.25, "configured probability U of sending each named version event with a diff as a whole-document upload"),
		from:     fs.Duration("replay-from", 0, "sub-window start, from the bundle's instant"),
		to:       fs.Duration("replay-to", 39*time.Minute, "sub-window end, from the bundle's instant"),
		roster:   fs.Int("replay-roster", 762, "sessions registered with the listener (the bundle's roster first)"),
		keysFile: fs.String("replay-keys-file", "", "replay only listed issues that -replay-rate selects; F stays the configured probability, and CPU divided by F extrapolates this restricted workload"),
	}
}

func (f *replayFlags) options(rngSeed uint64) (replayOptions, error) {
	o := replayOptions{inputs: *f.inputs, rate: *f.rate, reads: *f.reads, uploads: *f.uploads, from: *f.from, to: *f.to, roster: *f.roster, rngSeed: rngSeed}
	switch {
	case o.inputs == "":
		if f.cmd == "replay-plan" {
			return o, fmt.Errorf("-replay-inputs is required")
		}
		return o, fmt.Errorf("-replay-inputs is required with -source replay")
	case !finite(o.rate) || o.rate <= 0 || o.rate > 1:
		return o, fmt.Errorf("-replay-rate must be more than 0 and at most 1")
	case !finite(o.reads) || o.reads < 0:
		return o, fmt.Errorf("-replay-reads must be 0 or more")
	case !finite(o.uploads) || o.uploads < 0 || o.uploads > 1:
		return o, fmt.Errorf("-replay-uploads must be between 0 and 1")
	case o.from < 0:
		return o, fmt.Errorf("-replay-from must be 0 or more")
	case o.to <= o.from:
		return o, fmt.Errorf("-replay-to must be after -replay-from")
	case o.roster < 1:
		return o, fmt.Errorf("-replay-roster must be at least 1")
	}
	mix, err := parseReadMix(*f.mix)
	if err != nil {
		return o, err
	}
	o.mix = mix
	if *f.keysFile != "" {
		if o.keys, err = readKeysFile(*f.keysFile); err != nil {
			return o, fmt.Errorf("-replay-keys-file: %w", err)
		}
		if len(o.keys) == 0 {
			return o, fmt.Errorf("-replay-keys-file %s lists no issue", *f.keysFile)
		}
	}
	return o, nil
}

func loadReplay(o replayOptions) (*replayBundle, *replayPlan, error) {
	b, err := readBundle(o.inputs)
	if err != nil {
		return nil, nil, fmt.Errorf("-replay-inputs: %w", err)
	}
	if span := b.State.Until.Sub(b.State.At); o.to > span {
		return nil, nil, fmt.Errorf("-replay-to %s is past the bundle's window of %s", o.to, span)
	}
	p, err := planReplay(b, o)
	if err != nil {
		return nil, nil, err
	}
	return b, p, nil
}

type replayRef struct {
	Kind   string
	Logged string
}

const idMessage = "message"

type replayArg struct {
	Ref   *replayRef
	Sub   *replayRef
	URI   bool
	After bool
	Lit   string
}

type replayPrevEditedAt struct{}

type replayAnswerAt struct{}

type replaySeededAnswerAt struct {
	Ref      replayRef
	Recorded time.Time
}

type replayDocToken struct{}

type replayFile struct {
	Name, MIME, Seed string
	Size             int
	Actor            map[string]any
}

type replayProduce struct {
	Ref   replayRef
	Field string
}

type replayReq struct {
	Method    string
	Path      string
	Params    map[string]replayArg
	Body      map[string]any
	File      *replayFile
	Person    string
	Produces  []replayProduce
	ReadsBase bool
}

type replayAction struct {
	Offset                                  time.Duration
	Issue                                   string
	Kind                                    string
	Write                                   bool
	EventID                                 int64
	Doc                                     string
	Ask                                     string
	Stages                                  [][]*replayReq
	QuoteSub, EditDiff, EditSub, ContentSub bool
	text                                    string
}

func (r *replayReq) route(kind string) string { return r.Method + " " + r.Path + " [" + kind + "]" }

func (a *replayAction) refs() []replayRef {
	seen := map[replayRef]bool{}
	var out []replayRef
	add := func(r *replayRef) {
		if r != nil && !seen[*r] {
			seen[*r] = true
			out = append(out, *r)
		}
	}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case replayRef:
			add(&x)
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(x)) {
				walk(x[k])
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	for _, st := range a.Stages {
		for _, r := range st {
			for _, k := range slices.Sorted(maps.Keys(r.Params)) {
				add(r.Params[k].Ref)
				add(r.Params[k].Sub)
			}
			walk(r.Body)
		}
	}
	return out
}

type replayPlan struct {
	Project   string
	Actions   []*replayAction
	Counts    replayPlanCounts
	IssueKeys []string
	BaseDocs  map[string]string
}

type replayPlanCounts struct {
	IssuesKept          int               `json:"issues_kept"`
	TransactionsPlanned int               `json:"transactions_planned"`
	Actions             int               `json:"actions"`
	WriteActions        int               `json:"write_actions"`
	ReadActions         int               `json:"read_actions"`
	Requests            int               `json:"requests"`
	WritesByKind        map[string]int    `json:"writes_by_kind"`
	ReadsByKind         map[string]int    `json:"reads_by_kind"`
	RequestsByRoute     map[string]int    `json:"requests_by_route"`
	NotSent             map[string]int    `json:"not_sent"`
	DroppedTransactions int               `json:"dropped_transactions"`
	OutsideWindow       int               `json:"outside_window_transactions"`
	Substitutes         replaySubstitutes `json:"substitutes"`
	Edits               replayEdits       `json:"edits"`
	Unanchorable        int               `json:"unanchorable"`
	PatchUnchanged      int               `json:"patch_unchanged"`
	SpecSizes           map[string]int    `json:"spec_sizes"`
	DeletedBodies       map[string]int    `json:"deleted_bodies"`
}

type rpDoc struct {
	text string
	size int
	file bool
}

type replayPlanner struct {
	b   *replayBundle
	o   replayOptions
	p   *replayPlan
	at  time.Time
	key func(string) bool

	artifacts     map[string]*replayArtifact
	docs          map[string]*rpDoc
	issueDocs     map[string][]string
	issueComments map[string][]string
	snap          map[string]map[string]json.RawMessage
	stateIssue    map[string]*replayIssue
	claim         map[string]*replayActor
	firstSize     map[string]int
	bornAt        map[string]time.Duration
	specDefault   int
	threadDoc     map[string]string
	askDoc        map[string]string
	askRevisions  map[replayRef]bool
	messages      map[string]bool
}

func planReplay(b *replayBundle, o replayOptions) (*replayPlan, error) {
	pl := &replayPlanner{
		b: b, o: o, at: b.State.At,
		p: &replayPlan{Project: b.State.Project, BaseDocs: map[string]string{}, Counts: replayPlanCounts{
			WritesByKind: map[string]int{}, ReadsByKind: map[string]int{}, RequestsByRoute: map[string]int{},
			NotSent: map[string]int{}, SpecSizes: map[string]int{}, DeletedBodies: map[string]int{},
		}},
		artifacts: map[string]*replayArtifact{}, docs: map[string]*rpDoc{}, issueDocs: map[string][]string{},
		issueComments: map[string][]string{}, snap: map[string]map[string]json.RawMessage{}, stateIssue: map[string]*replayIssue{},
		claim: map[string]*replayActor{}, firstSize: map[string]int{}, bornAt: map[string]time.Duration{},
		threadDoc: map[string]string{}, askDoc: map[string]string{}, messages: map[string]bool{},
		askRevisions: map[replayRef]bool{},
	}
	pl.key = func(k string) bool { return keepIssue(o.rngSeed, k, o.rate) && (o.keys == nil || o.keys[k]) }
	kept := map[string]bool{}
	for i := range b.State.Issues {
		is := &b.State.Issues[i]
		if !is.Exists {
			continue
		}
		pl.stateIssue[is.Key] = is
		if is.Claim != nil {
			pl.claim[is.Key] = &is.Claim.Actor
		}
		for j := range is.Artifacts {
			a := &is.Artifacts[j]
			pl.artifacts[a.ID] = a
			if a.Kind == "doc" {
				pl.issueDocs[is.Key] = append(pl.issueDocs[is.Key], a.ID)
			}
		}
		for _, c := range is.Comments {
			pl.issueComments[is.Key] = append(pl.issueComments[is.Key], c.ID)
			if c.Anchor != nil && c.ReplyTo == nil && c.ThreadRootID == nil {
				pl.threadDoc[c.ID] = c.Anchor.ArtifactID
			}
		}
		for _, a := range is.Asks {
			if a.BlockID != nil && a.BlockArtifactID != nil {
				pl.askDoc[a.ID] = *a.BlockArtifactID
			}
		}
		if pl.key(is.Key) {
			kept[is.Key] = true
			pl.p.IssueKeys = append(pl.p.IssueKeys, is.Key)
		}
	}
	for i := range b.State.Issues {
		for _, c := range b.State.Issues[i].Comments {
			root := c.ThreadRootID
			if root == nil {
				root = c.ReplyTo
			}
			if root != nil && pl.threadDoc[*root] != "" {
				pl.threadDoc[c.ID] = pl.threadDoc[*root]
			}
		}
	}
	sort.Strings(pl.p.IssueKeys)

	events := slices.Clone(b.Window)
	sort.SliceStable(events, func(i, j int) bool {
		if !events[i].CreatedAt.Equal(events[j].CreatedAt) {
			return events[i].CreatedAt.Before(events[j].CreatedAt)
		}
		return events[i].ID < events[j].ID
	})
	var createdSizes []int
	for _, ev := range events {
		switch ev.Type {
		case evArtifactVersion:
			var v rpVersion
			if json.Unmarshal(ev.Payload, &v) == nil && v.Version.Size != nil {
				if _, ok := pl.firstSize[v.ArtifactID]; !ok {
					pl.firstSize[v.ArtifactID] = *v.Version.Size
				}
			}
		case evArtifactCreated:
			var c rpArtifactCreated
			if json.Unmarshal(ev.Payload, &c) == nil && c.Artifact.Kind == "doc" && len(c.Artifact.Versions) > 0 && c.Artifact.Versions[0].Size != nil {
				createdSizes = append(createdSizes, *c.Artifact.Versions[0].Size)
			}
		}
	}
	pl.specDefault = 4096
	if len(createdSizes) > 0 {
		slices.Sort(createdSizes)
		pl.specDefault = createdSizes[len(createdSizes)/2]
	}

	type group struct{ evs []replayEvent }
	var groups []*group
	byKey := map[string]*group{}
	for _, ev := range events {
		k := ev.CreatedAt.Format(time.RFC3339Nano) + "|" + ev.Actor.ID
		g := byKey[k]
		if g == nil {
			g = &group{}
			byKey[k] = g
			groups = append(groups, g)
		}
		g.evs = append(g.evs, ev)
	}
	issuesWithWrites := map[string]bool{}
	for _, g := range groups {
		offset := g.evs[0].CreatedAt.Sub(pl.at)
		sendable := g.evs[:0:0]
		hasUpdate := false
		for _, ev := range g.evs {
			if ev.Type == evIssueUpdated {
				hasUpdate = true
			}
		}
		for _, ev := range g.evs {
			if replayDerived[ev.Type] || strings.HasPrefix(ev.Type, evPrefixUserState) || (ev.Type == evIssueClosed && hasUpdate) {
				continue
			}
			sendable = append(sendable, ev)
		}
		key := ""
		if len(sendable) > 0 && sendable[0].IssueKey != nil {
			key = *sendable[0].IssueKey
		} else if g.evs[0].IssueKey != nil {
			key = *g.evs[0].IssueKey
		}
		if key == "" || !pl.key(key) {
			pl.p.Counts.DroppedTransactions++
			continue
		}
		if offset < o.from || offset >= o.to {
			pl.p.Counts.OutsideWindow++
			continue
		}
		for _, ev := range g.evs {
			if !slices.ContainsFunc(sendable, func(s replayEvent) bool { return s.ID == ev.ID }) {
				pl.p.Counts.NotSent["derived:"+ev.Type]++
			}
		}
		if len(sendable) == 0 {
			continue
		}
		pl.p.Counts.TransactionsPlanned++
		for _, ev := range sendable {
			if ev.IssueKey == nil {
				pl.p.Counts.NotSent["no_issue:"+ev.Type]++
				continue
			}
			readsOn := *ev.IssueKey
			if ev.Type == evIssueCreated {
				readsOn = ""
				var is rpIssueCreated
				if json.Unmarshal(ev.Payload, &is) == nil && is.Parent != nil {
					readsOn = *is.Parent
				}
			}
			var reads []*replayAction
			if readsOn != "" {
				reads = pl.planReads(readsOn, ev.ID, offset)
			}
			act, reason, err := pl.planWrite(ev, offset)
			if err != nil {
				return nil, err
			}
			if act == nil {
				pl.p.Counts.NotSent[reason]++
				continue
			}
			for _, r := range reads {
				pl.add(r)
			}
			pl.add(act)
			issuesWithWrites[act.Issue] = true
			if act.Kind == rkIssueCreate {
				kept[act.Issue] = true
			}
		}
	}
	pl.p.Counts.IssuesKept = len(kept)
	sort.SliceStable(pl.p.Actions, func(i, j int) bool { return pl.p.Actions[i].Offset < pl.p.Actions[j].Offset })
	for _, a := range pl.p.Actions {
		for _, st := range a.Stages {
			for _, r := range st {
				pl.p.Counts.Requests++
				pl.p.Counts.RequestsByRoute[r.route(a.Kind)]++
			}
		}
	}
	pl.p.Counts.Actions = len(pl.p.Actions)
	return pl.p, nil
}

func (pl *replayPlanner) add(a *replayAction) {
	pl.p.Actions = append(pl.p.Actions, a)
	c := &pl.p.Counts
	if a.Write {
		c.WriteActions++
		c.WritesByKind[a.Kind]++
	} else {
		c.ReadActions++
		c.ReadsByKind[a.Kind]++
	}
	a.tally(&c.Substitutes, &c.Edits)
}

func (a *replayAction) tally(s *replaySubstitutes, e *replayEdits) {
	if a.QuoteSub {
		s.Quote++
	}
	if a.ContentSub {
		s.Edit++
	}
	if a.EditDiff {
		e.Diff++
	}
	if a.EditSub {
		e.Substitute++
	}
}

func replayUnit(rngSeed uint64, parts ...string) float64 {
	return float64(replayHash(rngSeed, parts...)>>11) / float64(1<<53)
}

func replayHash(rngSeed uint64, parts ...string) uint64 {
	h := fnv.New64a()
	var seed [8]byte
	binary.LittleEndian.PutUint64(seed[:], rngSeed)
	_, _ = h.Write(seed[:])
	for _, p := range parts {
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{0})
	}
	return splitmix64(h.Sum64())
}

func splitmix64(x uint64) uint64 {
	x ^= x >> 30
	x *= 0xbf58476d1ce4e5b9
	x ^= x >> 27
	x *= 0x94d049bb133111eb
	x ^= x >> 31
	return x
}

func (pl *replayPlanner) doc(id string) (*rpDoc, error) {
	if d, ok := pl.docs[id]; ok {
		return d, nil
	}
	a := pl.artifacts[id]
	if a == nil {
		return nil, nil
	}
	d := &rpDoc{file: a.Kind != "doc"}
	if a.Size != nil {
		d.size = *a.Size
	}
	if n := len(a.VersionSizes); n > 0 && a.VersionSizes[n-1] >= 0 {
		d.size = a.VersionSizes[n-1]
	}
	if !d.file {
		if a.TextPath == "" {
			return nil, nil
		}
		if text, ok := pl.o.docTexts[a.ID]; ok {
			d.text = text
		} else {
			raw, err := pl.b.readFile(a.TextPath)
			if err != nil {
				return nil, fmt.Errorf("bundle document %s: %w", a.ID, err)
			}
			d.text = string(raw)
		}
		if a.Size == nil && len(a.VersionSizes) == 0 {
			d.size = len(d.text)
		}
		pl.p.BaseDocs[a.ID] = d.text
	}
	pl.docs[id] = d
	return d, nil
}

type rpAnchor struct {
	ArtifactID string  `json:"artifact_id"`
	Quote      string  `json:"quote"`
	BlockID    *string `json:"block_id"`
}

type rpComment struct {
	ID        string     `json:"id"`
	Body      string     `json:"body"`
	ReplyTo   *string    `json:"reply_to"`
	AskID     *string    `json:"ask_id"`
	Anchor    *rpAnchor  `json:"anchor"`
	DeletedAt *time.Time `json:"deleted_at"`
}

type rpVersion struct {
	ArtifactID string  `json:"artifact_id"`
	Name       string  `json:"name"`
	Diff       *string `json:"diff"`
	Version    struct {
		Named   bool    `json:"named"`
		Size    *int    `json:"size"`
		MIME    *string `json:"mime"`
		Summary *string `json:"summary"`
	} `json:"version"`
}

type rpArtifactCreated struct {
	Artifact struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Kind     string `json:"kind"`
		Versions []struct {
			Size    *int    `json:"size"`
			MIME    *string `json:"mime"`
			Summary *string `json:"summary"`
		} `json:"versions"`
	} `json:"artifact"`
}

type rpIssueCreated struct {
	Title             string       `json:"title"`
	Parent            *string      `json:"parent"`
	PrimaryArtifactID string       `json:"primary_artifact_id"`
	Claim             *replayClaim `json:"claim"`
}

type rpMessage struct {
	ID        string     `json:"id"`
	Body      string     `json:"body"`
	DeletedAt *time.Time `json:"deleted_at"`
}

type rpClaimed struct {
	Claim *replayClaim `json:"claim"`
}

type rpAsk struct {
	ID            string            `json:"id"`
	Question      string            `json:"question"`
	Kind          string            `json:"kind"`
	Options       []replayAskOption `json:"options"`
	Multiple      bool              `json:"multiple"`
	Urgency       string            `json:"urgency"`
	Anchor        *rpAnchor         `json:"anchor"`
	BlockID       *string           `json:"block_id"`
	BlockArtifact *struct {
		ID string `json:"id"`
	} `json:"block_artifact"`
	Answer          *replayAskAnswer `json:"answer"`
	PreviousAnswer  *replayAskAnswer `json:"previous_answer"`
	WithdrawnAnswer *replayAskAnswer `json:"withdrawn_answer"`
	Resolution      *struct {
		Kind   string `json:"kind"`
		Reason string `json:"reason"`
	} `json:"resolution"`
}

func askRevisionRef(id string, answer *replayAskAnswer) (replayRef, bool) {
	if answer == nil || answer.At.IsZero() {
		return replayRef{}, false
	}
	return replayRef{Kind: "ask-answer-at", Logged: id + "/" + answer.At.UTC().Format(time.RFC3339Nano)}, true
}

func (pl *replayPlanner) replayedAnswerAt(id string, answer *replayAskAnswer, fallback any) any {
	if ref, ok := askRevisionRef(id, answer); ok && pl.askRevisions[ref] {
		return ref
	}
	return fallback
}

var replayPatchFields = []string{"title", "status", "labels", "priority", "route", "assignee", "parent", "blocked_by", "repo", "due_date", "external_links"}

func actorFor(a replayActor) (person string, actor map[string]any) {
	if a.Kind == "user" {
		return a.ID, nil
	}
	actor = map[string]any{"kind": "session", "id": a.ID}
	if a.Origin != nil {
		actor["origin"] = a.Origin
	}
	return "", actor
}

func issueRef(key string) replayRef { return replayRef{Kind: idIssue, Logged: key} }

func refArg(r replayRef) replayArg { return replayArg{Ref: &r} }

func keyParams(key string) map[string]replayArg {
	return map[string]replayArg{"key": refArg(issueRef(key))}
}

const (
	documentRead = "/api/v2/artifacts/{id}?include=text"
	firstPage    = "limit=200&offset=0"
)

func getIssue(key string) *replayReq {
	return &replayReq{Method: "GET", Path: "/api/v2/issues/{key}", Params: keyParams(key)}
}

func (pl *replayPlanner) planWrite(ev replayEvent, offset time.Duration) (*replayAction, string, error) {
	key := *ev.IssueKey
	act := &replayAction{Offset: offset, Issue: key, Write: true, EventID: ev.ID}
	person, actor := actorFor(ev.Actor)
	eid := strconv.FormatInt(ev.ID, 10)
	switch ev.Type {
	case evCommentCreated:
		c, err := decodePayload[rpComment](ev)
		if err != nil {
			return nil, "", err
		}
		if c.DeletedAt != nil {
			pl.p.Counts.DeletedBodies[ev.Type]++
		}
		body := withActor(map[string]any{"body": loggedBody(c.Body, c.DeletedAt)}, actor)
		post := &replayReq{Method: "POST", Path: "/api/v2/issues/{key}/comments", Params: keyParams(key), Body: body, Person: person,
			Produces: []replayProduce{{Ref: replayRef{idComment, c.ID}, Field: "id"}}}
		switch {
		case c.ReplyTo != nil:
			act.Kind = rkReply
			body["reply_to"] = replayRef{idComment, *c.ReplyTo}
			act.Stages = [][]*replayReq{{post}}
			if doc := pl.threadDoc[*c.ReplyTo]; doc != "" {
				act.Doc, pl.threadDoc[c.ID] = doc, doc
			}
		case c.Anchor != nil:
			act.Kind = rkAnchored
			d, err := pl.doc(c.Anchor.ArtifactID)
			if err != nil {
				return nil, "", err
			}
			quote, sub := "", false
			if d != nil && !d.file {
				blockID := ""
				if c.Anchor.BlockID != nil {
					blockID = *c.Anchor.BlockID
				}
				quote, sub = anchorQuote(d.text, pl.b.State.BlockMaps[c.Anchor.ArtifactID], blockID, c.Anchor.Quote, pl.o.rngSeed, c.Anchor.ArtifactID, c.ID)
			}
			if quote == "" {
				pl.p.Counts.Unanchorable++
			} else {
				body["anchor"] = map[string]any{"artifact": replayRef{idArtifact, c.Anchor.ArtifactID}, "quote": quote}
				act.QuoteSub = sub
				act.Doc, pl.threadDoc[c.ID] = c.Anchor.ArtifactID, c.Anchor.ArtifactID
			}
			act.Stages = [][]*replayReq{{getIssue(key)}, {post}}
		default:
			act.Kind = rkPlain
			if c.AskID != nil {
				body["ask_id"] = replayRef{idAsk, *c.AskID}
			}
			act.Stages = [][]*replayReq{{post}}
		}
		pl.issueComments[key] = append(pl.issueComments[key], c.ID)
		pl.bornAt[c.ID] = offset
	case evArtifactVersion:
		v, err := decodePayload[rpVersion](ev)
		if err != nil {
			return nil, "", err
		}
		if ev.Actor.Kind == "user" {
			return nil, "browser:artifact.version", nil
		}
		act.Doc = v.ArtifactID
		d, err := pl.doc(v.ArtifactID)
		if err != nil {
			return nil, "", err
		}
		size := 0
		if v.Version.Size != nil {
			size = *v.Version.Size
		}
		if (d != nil && d.file) || v.Version.MIME != nil {
			act.Kind = rkFileVersion
			act.Stages = [][]*replayReq{{fileUpload(key, v.Name, v.Version.MIME, eid, size, actor, person, nil)}}
			if d != nil {
				d.size = size
			}
			return act, "", nil
		}
		if v.Version.Named && v.Diff == nil {
			return nil, "settlement:artifact.version", nil
		}
		if d == nil {
			return nil, "unknown_document:artifact.version", nil
		}
		delta := size - d.size
		diff := ""
		if v.Diff != nil {
			diff = *v.Diff
		}
		ops, next, fromDiff, ok := planEdit(d.text, diff, delta, pl.o.rngSeed, v.ArtifactID, eid)
		if !ok {
			return nil, "no_edit:artifact.version", nil
		}
		summary := ""
		if v.Version.Summary != nil {
			summary = *v.Version.Summary
		}
		act.ContentSub = !fromDiff
		upload := v.Version.Named && v.Diff != nil && replayUnit(pl.o.rngSeed, "upload", eid) < pl.o.uploads
		switch {
		case upload:
			act.Kind = rkUpload
			read := map[string]replayArg{"id": refArg(replayRef{idArtifact, v.ArtifactID})}
			act.Stages = [][]*replayReq{
				{{Method: "GET", Path: documentRead, Params: read, ReadsBase: true}},
				{{Method: "POST", Path: "/api/v2/issues/{key}/artifacts", Params: keyParams(key), Person: person,
					Body: withActor(map[string]any{"name": v.Name, "content": next, "summary": summary,
						"precondition": map[string]any{"document": replayDocToken{}}}, actor)}},
			}
		default:
			act.Kind = rkEdit
			body := withActor(map[string]any{"ops": ops}, actor)
			if v.Version.Named {
				body["summary"] = summary
			} else {
				act.Kind = rkEditUnnamed
			}
			act.EditDiff, act.EditSub, act.text = fromDiff, !fromDiff, next
			act.Stages = [][]*replayReq{{getIssue(key)}, {{Method: "POST", Path: "/api/v2/artifacts/{id}/edits",
				Params: map[string]replayArg{"id": refArg(replayRef{idArtifact, v.ArtifactID})}, Person: person, Body: body}}}
		}
		d.text, d.size = next, size
	case evIssueUpdated, evIssueClosed:
		cur, err := decodePayload[map[string]json.RawMessage](ev)
		if err != nil {
			return nil, "", err
		}
		prev := pl.snap[key]
		if prev == nil {
			prev = stateSnapshot(pl.stateIssue[key])
		}
		body := map[string]any{}
		statusChanged := false
		for _, f := range replayPatchFields {
			was, known := prev[f]
			if !known {
				continue
			}
			now := cur[f]
			if sameJSON(was, now) {
				continue
			}
			if f == "parent" {
				var p *string
				_ = json.Unmarshal(now, &p)
				if p != nil {
					body[f] = issueRef(*p)
					continue
				}
			}
			body[f] = nullIfEmpty(now)
			if f == "blocked_by" {
				body["needs"] = body[f]
			}
			statusChanged = statusChanged || f == "status"
		}
		if len(body) == 0 {
			pl.p.Counts.PatchUnchanged++
			body["status"] = nullIfEmpty(cur["status"])
		}
		withActor(body, actor)
		read := getIssue(key)
		switch {
		case strings.HasPrefix(ev.Actor.ID, replayDaemonPrefix):
			act.Kind = rkDaemon
			read.Path += "?exclude=artifacts"
		case statusChanged && ev.Actor.Kind == "session":
			act.Kind = rkStatus
		default:
			act.Kind = rkFields
		}
		act.Stages = [][]*replayReq{{read}, {{Method: "PATCH", Path: "/api/v2/issues/{key}", Params: keyParams(key), Person: person, Body: body}}}
		pl.snap[key] = cur
		var c rpClaimed
		if json.Unmarshal(ev.Payload, &c) == nil {
			pl.claim[key] = nil
			if c.Claim != nil {
				pl.claim[key] = &c.Claim.Actor
			}
		}
	case evIssueCreated:
		is, err := decodePayload[rpIssueCreated](ev)
		if err != nil {
			return nil, "", err
		}
		act.Kind = rkIssueCreate
		docID := is.PrimaryArtifactID
		if docID == "" {
			docID = pl.b.Meta.CreatedSpecs[key]
		}
		var spec string
		var size int
		if id, ok := pl.b.Meta.CreatedSpecs[key]; ok {
			raw, err := pl.b.readFile(bundleCreatedDir + "/" + id + ".md")
			if err != nil {
				return nil, "", fmt.Errorf("bundle created spec %s: %w", key, err)
			}
			spec, size = string(raw), len(raw)
			pl.p.Counts.SpecSizes["version1_text"]++
		} else {
			var ok bool
			if size, ok = pl.firstSize[docID]; ok {
				pl.p.Counts.SpecSizes["first_version"]++
			} else {
				size = pl.specDefault
				pl.p.Counts.SpecSizes["created_docs_median"]++
			}
			spec = replaySynthDoc(size, replayHash(pl.o.rngSeed, "spec", docID))
		}
		body := withActor(map[string]any{"project": pl.p.Project, "title": is.Title, "spec": spec, "force": true}, actor)
		if is.Parent != nil {
			body["parent"] = issueRef(*is.Parent)
		}
		project := map[string]replayArg{"project": {Lit: url.PathEscape(pl.p.Project)}}
		act.Stages = [][]*replayReq{
			{{Method: "POST", Path: "/api/v2/issues", Body: body, Person: person, Produces: []replayProduce{
				{Ref: issueRef(key), Field: "key"}, {Ref: replayRef{idArtifact, docID}, Field: "primary_artifact_id"}}}},
			{{Method: "GET", Path: "/api/v2/projects/{project}/architecture-sources?" + firstPage, Params: project}},
		}
		act.Doc = docID
		pl.docs[docID] = &rpDoc{text: spec, size: size}
		pl.issueDocs[key] = append(pl.issueDocs[key], docID)
		pl.bornAt[docID] = offset
		var snap map[string]json.RawMessage
		_ = json.Unmarshal(ev.Payload, &snap)
		pl.snap[key] = snap
		if is.Claim != nil {
			pl.claim[key] = &is.Claim.Actor
		}
	case evArtifactCreated:
		c, err := decodePayload[rpArtifactCreated](ev)
		if err != nil {
			return nil, "", err
		}
		a := c.Artifact
		size, summary := 0, ""
		var mime *string
		if len(a.Versions) > 0 {
			if a.Versions[0].Size != nil {
				size = *a.Versions[0].Size
			}
			if a.Versions[0].Summary != nil {
				summary = *a.Versions[0].Summary
			}
			mime = a.Versions[0].MIME
		}
		produce := []replayProduce{{Ref: replayRef{idArtifact, a.ID}, Field: "artifact.id"}}
		act.Doc = a.ID
		if a.Kind != "doc" {
			act.Kind = rkFileCreate
			act.Stages = [][]*replayReq{{fileUpload(key, a.Name, mime, a.ID, size, actor, person, produce)}}
			pl.docs[a.ID] = &rpDoc{file: true, size: size}
			break
		}
		act.Kind = rkDocCreate
		text := ""
		if raw, err := pl.b.readFile(bundleCreatedDir + "/" + a.ID + ".md"); err == nil {
			text = string(raw)
		} else if errors.Is(err, os.ErrNotExist) {
			text = replaySynthDoc(size, replayHash(pl.o.rngSeed, "created", a.ID))
			act.ContentSub = true
		} else {
			return nil, "", fmt.Errorf("bundle created document %s: %w", a.ID, err)
		}
		body := withActor(map[string]any{"name": a.Name, "content": text}, actor)
		if summary != "" {
			body["summary"] = summary
		}
		act.Stages = [][]*replayReq{{{Method: "POST", Path: "/api/v2/issues/{key}/artifacts", Params: keyParams(key), Person: person, Body: body, Produces: produce}}}
		pl.docs[a.ID] = &rpDoc{text: text, size: size}
		pl.issueDocs[key] = append(pl.issueDocs[key], a.ID)
		pl.bornAt[a.ID] = offset
	case evCommentResolved:
		c, err := decodePayload[rpComment](ev)
		if err != nil {
			return nil, "", err
		}
		act.Kind = rkResolve
		act.Stages = [][]*replayReq{{{Method: "PUT", Path: "/api/v2/comments/{id}/state", Params: map[string]replayArg{"id": refArg(replayRef{idComment, c.ID})},
			Person: person, Body: withActor(map[string]any{"state": "resolved"}, actor)}}}
		act.Doc = pl.threadDoc[c.ID]
	case evCommentDeleted:
		c, err := decodePayload[rpComment](ev)
		if err != nil {
			return nil, "", err
		}
		act.Kind = rkCommentDelete
		r := &replayReq{Method: "DELETE", Path: "/api/v2/comments/{id}", Params: map[string]replayArg{"id": refArg(replayRef{idComment, c.ID})}, Person: person}
		if actor != nil {
			r.Body = map[string]any{"actor": actor}
		}
		act.Stages = [][]*replayReq{{r}}
		act.Doc = pl.threadDoc[c.ID]
	case evMessageCreated:
		m, err := decodePayload[rpMessage](ev)
		if err != nil {
			return nil, "", err
		}
		post := &replayReq{Method: "POST", Path: "/api/v2/issues/{key}/messages", Params: keyParams(key), Person: person,
			Body: withActor(map[string]any{"body": loggedBody(m.Body, m.DeletedAt)}, actor)}
		if m.DeletedAt != nil {
			pl.p.Counts.DeletedBodies[ev.Type]++
			post.Produces = []replayProduce{{Ref: replayRef{idMessage, m.ID}, Field: "id"}}
			pl.messages[m.ID] = true
		}
		if strings.HasPrefix(ev.Actor.ID, replayDaemonPrefix) {
			act.Kind = rkDaemonMessage
			act.Stages = [][]*replayReq{{{Method: "GET", Path: "/api/v2/issues/{key}/events?sort=-seq&limit=200", Params: keyParams(key)}}, {post}}
		} else {
			act.Kind = rkMessage
			act.Stages = [][]*replayReq{{post}}
		}
	case evMessageDeleted:
		m, err := decodePayload[rpMessage](ev)
		if err != nil {
			return nil, "", err
		}
		if !pl.messages[m.ID] {
			return nil, "unseeded_message:" + ev.Type, nil
		}
		act.Kind = rkMessageDelete
		r := &replayReq{Method: "DELETE", Path: "/api/v2/messages/{id}", Params: map[string]replayArg{"id": refArg(replayRef{idMessage, m.ID})}, Person: person}
		if actor != nil {
			r.Body = map[string]any{"actor": actor}
		}
		act.Stages = [][]*replayReq{{r}}
	case evAskOpened, evAskAnswered, evAskResolved:
		a, err := decodePayload[rpAsk](ev)
		if err != nil {
			return nil, "", err
		}
		askParams := map[string]replayArg{"id": refArg(replayRef{idAsk, a.ID})}
		act.Ask = a.ID
		readAsk := func(who string) *replayReq {
			return &replayReq{Method: "GET", Path: "/api/v2/asks/{id}", Params: askParams, Person: who, ReadsBase: true}
		}
		if a.BlockID != nil && a.BlockArtifact != nil {
			pl.askDoc[a.ID] = a.BlockArtifact.ID
		}
		switch ev.Type {
		case evAskOpened:
			if a.WithdrawnAnswer != nil {
				act.Kind = rkAskWithdraw
				act.Doc = pl.askDoc[a.ID]
				who := a.WithdrawnAnswer.User
				if who == "" {
					who = person
				}
				revision, _ := askRevisionRef(a.ID, a.WithdrawnAnswer)
				expected := pl.replayedAnswerAt(a.ID, a.WithdrawnAnswer, replaySeededAnswerAt{
					Ref: revision, Recorded: a.WithdrawnAnswer.At.UTC(),
				})
				act.Stages = [][]*replayReq{
					{readAsk(who)},
					{{Method: "PUT", Path: "/api/v2/asks/{id}/state", Params: askParams, Person: who,
						Body: map[string]any{"state": "open", "expected_answer_at": expected}}},
				}
				break
			}
			act.Kind = rkAskOpen
			options := make([]any, 0, len(a.Options))
			for _, o := range a.Options {
				options = append(options, map[string]any{"label": o.Label, "description": o.Description})
			}
			body := withActor(map[string]any{"question": a.Question, "kind": a.Kind, "options": options, "multiple": a.Multiple, "urgency": a.Urgency}, actor)
			if a.Anchor != nil {
				body["anchor"] = map[string]any{"artifact": replayRef{idArtifact, a.Anchor.ArtifactID}, "quote": a.Anchor.Quote}
				act.Doc = a.Anchor.ArtifactID
			}
			act.Stages = [][]*replayReq{{{Method: "POST", Path: "/api/v2/issues/{key}/asks", Params: keyParams(key), Person: person, Body: body,
				Produces: []replayProduce{{Ref: replayRef{idAsk, a.ID}, Field: "id"}}}}}
		case evAskAnswered:
			act.Kind = rkAskAnswer
			who := ev.Actor.ID
			body := map[string]any{"state": "answered", "selected": []string{}, "expected_edited_at": replayPrevEditedAt{}}
			if a.Answer != nil {
				who = a.Answer.User
				if a.Answer.Selected != nil {
					body["selected"] = a.Answer.Selected
				}
				if a.Answer.Text != nil {
					body["text"] = *a.Answer.Text
				}
			}
			if a.PreviousAnswer != nil {
				body["expected_answer_at"] = pl.replayedAnswerAt(a.ID, a.PreviousAnswer, replayAnswerAt{})
			}
			write := &replayReq{Method: "PUT", Path: "/api/v2/asks/{id}/state", Params: askParams, Person: who, Body: body}
			if revision, ok := askRevisionRef(a.ID, a.Answer); ok && !pl.askRevisions[revision] {
				write.Produces = []replayProduce{{Ref: revision, Field: "answer.at"}}
				pl.askRevisions[revision] = true
			}
			act.Stages = [][]*replayReq{{readAsk(who)}, {write}}
			act.Doc = pl.askDoc[a.ID]
		default:
			act.Kind = rkAskResolve
			body := map[string]any{}
			if a.Resolution != nil {
				body["state"], body["reason"] = a.Resolution.Kind, a.Resolution.Reason
			}
			act.Stages = [][]*replayReq{{{Method: "PUT", Path: "/api/v2/asks/{id}/state", Params: askParams, Person: person, Body: withActor(body, actor)}}}
			act.Doc = pl.askDoc[a.ID]
		}
	case evIssueClaimed:
		c, err := decodePayload[rpClaimed](ev)
		if err != nil {
			return nil, "", err
		}
		act.Kind = rkClaim
		claimer := ev.Actor
		if c.Claim != nil {
			claimer = c.Claim.Actor
			pl.claim[key] = &c.Claim.Actor
		}
		cp, ca := actorFor(claimer)
		act.Stages = [][]*replayReq{{{Method: "PUT", Path: "/api/v2/issues/{key}/claim", Params: keyParams(key), Person: cp, Body: withActor(map[string]any{}, ca)}}}
	default:
		return nil, "unhandled:" + ev.Type, nil
	}
	return act, "", nil
}

const replayedFileSuffix = " (replayed file)"

func replayFileName(recorded string) string {
	if model.RoleOfDocumentSlug(model.ArtifactSlug(recorded)) == "" {
		return recorded
	}
	return recorded + replayedFileSuffix
}

func fileUpload(key, name string, mime *string, seed string, size int, actor map[string]any, person string, produce []replayProduce) *replayReq {
	m := "application/octet-stream"
	if mime != nil && *mime != "" {
		m = *mime
	}
	return &replayReq{Method: "POST", Path: "/api/v2/issues/{key}/artifacts", Params: keyParams(key), Person: person, Produces: produce,
		File: &replayFile{Name: replayFileName(name), MIME: m, Seed: seed, Size: size, Actor: actor}}
}

func stateSnapshot(is *replayIssue) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	if is == nil {
		return out
	}
	put := func(k string, v any) {
		b, _ := json.Marshal(v)
		out[k] = b
	}
	put("title", is.Title)
	put("status", is.Status)
	put("parent", is.Parent)
	put("priority", is.Priority)
	put("labels", nonNil(is.Labels))
	put("route", is.Route)
	put("blocked_by", nonNil(is.BlockedBy))
	return out
}

func sameJSON(a, b json.RawMessage) bool {
	norm := func(x json.RawMessage) string {
		if len(bytes.TrimSpace(x)) == 0 {
			return "null"
		}
		var buf bytes.Buffer
		if json.Compact(&buf, x) != nil {
			return string(x)
		}
		return buf.String()
	}
	return norm(a) == norm(b)
}

func nullIfEmpty(x json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(x)) == 0 {
		return json.RawMessage("null")
	}
	return x
}

func anchorQuote(text string, bm *replayBlockMap, blockID, quote string, rngSeed uint64, docID, itemID string) (string, bool) {
	if quote != "" && strings.Count(text, quote) == 1 && strings.Count(scanMarkdown(text).rendered, renderedLine(quote)) <= 1 {
		return quote, false
	}
	q, _, err := substituteAnchor(text, bm, blockID, quote, rngSeed, docID, itemID)
	if err != nil {
		return "", false
	}
	return q, true
}

func replaySynthDoc(n int, salt uint64) string {
	if n <= 0 {
		return ""
	}
	r := rand.New(rand.NewPCG(salt, 0x7265706c6179))
	var b strings.Builder
	for k := 0; b.Len() < n; k++ {
		if k > 0 {
			if k%5 == 0 {
				b.WriteString("\n\n")
			} else {
				b.WriteByte(' ')
			}
		}
		fmt.Fprintf(&b, "Replay note %d", k)
		for range 6 + r.IntN(6) {
			b.WriteByte(' ')
			b.WriteString(words[r.IntN(len(words))])
		}
		b.WriteByte('.')
	}
	s := b.String()[:n]
	if last := s[len(s)-1]; last == ' ' || last == '\n' {
		s = s[:n-1] + "x"
	}
	return s
}

func (pl *replayPlanner) planReads(key string, eventID int64, offset time.Duration) []*replayAction {
	eid := strconv.FormatInt(eventID, 10)
	whole, frac := math.Modf(pl.o.reads)
	n := int(whole)
	if frac > 0 && replayUnit(pl.o.rngSeed, "reads", eid) < frac {
		n++
	}
	reads := make([]*replayAction, 0, n)
	for j := range n {
		u := replayUnit(pl.o.rngSeed, "read-kind", eid, strconv.Itoa(j))
		at := max(pl.o.from, offset-time.Duration(n-j)*replayReadSpacing)
		reads = append(reads, pl.readAction(key, pl.o.mix.pick(u), eid, j, at))
	}
	return reads
}

func (pl *replayPlanner) readAction(key, kind, eid string, j int, at time.Duration) *replayAction {
	act := &replayAction{Offset: at, Issue: key, Kind: kind}
	pick := func(ids []string, what string) string {
		n := len(ids)
		for n > 0 {
			if born, ok := pl.bornAt[ids[n-1]]; !ok || born < at {
				break
			}
			n--
		}
		if n == 0 {
			return ""
		}
		return ids[int(replayHash(pl.o.rngSeed, what, eid, strconv.Itoa(j))%uint64(n))]
	}
	params := keyParams(key)
	issueURI := map[string]replayArg{"key_ref": {Ref: new(issueRef(key)), URI: true}}
	switch kind {
	case rkDocRead:
		if doc := pick(pl.issueDocs[key], "docread"); doc != "" {
			withDoc := map[string]replayArg{"key": params["key"], "id": refArg(replayRef{idArtifact, doc})}
			act.Stages = [][]*replayReq{{getIssue(key)}, {
				{Method: "GET", Path: documentRead, Params: withDoc},
				{Method: "GET", Path: "/api/v2/issues/{key}/comments?artifact={id}&" + firstPage, Params: withDoc},
			}}
			return act
		}
	case rkCommentRef:
		if c := pick(pl.issueComments[key], "commentref"); c != "" {
			cref := replayRef{idComment, c}
			uri := map[string]replayArg{"comment_ref": {Ref: new(issueRef(key)), Sub: &cref, URI: true}}
			act.Stages = [][]*replayReq{
				{{Method: "GET", Path: "/api/v2/comments/{id}", Params: map[string]replayArg{"id": refArg(cref)}}},
				{{Method: "GET", Path: "/api/v2/references?to={comment_ref}&" + firstPage, Params: uri},
					{Method: "GET", Path: "/api/v2/references?from={comment_ref}&" + firstPage, Params: uri}},
			}
			return act
		}
	case rkSearch:
		h := replayHash(pl.o.rngSeed, "search", eid, strconv.Itoa(j))
		q := words[h%uint64(len(words))] + "+" + words[(h>>20)%uint64(len(words))]
		act.Stages = [][]*replayReq{{{Method: "GET", Path: "/api/v2/search-results?q={q}&project={project}&limit=20&offset=0",
			Params: map[string]replayArg{"q": {Lit: q}, "project": {Lit: url.QueryEscape(pl.p.Project)}}}}}
		return act
	}
	act.Kind = rkRead
	read := getIssue(key)
	read.Path += "?include=open_asks,progress,reach"
	last := []*replayReq{{Method: "GET", Path: "/api/v2/references?to={key_ref}&" + firstPage, Params: issueURI},
		{Method: "GET", Path: "/api/v2/references?from={key_ref}&" + firstPage, Params: issueURI}}
	act.Stages = [][]*replayReq{
		{read, {Method: "GET", Path: "/api/v2/issues/{key}/references?relation=links&" + firstPage, Params: params},
			{Method: "GET", Path: "/api/v2/issues/{key}/references?relation=linked_from&" + firstPage, Params: params}},
		{{Method: "GET", Path: "/api/v2/issues/{key}/events?after={after}&limit=10", Params: map[string]replayArg{"key": params["key"], "after": {After: true}}}},
		last,
	}
	if c := pl.claim[key]; c != nil && c.Kind == "session" {
		for offset := 0; offset < pl.o.roster; offset += listPageRows {
			page := &replayReq{Method: "GET", Path: fmt.Sprintf("/api/v2/agents?limit=%d&offset=%d", listPageRows, offset)}
			if offset == 0 {
				act.Stages[2] = append(act.Stages[2], page)
				continue
			}
			act.Stages = append(act.Stages, []*replayReq{page})
		}
	}
	return act
}

type replayPlanOutput struct {
	Inputs replayInputs     `json:"inputs"`
	Counts replayPlanCounts `json:"counts"`
}

func runReplayPlan(args []string) error {
	fs := newCommandFlagSet("replay-plan", flag.ContinueOnError)
	rf := registerReplayFlags(fs)
	rngSeed := fs.Uint64("rng-seed", 1, "seed of the issue sampling, the reads and the upload split")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	o, err := rf.options(*rngSeed)
	if err != nil {
		return err
	}
	b, p, err := loadReplay(o)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(replayPlanOutput{Inputs: o.inputsRecord(b), Counts: p.Counts})
}

func (o replayOptions) inputsRecord(b *replayBundle) replayInputs {
	return replayInputs{RateFactor: o.rate, ReadsPerWrite: o.reads, ReadMix: o.mix.asMap(), UploadShare: o.uploads, RNGSeed: o.rngSeed,
		FromS: o.from.Seconds(), ToS: o.to.Seconds(), BundleSHA256: b.MetaSHA256}
}

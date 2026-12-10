package cijobs

import (
	"bytes"
	"cmp"
	"compress/flate"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The private encoder input stream: one line for each counted message whose own collected record
// the inventory's replay sized, or for an actual record that represents counted messages without
// one. It names private repositories and parts, so it stays in private scratch and Dispatch.
const (
	EncoderInputSchema  = "ci-encoder-input-v2"
	EncoderInputFile    = "ci-encoder-input.json"
	encoderProgressFile = "ci-encoder-input-progress.json"
	encoderPartPrefix   = "ci-encoder-input"
	encoderOpenPart     = encoderPartPrefix + "-open.jsonl"
)

// RepresentationRule is how a consumer of the stream represents the counted mass of a component
// that has no record of its own (Represented), since a template is never encoded.
const RepresentationRule = "MODEL: a counted message without a collected record of its own component takes the compact size of the collected records of the same kind and action in the stream, each distinct record carrying an equal share M/S of that mass; with no record of that action, the kind's distinct records; with no collected record of the kind, its compact size is not known. A template is never encoded."

// EncoderInputLine is one message's encoder input: the original record as its answer held it, the
// answer's part, hash, sequence and record id, the repository's own object, explicit framing and
// the counted populations the line stands for.
type EncoderInputLine struct {
	Line         int64               `json:"line"`
	Kind         string              `json:"kind"`
	Action       string              `json:"action"`
	Record       json.RawMessage     `json:"record"`
	RecordSHA256 string              `json:"record_sha256"`
	Source       InputSource         `json:"source"`
	Repository   EncoderRepository   `json:"repository"`
	Framing      EncoderFraming      `json:"framing"`
	Weights      []RepresentedWeight `json:"weights"`
	Inputs       []string            `json:"inputs"`
}

// EncoderRepository is a repository's identity as a retained object names it: the run list's own
// repository object, else the installation list's. ID is that object's id member as written, and
// is absent where no retained object holds one.
type EncoderRepository struct {
	Name   string          `json:"name"`
	ID     json.RawMessage `json:"id,omitempty"`
	Source InputSource     `json:"source"`
	Mark   string          `json:"mark"`
}

// EncoderFraming is a line's Envelope framing. Every value is a deterministic synthetic model of
// the widths the producer writes; the issued time is the counted action's own time.
type EncoderFraming struct {
	Version  string `json:"version"`
	GUID     string `json:"delivery_guid"`
	EventID  string `json:"event_id"`
	TraceID  string `json:"trace_id"`
	IssuedAt int64  `json:"issued_at"`
	Mark     string `json:"mark"`
}

func syntheticFraming(line int64, at time.Time) EncoderFraming {
	return EncoderFraming{Version: CommonFraming, GUID: fmt.Sprintf("00000000-0000-4000-8000-%012x", line), EventID: fmt.Sprintf("%032x", 2*line-1), TraceID: fmt.Sprintf("%032x", 2*line), IssuedAt: at.UnixMilli(), Mark: Model}
}

// RepresentedWeight is the counted mass of one repository/action/component a line stands for, with
// the inventory's own used-input ids (count, timing, weight and size population) of that component.
type RepresentedWeight struct {
	Repository string   `json:"repository"`
	Axis       string   `json:"axis"`
	Component  string   `json:"component"`
	Messages   float64  `json:"messages"`
	Mark       string   `json:"mark"`
	Inputs     []string `json:"inputs"`
}

// RepresentedMass is counted mass with no line of its own record: RepresentationRule names how a
// consumer represents it. It is never expanded into lines.
type RepresentedMass struct {
	Repository string   `json:"repository"`
	Axis       string   `json:"axis"`
	Component  string   `json:"component"`
	Messages   float64  `json:"messages"`
	Mark       string   `json:"mark"`
	Basis      string   `json:"basis"`
	Inputs     []string `json:"inputs"`
}

// EncoderStreamKind keeps a kind's unique source records, its input lines and its represented
// mass apart: the three are different numbers.
type EncoderStreamKind struct {
	Kind                string  `json:"kind"`
	Lines               int64   `json:"lines"`
	SourceRecords       int     `json:"source_records"`
	LineMessages        float64 `json:"line_messages"`
	RepresentedMessages float64 `json:"represented_messages"`
}

// EncoderStreamComponent reconciles one repository/action/component of the stream with the
// inventory's counted total: line weights plus represented mass equal Counted. Inputs are the
// inventory's used-input ids of that component, kept for a component the stream holds no line
// of too, so a used modelled zero is not lost with its lines.
type EncoderStreamComponent struct {
	Repository          string   `json:"repository"`
	Axis                string   `json:"axis"`
	Component           string   `json:"component"`
	Lines               int64    `json:"lines"`
	SourceRecords       int      `json:"source_records"`
	LineMessages        float64  `json:"line_messages"`
	RepresentedMessages float64  `json:"represented_messages"`
	Counted             float64  `json:"counted"`
	Inputs              []string `json:"inputs"`
}

// EncoderStreamManifest pins a finished stream: the inventory, private map, population and states
// it was replayed from, its framing, its parts in order and its reconciliation tables.
type EncoderStreamManifest struct {
	Schema           string                   `json:"schema"`
	Complete         bool                     `json:"complete"`
	InventorySHA256  string                   `json:"inventory_sha256"`
	PrivateSHA256    string                   `json:"private_sha256"`
	PopulationSHA256 string                   `json:"population_sha256"`
	States           []StateEvidence          `json:"states"`
	Framing          string                   `json:"framing"`
	Parts            []DataPart               `json:"parts"`
	Lines            int64                    `json:"lines"`
	UsedInputs       []UsedInput              `json:"used_inputs"`
	Representation   string                   `json:"representation"`
	Represented      []RepresentedMass        `json:"represented"`
	Kinds            []EncoderStreamKind      `json:"kinds"`
	Components       []EncoderStreamComponent `json:"components"`
	Problems         []string                 `json:"problems,omitempty"`
}

// SHA256 is the stream's identity: the hash of its manifest as the stream pass writes it.
func (m EncoderStreamManifest) SHA256() (string, error) {
	raw, err := encodeIndented(m)
	if err != nil {
		return "", err
	}
	return sha256Hex(raw), nil
}

func (m EncoderStreamManifest) validate() error {
	if m.Schema != EncoderInputSchema || !m.Complete || m.Framing != CommonFraming {
		return errors.New("the encoder input stream is not a complete " + EncoderInputSchema + " stream on the common framing")
	}
	rows := int64(0)
	for _, p := range m.Parts {
		if filepath.Base(p.Path) != p.Path || !strings.HasPrefix(p.Path, encoderPartPrefix+"-") || !strings.HasSuffix(p.Path, ".jsonl.gz") || p.Rows <= 0 || !sha256Pattern.MatchString(p.SHA256) {
			return fmt.Errorf("stream part %q is not a named, hashed part", p.Path)
		}
		rows += int64(p.Rows)
	}
	if rows != m.Lines {
		return fmt.Errorf("the stream's parts hold %d lines; its manifest names %d", rows, m.Lines)
	}
	return nil
}

// encoderInputUses are the stream's own inputs, by id. Each line names those it uses; the
// manifest defines each used one once.
var encoderInputUses = map[string]UsedInput{
	"encoder-input#framing":                      {Purpose: "Envelope framing", Mark: Model, Reason: "The delivery GUID, event id, trace id and issued time are deterministic synthetic values of the widths the producer writes (36, 32, 32 and 13 characters); the issued time is the counted action's own time. No delivery was captured."},
	"encoder-input#common-framing":               {Purpose: "subject and header basis", Mark: Model, Reason: StoredBasis},
	"encoder-input#record-at-completed":          {Purpose: "record state", Mark: Measured, Reason: "The retained REST object describes the record's final state, the state its completed action carries."},
	"encoder-input#record-before-completed":      {Purpose: "record state", Mark: Model, Reason: "The retained REST object describes the record's final state; using it at an earlier action is an action-time representation, not a capture of that action's webhook."},
	"encoder-input#representative-record":        {Purpose: "representation", Mark: Model, Reason: "A collected record of the same kind stands for counted messages without their own record: an Actions check record for its repository's Actions-job check-run copies (M/S each), or a run's lowest-numbered job for an approval no deployment joins to a job."},
	"encoder-input#repository-run-list":          {Purpose: "repository identity", Mark: Measured, Reason: "The repository object of the repository's own run list: its name and integer id."},
	"encoder-input#repository-installation-list": {Purpose: "repository identity", Mark: Measured, Reason: "The repository object of the installation's repository list, for a repository whose run list holds none."},
	"encoder-input#repository-unrecorded":        {Purpose: "repository identity", Mark: Model, Reason: "No retained repository object holds this repository's id, so the line names none and no encoder can encode it."},
}

func encoderInputDefinition(id string) UsedInput {
	u := encoderInputUses[id]
	u.ID, u.SizeOrWeightUse = id, true
	return u
}

// EncoderStreamOptions names the pinned inventory a stream reconciles to, its evidence and the
// private directory the pass owns. Budget bounds one invocation; a later one resumes from the
// hash-bound progress in Out.
type EncoderStreamOptions struct {
	Dir       string
	Parts     string
	States    []string
	Inventory string
	Private   string
	Out       string
	Budget    time.Duration
	PartBytes int64
	Now       func() time.Time
}

// DefaultStreamBudget bounds one stream invocation inside the pod's three-minute bound.
const DefaultStreamBudget = 150 * time.Second

var errStreamIdentity = errors.New("the output directory holds the progress of another stream")

// streamIdentity is everything a stream's bytes depend on; resumed progress must name it exactly.
type streamIdentity struct {
	Schema           string          `json:"schema"`
	InventorySHA256  string          `json:"inventory_sha256"`
	PrivateSHA256    string          `json:"private_sha256"`
	PopulationSHA256 string          `json:"population_sha256"`
	States           []StateEvidence `json:"states"`
	Framing          string          `json:"framing"`
	PartBytes        int64           `json:"part_bytes"`
}

type pinnedState struct {
	id       string
	saved    State
	evidence StateEvidence
	uploaded uint64
}

type pinnedStream struct {
	identity   streamIdentity
	inventory  Inventory
	ids        *opaqueIDs
	window     ReadingWindow
	discovery  time.Time
	parts      string
	population Population
	states     []pinnedState
}

// pinStream reads the inventory, its private map and the evidence the inventory names, and holds
// each to the hash the inventory or map records for it.
func pinStream(o EncoderStreamOptions) (*pinnedStream, error) {
	raw, err := os.ReadFile(o.Inventory)
	if err != nil {
		return nil, err
	}
	inv, _, err := ReadInventory(o.Inventory)
	if err != nil {
		return nil, fmt.Errorf("read the inventory: %w", err)
	}
	if inv.Framing == nil || inv.Framing.Version != CommonFraming {
		return nil, errors.New("the inventory has no current common framing basis: re-summarize it from its saved parts")
	}
	praw, err := os.ReadFile(o.Private)
	if err != nil {
		return nil, err
	}
	var private PrivateInventory
	if err = json.Unmarshal(praw, &private); err != nil {
		return nil, fmt.Errorf("decode the private map: %w", err)
	}
	if private.InventorySHA256 != sha256Hex(raw) {
		return nil, errors.New("the private map was written for another inventory")
	}
	key, err := hex.DecodeString(private.Key)
	if err != nil || len(key) != 32 {
		return nil, errors.New("the private map holds no 32-byte opaque id key")
	}
	ids, err := newOpaqueIDs(key)
	if err != nil {
		return nil, err
	}
	names := map[string]PrivateName{}
	for _, n := range private.Names {
		names[n.ID] = n
	}
	population, err := readPopulation(o.Dir)
	if err != nil {
		return nil, fmt.Errorf("read population.json: %w", err)
	}
	if sum, err := fileSHA256(filepath.Join(o.Dir, "population.json")); err != nil || sum != inv.Evidence.PopulationSHA256 {
		return nil, fmt.Errorf("population.json is not the file the inventory was built from: %v", err)
	}
	p := &pinnedStream{inventory: inv, ids: ids, window: ReadingWindow{From: inv.Window.Start, To: inv.Window.End}, discovery: inv.Window.DiscoveryStart, parts: o.Parts, population: population}
	if p.parts == "" {
		p.parts = o.Dir
	}
	target := o.PartBytes
	if target <= 0 || target > DefaultPartBytes {
		target = DefaultPartBytes
	}
	p.identity = streamIdentity{Schema: EncoderInputSchema, InventorySHA256: sha256Hex(raw), PrivateSHA256: sha256Hex(praw), PopulationSHA256: inv.Evidence.PopulationSHA256, States: inv.Evidence.States, Framing: CommonFraming, PartBytes: target}
	explicit := map[string]string{}
	for _, path := range o.States {
		s, err := LoadState(path)
		if err != nil {
			return nil, err
		}
		explicit[s.Installation] = path
	}
	uploaded := map[string]uint64{}
	for _, i := range inv.Population.Installations {
		uploaded[i.ID] = i.UploadedThroughSeq
	}
	for _, ev := range inv.Evidence.States {
		name, ok := names[ev.Installation]
		if !ok || name.Kind != "installation" {
			return nil, fmt.Errorf("the private map does not name installation %s", ev.Installation)
		}
		path, ok := explicit[name.Name]
		if !ok {
			path = filepath.Join(o.Dir, StateName(name.Name))
		}
		if sum, err := fileSHA256(path); err != nil || sum != ev.SHA256 {
			return nil, fmt.Errorf("the state of installation %s is not the one the inventory was built from: %v", ev.Installation, err)
		}
		saved, err := LoadState(path)
		if err != nil {
			return nil, err
		}
		if saved.Installation != name.Name {
			return nil, fmt.Errorf("the state file of installation %s names another installation", ev.Installation)
		}
		p.states = append(p.states, pinnedState{id: name.Name, saved: saved, evidence: ev, uploaded: uploaded[ev.Installation]})
	}
	return p, nil
}

// installationRepositories reads each repository object of an installation's repository-list
// answers, with its part, answer and name, from parts whose hashes population.json records.
func (p *pinnedStream) installationRepositories(id string) (map[string]EncoderRepository, error) {
	out := map[string]EncoderRepository{}
	installation, err := findInstallation(&p.population, id)
	if err != nil {
		return nil, err
	}
	for _, part := range installation.Parts {
		if err := verifyPart(p.parts, part); err != nil {
			return nil, fmt.Errorf("repository-list part %s: %w", part.Name, err)
		}
		if err := walkRawPart(filepath.Join(p.parts, part.Name), func(a Answer) error {
			if a.Purpose != "installation-repositories" || a.Status != 200 {
				return nil
			}
			var body struct {
				Repos []json.RawMessage `json:"repositories"`
			}
			if err := json.Unmarshal(a.Body, &body); err != nil {
				return err
			}
			for _, raw := range body.Repos {
				var repo struct {
					Name string          `json:"full_name"`
					ID   json.RawMessage `json:"id"`
				}
				if err := json.Unmarshal(raw, &repo); err != nil {
					return err
				}
				if _, seen := out[repo.Name]; seen || repo.Name == "" {
					continue
				}
				identity := EncoderRepository{Name: repo.Name, Source: InputSource{Part: part.Name, SHA256: part.SHA256, Seq: a.Seq, Record: "installation-repository:" + repo.Name}, Mark: Measured}
				if len(repo.ID) > 0 && string(repo.ID) != "null" {
					identity.ID = repo.ID
				}
				out[repo.Name] = identity
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// streamKey is a repository's (private name) action component.
type streamKey struct{ Repository, Axis, Component string }

// encoderStreamWriter holds one pass's lines, parts and represented mass, and the one flate
// writer and reader, with their buffers, that compress every kept record and read it back.
type encoderStreamWriter struct {
	parts       *streamParts
	ids         *opaqueIDs
	window      ReadingWindow
	line        int64
	represented map[streamKey]float64
	order       []streamKey
	err         error
	deflate     *flate.Writer
	packed      bytes.Buffer
	inflate     io.ReadCloser
	kept        bytes.Reader
	record      bytes.Buffer
}

// keptRecord is a record's bytes as the stream pass keeps them until its line is written:
// flate-compressed at level 1. The pass keeps every run of a repository's window until the run is
// flushed, and a run object compresses about seven times.
type keptRecord []byte

// pack is raw as the pass keeps it. A failure of the reused writer becomes the writer's error and
// keeps nothing, so the pass stops before any line or checkpoint could read the record.
func (w *encoderStreamWriter) pack(raw []byte) keptRecord {
	if w.err != nil {
		return nil
	}
	w.packed.Reset()
	if w.deflate == nil {
		if w.deflate, w.err = flate.NewWriter(&w.packed, flate.BestSpeed); w.err != nil {
			return nil
		}
	} else {
		w.deflate.Reset(&w.packed)
	}
	_, err := w.deflate.Write(raw)
	if w.err = errors.Join(err, w.deflate.Close()); w.err != nil {
		return nil
	}
	return bytes.Clone(w.packed.Bytes())
}

// open is kept's record, read back into the writer's reused buffer: the bytes are valid until the
// next call.
func (w *encoderStreamWriter) open(kept keptRecord) ([]byte, error) {
	w.kept.Reset(kept)
	if w.inflate == nil {
		w.inflate = flate.NewReader(&w.kept)
	} else if err := w.inflate.(flate.Resetter).Reset(&w.kept, nil); err != nil {
		return nil, err
	}
	w.record.Reset()
	if _, err := w.record.ReadFrom(w.inflate); err != nil {
		return nil, err
	}
	return w.record.Bytes(), nil
}

// repoStream is one repository's view of the writer during replay.
type repoStream struct {
	w          *encoderStreamWriter
	name       string
	state      *RepoState
	runList    *EncoderRepository
	listed     *EncoderRepository
	actions    map[string]float64
	reps       map[string][]streamRepresentative
	checksDone bool
}

type streamRepresentative struct {
	source InputSource
	raw    keptRecord
	at     time.Time
}

func (h *repoStream) fromRunList(object json.RawMessage, source InputSource) {
	var repo struct {
		ID json.RawMessage `json:"id"`
	}
	identity := EncoderRepository{Name: h.name, Source: source, Mark: Measured}
	if json.Unmarshal(object, &repo) == nil && len(repo.ID) > 0 && string(repo.ID) != "null" {
		identity.ID = bytes.Clone(repo.ID)
		h.runList = &identity
	}
}

// repository is the line's repository identity and the input that names where it came from.
func (h *repoStream) repository() (EncoderRepository, string) {
	switch {
	case h.runList != nil:
		return *h.runList, "encoder-input#repository-run-list"
	case h.listed != nil && h.listed.ID != nil:
		r := *h.listed
		r.Name = h.name
		return r, "encoder-input#repository-installation-list"
	}
	return EncoderRepository{Name: h.name, Mark: Model}, "encoder-input#repository-unrecorded"
}

func (h *repoStream) skipped() bool {
	return h.w.err != nil || h.state != nil && (h.state.Unreadable || h.state.Excluded != "")
}

// emit writes one line for the counted messages of component at axis that the record stands for.
// The kept record is read back here alone; a failed read is the writer's error, never a line.
func (h *repoStream) emit(axis, component string, weight float64, source InputSource, kept keptRecord, at time.Time, representative bool) {
	w := h.w
	if h.skipped() || weight <= 0 {
		return
	}
	if len(kept) == 0 {
		w.err = fmt.Errorf("%s %s: the counted record %s holds no retained bytes", h.name, axis, source.Record)
		return
	}
	raw, err := w.open(kept)
	if err != nil {
		w.err = fmt.Errorf("%s %s: read back the counted record %s: %w", h.name, axis, source.Record, err)
		return
	}
	kind, action, _ := strings.Cut(axis, ".")
	repo, repoInput := h.repository()
	state := "encoder-input#record-before-completed"
	if action == "completed" {
		state = "encoder-input#record-at-completed"
	}
	inputs := []string{"encoder-input#common-framing", "encoder-input#framing", repoInput, state}
	if representative {
		inputs = append(inputs, "encoder-input#representative-record")
	}
	slices.Sort(inputs)
	if at.IsZero() {
		at = w.window.From
	}
	w.line++
	line := EncoderInputLine{Line: w.line, Kind: kind, Action: action, Record: raw, RecordSHA256: sha256Hex(raw), Source: source, Repository: repo, Framing: syntheticFraming(w.line, at), Weights: []RepresentedWeight{h.weight(axis, component, weight, representative)}, Inputs: inputs}
	w.err = w.parts.add(line)
}

func (h *repoStream) weight(axis, component string, messages float64, representative bool) RepresentedWeight {
	rule := componentRules[countKey{axis, component}]
	mark := Measured
	if representative || component == otherApps || rule.CountMark == Model || rule.TimingMark == Model {
		mark = Model
	}
	return RepresentedWeight{Repository: h.w.ids.id("repository", h.name), Axis: axis, Component: component, Messages: messages, Mark: mark, Inputs: h.w.componentInputs(h.name, axis, component)}
}

// componentInputs are the inventory's own used-input ids of a repository component: its count,
// timing and size-population rules, and the H/S weight of other Apps' check runs.
func (w *encoderStreamWriter) componentInputs(repo, axis, component string) []string {
	rule := componentRules[countKey{axis, component}]
	ids := []string{w.ids.id("input", repo+"#"+rule.countID), w.ids.id("input", repo+"#"+rule.timingID), w.ids.id("input", repo+"#"+axis+"#"+component+"#size-population")}
	if component == otherApps {
		ids = append(ids, w.ids.id("input", repo+"#"+axis+"#"+otherApps+"#weight"))
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// represent records counted mass that has no record of its own component.
func (h *repoStream) represent(axis, component string, messages float64) {
	if h.skipped() || messages <= 0 {
		return
	}
	key := streamKey{h.name, axis, component}
	if _, ok := h.w.represented[key]; !ok {
		h.w.order = append(h.w.order, key)
	}
	h.w.represented[key] += messages
}

func (h *repoStream) representative(axis string, source InputSource, raw keptRecord, at time.Time) {
	h.reps[axis] = append(h.reps[axis], streamRepresentative{source: source, raw: raw, at: at})
}

// finishChecks gives each Actions check record of the repository an equal share of its
// Actions-job copy count, as the raw distribution does; with none, that count is represented.
func (h *repoStream) finishChecks() {
	for _, axis := range checkAxes {
		total, reps := h.actions[axis], h.reps[axis]
		if total <= 0 {
			continue
		}
		if len(reps) == 0 {
			h.represent(axis, actionsJobs, total)
			continue
		}
		for _, rep := range reps {
			h.emit(axis, actionsJobs, total/float64(len(reps)), rep.source, rep.raw, rep.at, true)
		}
	}
	h.reps, h.checksDone = map[string][]streamRepresentative{}, true
}

// endInstallation represents the Actions copies of a repository whose check reads never finished.
func (h *repoStream) endInstallation() {
	if h.checksDone {
		return
	}
	for _, axis := range checkAxes {
		h.represent(axis, actionsJobs, h.actions[axis])
	}
}

// streamProgress is a paused pass, bound to its identity and to the bytes it has written.
type streamProgress struct {
	Identity     streamIdentity        `json:"identity"`
	Installation int                   `json:"installation"`
	Replay       *replayCheckpoint     `json:"replay,omitempty"`
	Line         int64                 `json:"line"`
	Parts        []DataPart            `json:"parts"`
	Open         DataPart              `json:"open"`
	Represented  []representedProgress `json:"represented"`
	Problems     []string              `json:"problems,omitempty"`
	Done         bool                  `json:"done"`
}

type representedProgress struct {
	Repository string  `json:"repository"`
	Axis       string  `json:"axis"`
	Component  string  `json:"component"`
	Messages   float64 `json:"messages"`
}

// WriteEncoderStream runs or resumes the stream pass: it replays the inventory's own uploaded
// parts through the inventory's own replay, writes each counted record's line, and pauses at an
// answer boundary once Budget has passed. It answers the manifest and true once the stream is
// complete and reconciled with the inventory; until then a later call resumes it. Every resume
// re-reads the inputs by their hashes and the written bytes by theirs.
func WriteEncoderStream(o EncoderStreamOptions) (*EncoderStreamManifest, bool, error) {
	now := o.Now
	if now == nil {
		now = time.Now
	}
	start := now()
	budget := o.Budget
	if budget <= 0 {
		budget = DefaultStreamBudget
	}
	pinned, err := pinStream(o)
	if err != nil {
		return nil, false, err
	}
	progress, err := loadStreamProgress(o.Out, pinned.identity)
	if err != nil {
		return nil, false, err
	}
	if progress.Done {
		m, err := ReadEncoderStream(o.Out)
		if err == nil && (m.InventorySHA256 != pinned.identity.InventorySHA256 || m.PrivateSHA256 != pinned.identity.PrivateSHA256) {
			err = errStreamIdentity
		}
		return &m, err == nil, err
	}
	parts, err := resumeStreamParts(o.Out, encoderPartPrefix, pinned.identity.PartBytes, progress.Parts, progress.Open)
	if err != nil {
		return nil, false, err
	}
	defer parts.release()
	w := &encoderStreamWriter{parts: parts, ids: pinned.ids, window: pinned.window, line: progress.Line, represented: map[streamKey]float64{}}
	for _, r := range progress.Represented {
		key := streamKey{r.Repository, r.Axis, r.Component}
		w.order = append(w.order, key)
		w.represented[key] = r.Messages
	}
	save := func() error {
		open, err := parts.pause()
		if err != nil {
			return err
		}
		progress.Line, progress.Parts, progress.Open = w.line, slices.Clone(parts.parts), open
		progress.Represented = w.representedProgress()
		return atomicStreamedJSON(filepath.Join(o.Out, encoderProgressFile), progress)
	}
	pause := func() bool { return now().Sub(start) >= budget }
	for progress.Installation < len(pinned.states) {
		st := pinned.states[progress.Installation]
		listed, err := pinned.installationRepositories(st.id)
		if err != nil {
			return nil, false, err
		}
		var r *replayer
		from := replayFrom{}
		if progress.Replay != nil {
			if r, err = restoreReplayer(progress.Replay, st.saved, pinned.window); err != nil {
				return nil, false, err
			}
			from = progress.Replay.At
		} else {
			r = newReplayer(st.saved, pinned.window, pinned.discovery, subjectSet{})
		}
		handles := make([]*repoStream, len(r.ev.repos))
		for i := range r.ev.repos {
			state := &r.ev.derived.Repositories[i]
			h := &repoStream{w: w, name: state.Name, state: state, actions: map[string]float64{}, reps: map[string][]streamRepresentative{}}
			if l, ok := listed[state.Name]; ok {
				h.listed = &l
			}
			if progress.Replay != nil {
				h.restore(progress.Replay.Streams[i])
			}
			handles[i] = h
			r.ev.repos[i].stream = h
		}
		paused := r.replay(pinned.parts, true, from, pause)
		if w.err != nil {
			return nil, false, w.err
		}
		if paused {
			if progress.Replay, err = r.checkpoint(handles); err != nil {
				return nil, false, err
			}
			return nil, false, save()
		}
		r.finish()
		for _, h := range handles {
			h.endInstallation()
		}
		if w.err != nil {
			return nil, false, w.err
		}
		if err = st.matches(r.ev); err != nil {
			return nil, false, err
		}
		progress.Problems = append(progress.Problems, r.ev.problems...)
		progress.Installation++
		progress.Replay = nil
		if progress.Installation < len(pinned.states) && pause() {
			return nil, false, save()
		}
	}
	if progress.Parts, err = parts.finish(); err != nil {
		return nil, false, err
	}
	m := EncoderStreamManifest{Schema: EncoderInputSchema, Complete: true, InventorySHA256: pinned.identity.InventorySHA256, PrivateSHA256: pinned.identity.PrivateSHA256, PopulationSHA256: pinned.identity.PopulationSHA256, States: pinned.identity.States, Framing: CommonFraming, Parts: progress.Parts, Lines: w.line, Representation: RepresentationRule, Represented: w.representedMass(), Problems: progress.Problems}
	if err = m.summarize(o.Out); err != nil {
		return nil, false, err
	}
	if err = m.reconcile(pinned.inventory); err != nil {
		return nil, false, err
	}
	raw, err := encodeIndented(m)
	if err != nil {
		return nil, false, err
	}
	if err = writeFileAtomic(filepath.Join(o.Out, EncoderInputFile), raw); err != nil {
		return nil, false, err
	}
	progress.Done, progress.Line, progress.Open, progress.Represented = true, w.line, DataPart{}, w.representedProgress()
	if err = atomicStreamedJSON(filepath.Join(o.Out, encoderProgressFile), progress); err != nil {
		return nil, false, err
	}
	return &m, true, nil
}

// matches holds a finished replay to the evidence the inventory recorded for the installation.
func (st pinnedState) matches(ev *installationEvidence) error {
	if len(ev.parts) != len(st.evidence.Parts) || ev.derived.Seq != st.uploaded {
		return fmt.Errorf("installation %s replays %d parts to answer %d; the inventory counted %d parts to %d", st.evidence.Installation, len(ev.parts), ev.derived.Seq, len(st.evidence.Parts), st.uploaded)
	}
	for i, p := range ev.parts {
		want := st.evidence.Parts[i]
		if p.Size != want.Size || p.SHA256 != want.SHA256 || p.First != want.First || p.Last != want.Last {
			return fmt.Errorf("installation %s part %d is not the part the inventory counted", st.evidence.Installation, i+1)
		}
	}
	return nil
}

func (w *encoderStreamWriter) representedProgress() []representedProgress {
	out := make([]representedProgress, 0, len(w.order))
	for _, key := range w.order {
		out = append(out, representedProgress{key.Repository, key.Axis, key.Component, w.represented[key]})
	}
	return out
}

func (w *encoderStreamWriter) representedMass() []RepresentedMass {
	out := make([]RepresentedMass, 0, len(w.order))
	for _, key := range w.order {
		basis := "Actions-job check-run copies of a repository with no collected Actions check record."
		if key.Component == waitingUnjoined {
			basis = "Approvals no deployment joins to a job, of runs with no collected job."
		}
		out = append(out, RepresentedMass{Repository: w.ids.id("repository", key.Repository), Axis: key.Axis, Component: key.Component, Messages: w.represented[key], Mark: Model, Basis: basis + " " + RepresentationRule, Inputs: w.componentInputs(key.Repository, key.Axis, key.Component)})
	}
	slices.SortFunc(out, compareRepresented)
	return out
}

// compareRepresented orders represented mass by repository, action and component.
func compareRepresented(a, b RepresentedMass) int {
	return cmp.Or(cmp.Compare(a.Repository, b.Repository), cmp.Compare(a.Axis, b.Axis), cmp.Compare(a.Component, b.Component))
}

// loadStreamProgress reads Out's progress, which must name this pass's identity; with none, Out
// must be empty, so no earlier file can stand for one this pass has not written. The progress is
// decoded strictly: one of an earlier format, such as a checkpoint whose plain records sit under
// raw, is refused rather than resumed without the records it holds.
func loadStreamProgress(dir string, identity streamIdentity) (*streamProgress, error) {
	raw, err := os.ReadFile(filepath.Join(dir, encoderProgressFile))
	if errors.Is(err, os.ErrNotExist) {
		if err := freshDirectory(dir); err != nil {
			return nil, err
		}
		return &streamProgress{Identity: identity, Parts: []DataPart{}, Represented: []representedProgress{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var p streamProgress
	if err = strictDataRow(raw, &p); err != nil {
		return nil, fmt.Errorf("decode the stream progress: %w", err)
	}
	a, _ := json.Marshal(p.Identity)
	b, _ := json.Marshal(identity)
	if !bytes.Equal(a, b) {
		return nil, errStreamIdentity
	}
	return &p, nil
}

// summarize recomputes the manifest's lines, sources, masses and used inputs from its parts. Only
// the number of distinct sources is stated, and a large stream has millions of lines, so each set
// keeps a source's 32-byte digest rather than its strings.
func (m *EncoderStreamManifest) summarize(dir string) error {
	type tally struct {
		lines          int64
		sources        map[[sha256.Size]byte]struct{}
		mass, implicit float64
	}
	kinds := map[string]*tally{}
	components := map[[3]string]*tally{}
	get := func(t map[string]*tally, key string) *tally {
		if t[key] == nil {
			t[key] = &tally{sources: map[[sha256.Size]byte]struct{}{}}
		}
		return t[key]
	}
	getc := func(key [3]string) *tally {
		if components[key] == nil {
			components[key] = &tally{sources: map[[sha256.Size]byte]struct{}{}}
		}
		return components[key]
	}
	// The digest hashes each string field after its length and the sequence at a fixed width, so
	// no two sources hash the same bytes.
	var scratch []byte
	digest := func(s InputSource) [sha256.Size]byte {
		scratch = binary.BigEndian.AppendUint64(scratch[:0], uint64(len(s.Part)))
		scratch = append(scratch, s.Part...)
		scratch = binary.BigEndian.AppendUint64(scratch, uint64(len(s.SHA256)))
		scratch = append(scratch, s.SHA256...)
		scratch = binary.BigEndian.AppendUint64(scratch, s.Seq)
		scratch = binary.BigEndian.AppendUint64(scratch, uint64(len(s.Record)))
		scratch = append(scratch, s.Record...)
		return sha256.Sum256(scratch)
	}
	for _, kind := range []string{"workflow_job", "check_run", "workflow_run"} {
		get(kinds, kind)
	}
	used := map[string]bool{}
	lines := int64(0)
	err := WalkEncoderInputs(dir, *m, func(l EncoderInputLine) error {
		source := digest(l.Source)
		lines++
		k := get(kinds, l.Kind)
		k.lines++
		k.sources[source] = struct{}{}
		for _, input := range l.Inputs {
			used[input] = true
		}
		for _, wt := range l.Weights {
			k.mass += wt.Messages
			c := getc([3]string{wt.Repository, wt.Axis, wt.Component})
			c.lines++
			c.sources[source] = struct{}{}
			c.mass += wt.Messages
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, r := range m.Represented {
		kind, _, _ := strings.Cut(r.Axis, ".")
		get(kinds, kind).implicit += r.Messages
		getc([3]string{r.Repository, r.Axis, r.Component}).implicit += r.Messages
	}
	m.Lines = lines
	m.Kinds, m.Components, m.UsedInputs = []EncoderStreamKind{}, []EncoderStreamComponent{}, []UsedInput{}
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		k := kinds[kind]
		m.Kinds = append(m.Kinds, EncoderStreamKind{Kind: kind, Lines: k.lines, SourceRecords: len(k.sources), LineMessages: k.mass, RepresentedMessages: k.implicit})
	}
	keys := slices.SortedFunc(maps.Keys(components), func(a, b [3]string) int {
		return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]), cmp.Compare(a[2], b[2]))
	})
	for _, key := range keys {
		c := components[key]
		m.Components = append(m.Components, EncoderStreamComponent{Repository: key[0], Axis: key[1], Component: key[2], Lines: c.lines, SourceRecords: len(c.sources), LineMessages: c.mass, RepresentedMessages: c.implicit})
	}
	for _, id := range slices.Sorted(maps.Keys(used)) {
		if _, ok := encoderInputUses[id]; !ok {
			return fmt.Errorf("a line uses undefined input %s", id)
		}
		m.UsedInputs = append(m.UsedInputs, encoderInputDefinition(id))
	}
	return nil
}

// reconcile holds every component's line weights plus represented mass to the inventory's
// counted total, every weight's input ids to the inventory's definitions, and adds each counted
// or used component the stream holds no line of, with its inventory inputs.
func (m *EncoderStreamManifest) reconcile(inv Inventory) error {
	type entry struct {
		total  float64
		inputs []string
	}
	counted := map[[3]string]entry{}
	for _, repo := range inv.Repositories {
		for axis, a := range repo.Axes {
			for name, part := range a.Components {
				counted[[3]string{repo.ID, axis, name}] = entry{part.Total, inputIDs(part.UsedInputs)}
			}
		}
	}
	seen := map[[3]string]bool{}
	for i := range m.Components {
		c := &m.Components[i]
		key := [3]string{c.Repository, c.Axis, c.Component}
		e, ok := counted[key]
		if !ok || !massAgrees(c.LineMessages+c.RepresentedMessages, e.total) {
			return fmt.Errorf("%s %s %s: lines %g and represented %g do not reconcile with the inventory's count %g", c.Repository, c.Axis, c.Component, c.LineMessages, c.RepresentedMessages, e.total)
		}
		c.Counted, c.Inputs, seen[key] = e.total, e.inputs, true
	}
	for key, e := range counted {
		switch {
		case seen[key]:
		case e.total > 0:
			return fmt.Errorf("%s %s %s: the inventory counts %g messages the stream does not hold", key[0], key[1], key[2], e.total)
		case len(e.inputs) > 0:
			m.Components = append(m.Components, EncoderStreamComponent{Repository: key[0], Axis: key[1], Component: key[2], Inputs: e.inputs})
		}
	}
	slices.SortFunc(m.Components, func(a, b EncoderStreamComponent) int {
		return cmp.Or(cmp.Compare(a.Repository, b.Repository), cmp.Compare(a.Axis, b.Axis), cmp.Compare(a.Component, b.Component))
	})
	for _, r := range m.Represented {
		if len(inv.ResolveInputs(refsOf(r.Inputs))) != len(r.Inputs) {
			return fmt.Errorf("represented mass of %s %s names inputs the inventory does not define", r.Repository, r.Axis)
		}
	}
	return nil
}

func refsOf(ids []string) []UsedInput {
	out := make([]UsedInput, 0, len(ids))
	for _, id := range ids {
		out = append(out, UsedInput{ID: id})
	}
	return out
}

// ReadEncoderStream reads a finished stream's manifest and recomputes every table it states from
// its hash-checked parts; a manifest that differs from its own parts is refused.
func ReadEncoderStream(dir string) (EncoderStreamManifest, error) {
	var m EncoderStreamManifest
	raw, err := os.ReadFile(filepath.Join(dir, EncoderInputFile))
	if err != nil {
		return m, err
	}
	if err = strictDataRow(raw, &m); err != nil {
		return m, fmt.Errorf("decode the stream manifest: %w", err)
	}
	if err = m.validate(); err != nil {
		return m, err
	}
	again := m
	if err = again.summarize(dir); err != nil {
		return m, err
	}
	// Counted and Inputs come from the inventory; every line-derived figure must be the parts'.
	stated := []EncoderStreamComponent{}
	for _, c := range m.Components {
		if c.Lines != 0 || c.SourceRecords != 0 || c.LineMessages != 0 || c.RepresentedMessages != 0 {
			c.Counted, c.Inputs = 0, nil
			stated = append(stated, c)
		}
	}
	type tables struct {
		L int64
		K []EncoderStreamKind
		C []EncoderStreamComponent
		U []UsedInput
	}
	a, _ := json.Marshal(tables{again.Lines, again.Kinds, again.Components, again.UsedInputs})
	b, _ := json.Marshal(tables{m.Lines, m.Kinds, stated, m.UsedInputs})
	if !bytes.Equal(a, b) {
		return m, errors.New("the stream manifest's tables differ from its parts")
	}
	return m, nil
}

// WalkEncoderInputs reads every line of a stream in order, checking each part's bytes, rows and
// the lines' consecutive numbering.
func WalkEncoderInputs(dir string, m EncoderStreamManifest, visit func(EncoderInputLine) error) error {
	if err := m.validate(); err != nil {
		return err
	}
	next := int64(1)
	for _, part := range m.Parts {
		if err := walkStreamPart(dir, part, func(l EncoderInputLine) error {
			if l.Line != next {
				return fmt.Errorf("line %d follows line %d", l.Line, next-1)
			}
			next++
			return visit(l)
		}); err != nil {
			return err
		}
	}
	return nil
}

func walkStreamPart(dir string, part DataPart, visit func(EncoderInputLine) error) error {
	path := filepath.Join(dir, part.Path)
	n, sum, err := partDigest(path)
	if err != nil {
		return err
	}
	if n != part.Bytes || sum != part.SHA256 {
		return fmt.Errorf("stream part %s bytes or sha256 differ from its manifest", part.Path)
	}
	rows := 0
	err = readStreamPart(path, func(r io.Reader) error {
		return scanJSONL(r, func(raw []byte) error {
			var l EncoderInputLine
			if err := strictDataRow(raw, &l); err != nil {
				return err
			}
			rows++
			return visit(l)
		})
	})
	if err == nil && rows != part.Rows {
		err = fmt.Errorf("stream part %s holds %d rows, not %d", part.Path, rows, part.Rows)
	}
	return err
}

// readStreamPart hands read the plain lines of the closed, gzip-compressed stream part at path.
// The gzip reader checks the part's CRC and length once read reaches its end.
func readStreamPart(path string, read func(io.Reader) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer z.Close()
	return read(z)
}

// decompressStreamPart writes the plain lines of the closed stream part src to dest, a file that
// must not exist yet.
func decompressStreamPart(src, dest string) error {
	return readStreamPart(src, func(r io.Reader) error {
		out, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, r)
		return errors.Join(err, out.Close())
	})
}

// streamParts writes JSONL parts of about target plain bytes, each split between complete lines.
// The open part is plain and keeps its name until it closes, so a paused pass resumes it at the
// exact byte its progress records. A closed part is gzip-compressed and named by the SHA-256 of
// its compressed bytes, so the stream fits a volume its plain lines would not.
type streamParts struct {
	dir, prefix string
	target      int64
	parts       []DataPart
	file        *os.File
	hash        hash.Hash
	bytes       int64
	rows        int
}

func newStreamParts(dir, prefix string, target int64) *streamParts {
	if target <= 0 || target > DefaultPartBytes {
		target = DefaultPartBytes
	}
	return &streamParts{dir: dir, prefix: prefix, target: target, parts: []DataPart{}}
}

func (w *streamParts) openPath() string { return filepath.Join(w.dir, w.prefix+"-open.jsonl") }

func (w *streamParts) add(line EncoderInputLine) error {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(line); err != nil {
		return err
	}
	if int64(b.Len())+65536 > MaxPartBytes {
		return fmt.Errorf("stream line %d exceeds the 25 MiB part limit", line.Line)
	}
	if w.file != nil && w.rows > 0 && w.bytes+int64(b.Len()) > w.target {
		if err := w.close(); err != nil {
			return err
		}
	}
	if w.file == nil {
		f, err := os.OpenFile(w.openPath(), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		w.file, w.hash, w.bytes, w.rows = f, sha256.New(), 0, 0
	}
	if _, err := w.file.Write(b.Bytes()); err != nil {
		return err
	}
	w.hash.Write(b.Bytes())
	w.bytes += int64(b.Len())
	w.rows++
	return nil
}

// close compresses the open part into its closed part and removes the plain open part.
func (w *streamParts) close() error {
	if w.file == nil {
		return nil
	}
	err := errors.Join(w.file.Sync(), w.file.Close())
	w.file = nil
	if err != nil {
		return err
	}
	part, err := w.compressOpen()
	if err != nil {
		return err
	}
	if err = os.Remove(w.openPath()); err != nil {
		return err
	}
	w.parts = append(w.parts, part)
	return nil
}

// compressOpen writes the synced open part as gzip-compressed JSONL through a synced temporary
// file, renamed to the part's name: its number and the SHA-256 of the gzip bytes. Level 1 and the
// writer's empty header (no name, no time) make the gzip bytes a pure function of the plain ones,
// so a pass that paused and resumed closes the same parts as one that ran through.
func (w *streamParts) compressOpen() (DataPart, error) {
	in, err := os.Open(w.openPath())
	if err != nil {
		return DataPart{}, err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(w.dir, ".ci-encoder-input-*")
	if err != nil {
		return DataPart{}, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	z, err := gzip.NewWriterLevel(io.MultiWriter(tmp, h), gzip.BestSpeed)
	if err == nil {
		_, err = io.Copy(z, in)
		err = errors.Join(err, z.Close())
	}
	if err == nil {
		err = tmp.Sync()
	}
	var info os.FileInfo
	if err == nil {
		info, err = tmp.Stat()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return DataPart{}, err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	part := DataPart{Path: fmt.Sprintf("%s-%05d-%s.jsonl.gz", w.prefix, len(w.parts)+1, sum), Bytes: info.Size(), Rows: w.rows, SHA256: sum}
	return part, os.Rename(tmp.Name(), filepath.Join(w.dir, part.Path))
}

func (w *streamParts) finish() ([]DataPart, error) {
	err := w.close()
	return w.parts, err
}

// pause makes the open part's bytes durable and answers them: its size, rows and SHA-256 so far.
func (w *streamParts) pause() (DataPart, error) {
	if w.file == nil {
		return DataPart{}, nil
	}
	if err := errors.Join(w.file.Sync(), w.file.Close()); err != nil {
		return DataPart{}, err
	}
	w.file = nil
	return DataPart{Path: filepath.Base(w.openPath()), Bytes: w.bytes, Rows: w.rows, SHA256: hex.EncodeToString(w.hash.Sum(nil))}, nil
}

// release closes an open part a failed pass leaves, without naming or renaming it.
func (w *streamParts) release() {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
	}
}

// resumeStreamParts checks every closed part and the open part's recorded prefix, then continues
// the open part from the end of that prefix; bytes a stopped pass wrote past it are cut.
func resumeStreamParts(dir, prefix string, target int64, closed []DataPart, open DataPart) (*streamParts, error) {
	w := newStreamParts(dir, prefix, target)
	for _, p := range closed {
		if n, sum, err := partDigest(filepath.Join(dir, p.Path)); err != nil || n != p.Bytes || sum != p.SHA256 {
			return nil, fmt.Errorf("stream part %s differs from the progress's sha256: %v", p.Path, err)
		}
	}
	w.parts = slices.Clone(closed)
	if open.Rows == 0 {
		if err := os.Remove(w.openPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		return w, nil
	}
	f, err := os.OpenFile(w.openPath(), os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("the open stream part the progress records is missing: %w", err)
	}
	h := sha256.New()
	if n, err := io.CopyN(h, f, open.Bytes); err != nil || n != open.Bytes || hex.EncodeToString(h.Sum(nil)) != open.SHA256 {
		f.Close()
		return nil, fmt.Errorf("the open stream part's first %d bytes differ from the progress's sha256 %s: %v", open.Bytes, open.SHA256, err)
	}
	if err = f.Truncate(open.Bytes); err == nil {
		_, err = f.Seek(open.Bytes, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	w.file, w.hash, w.bytes, w.rows = f, h, open.Bytes, open.Rows
	return w, nil
}

func writeFileAtomic(path string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".ci-save-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

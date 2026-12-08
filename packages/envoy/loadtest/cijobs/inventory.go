package cijobs

import (
	"bytes"
	"cmp"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const (
	InventorySchema        = "ci-inventory-v1"
	PrivateInventorySchema = "ci-inventory-private-v1"
	Measured               = "MEASURED"
	Model                  = "MODEL"
	StatusComplete         = "COMPLETE"
	StatusIncomplete       = "INCOMPLETE"
	// NoEnablement is what an incomplete inventory says of the subscription.
	NoEnablement = "This inventory is INCOMPLETE and supports no enablement of the workflow_job subscription."
)

// CIAxes are the CI-lane deliveries the inventory counts, each by its own timestamp.
var CIAxes = []string{
	"workflow_job.queued", "workflow_job.waiting", "workflow_job.in_progress", "workflow_job.completed",
	"check_run.created", "check_run.completed",
	"workflow_run.requested", "workflow_run.in_progress", "workflow_run.completed",
}

// Inventory is the public-shaped document: repositories, installations, runs and environments
// appear only as stable opaque ids. ci-inventory-private.json maps each id to its real name.
type Inventory struct {
	Schema                  string                            `json:"schema"`
	Status                  string                            `json:"status"`
	SupportsEnablement      bool                              `json:"supports_enablement"`
	Statement               string                            `json:"statement"`
	Causes                  []Cause                           `json:"causes"`
	Window                  InventoryWindow                   `json:"window"`
	PercentileRule          string                            `json:"percentile_rule"`
	DeliveryBasis           string                            `json:"delivery_basis"`
	Command                 []string                          `json:"command"`
	Population              InventoryPopulation               `json:"population"`
	Axes                    map[string]Axis                   `json:"axes"`
	CombinedBusiestHour     *Period                           `json:"combined_busiest_hour"`
	Repositories            []RepositoryInventory             `json:"repositories"`
	Sizes                   []SizeEntry                       `json:"sizes"`
	DistinctSubjects        ValueStatement                    `json:"distinct_subjects"`
	Retained                []RetainedKind                    `json:"retained_72h"`
	Sweep                   *SweepInventory                   `json:"sweep"`
	Evidence                InventoryEvidence                 `json:"evidence"`
	StoredSizeDistributions map[string]StoredSizeDistribution `json:"stored_size_distributions,omitempty"`
	Framing                 *FramingBasis                     `json:"framing,omitempty"`
}

type Cause struct {
	Code         string `json:"code"`
	Detail       string `json:"detail"`
	Installation string `json:"installation,omitempty"`
	Repository   string `json:"repository,omitempty"`
	Seq          uint64 `json:"seq,omitempty"`
}

type InventoryWindow struct {
	Start          time.Time `json:"start"`
	End            time.Time `json:"end"`
	DiscoveryStart time.Time `json:"discovery_start"`
	Seconds        int       `json:"seconds"`
	Basis          string    `json:"basis"`
}

type InventoryPopulation struct {
	AppID                 string                  `json:"app_id"`
	SourceKind            string                  `json:"source_kind"`
	Source                string                  `json:"source"`
	SnapshotAt            *time.Time              `json:"snapshot_at"`
	Complete              bool                    `json:"complete"`
	Proof                 string                  `json:"proof"`
	ProducerProof         *ProducerProof          `json:"producer_proof"`
	SnapshotInstallations []string                `json:"snapshot_installations"`
	Installations         []InventoryInstallation `json:"installations"`
}

type InventoryInstallation struct {
	ID                 string         `json:"id"`
	Repositories       int            `json:"repositories"`
	Excluded           int            `json:"excluded"`
	Done               bool           `json:"done"`
	UploadedThroughSeq uint64         `json:"uploaded_through_seq"`
	RequestCounts      map[string]int `json:"request_counts"`
	Limit              int            `json:"x_ratelimit_limit"`
	Remaining          int            `json:"x_ratelimit_remaining"`
	FirstAnswerAt      *time.Time     `json:"first_answer_at"`
	LastAnswerAt       *time.Time     `json:"last_answer_at"`
	RecoveryResumedAt  *time.Time     `json:"recovery_resumed_at"`
	RecoveryWaitUntil  *time.Time     `json:"recovery_wait_until"`
}

// ProducerProof is the external evidence of the deployed complete-list producer: its standing
// check pass at its merged head and the deployed image's source revision. The operator reads
// and supplies it; the collector checks its shape and never makes or repeats those reads.
type ProducerProof struct {
	ProducerCheck string    `json:"producer_check"`
	MergeCommit   string    `json:"merge_commit"`
	PassHead      string    `json:"pass_head"`
	ImageRef      string    `json:"image_ref"`
	ImageSource   string    `json:"image_source"`
	ImageRevision string    `json:"image_revision"`
	CompareStatus string    `json:"compare_status"`
	ReadAt        time.Time `json:"read_at"`
}

type Axis struct {
	Kind              string        `json:"kind"`
	Action            string        `json:"action"`
	Total             float64       `json:"total"`
	Mark              string        `json:"mark"`
	Window            ReadingWindow `json:"window"`
	Source            string        `json:"source"`
	Command           string        `json:"command"`
	MeanPerSecond     float64       `json:"mean_per_second"`
	PeakHour          *Period       `json:"peak_hour"`
	BusiestMinute     *Period       `json:"busiest_minute"`
	OneTimesPerSecond *float64      `json:"one_times_per_second"`
	OneTimesBasis     string        `json:"one_times_basis"`
	Daily             []float64     `json:"daily"`
	Hourly            []float64     `json:"hourly"`
	Components        []Component   `json:"components"`
	UsedInputs        []UsedInput   `json:"used_inputs"`
}

// Component keeps count and timing provenance apart where one is read and the other modelled.
type Component struct {
	Name       string      `json:"name"`
	Count      float64     `json:"count"`
	Records    int         `json:"records"`
	CountMark  string      `json:"count_mark"`
	TimingMark string      `json:"timing_mark"`
	Basis      string      `json:"basis"`
	Source     string      `json:"source"`
	UsedInputs []UsedInput `json:"used_inputs"`
}

type Period struct {
	Start     time.Time `json:"start"`
	Count     float64   `json:"count"`
	PerSecond float64   `json:"per_second"`
}

type RepositoryInventory struct {
	ID                 string              `json:"id"`
	Installation       string              `json:"installation"`
	Excluded           bool                `json:"excluded"`
	Read               string              `json:"read"`
	Runs               int                 `json:"runs"`
	RunAttempts        int                 `json:"run_attempts"`
	ApprovalEntries    int                 `json:"approval_entries"`
	Axes               map[string]RepoAxis `json:"axes"`
	Copies             *RepoCopies         `json:"copies"`
	DeploymentRefusals []DeploymentRefusal `json:"deployment_refusals"`
	WaitingModels      []WaitingModel      `json:"waiting_models"`
}

type RepoAxis struct {
	Total         float64             `json:"total"`
	Daily         []float64           `json:"daily"`
	MeanPerSecond float64             `json:"mean_per_second"`
	PeakHour      *Period             `json:"peak_hour"`
	BusiestMinute *Period             `json:"busiest_minute"`
	Components    map[string]RepoPart `json:"components"`
	UsedInputs    []UsedInput         `json:"used_inputs"`
}

type RepoPart struct {
	Total      float64     `json:"total"`
	Daily      []float64   `json:"daily"`
	Records    int         `json:"records"`
	CountMark  string      `json:"count_mark"`
	UsedInputs []UsedInput `json:"used_inputs"`
}

// RepoCopies is the other-App check-run model: H frame heads, S sampled heads read.
type RepoCopies struct {
	Frame       int      `json:"frame_heads"`
	Sampled     int      `json:"sampled_heads"`
	Weight      *float64 `json:"weight"`
	Records     int      `json:"other_app_records"`
	Model       string   `json:"model"`
	KnownLosses int      `json:"known_losses"`
}

type DeploymentRefusal struct {
	Purpose             string `json:"purpose"`
	Environment         string `json:"environment"`
	Seq                 uint64 `json:"seq"`
	Status              int    `json:"status"`
	Cause               string `json:"cause"`
	Message             string `json:"message"`
	AcceptedPermissions string `json:"accepted_permissions"`
}

type WaitingModel struct {
	Run         string    `json:"run"`
	Environment string    `json:"environment"`
	Field       string    `json:"field"`
	At          time.Time `json:"at"`
	InWindow    bool      `json:"in_window"`
	Reason      string    `json:"reason"`
	CountMark   string    `json:"count_mark"`
	TimingMark  string    `json:"timing_mark"`
}

type SizeEntry struct {
	Kind        string      `json:"kind"`
	Action      string      `json:"action"`
	Mark        string      `json:"mark"`
	Template    string      `json:"template"`
	Basis       string      `json:"basis"`
	Body        SizeTriple  `json:"body"`
	Stored      SizeTriple  `json:"stored"`
	StoredMark  string      `json:"stored_mark"`
	StoredBasis string      `json:"stored_basis"`
	UsedInputs  []UsedInput `json:"used_inputs"`
}

// A nil percentile is an empty sample, not a zero-byte payload.
type SizeTriple struct {
	N    int      `json:"n"`
	Mean *float64 `json:"mean"`
	P50  *int     `json:"p50"`
	P99  *int     `json:"p99"`
	Max  *int     `json:"max"`
}

type ValueStatement struct {
	Value      *float64    `json:"value"`
	Mark       string      `json:"mark"`
	Basis      string      `json:"basis"`
	UsedInputs []UsedInput `json:"used_inputs"`
}

type RetainedKind struct {
	Kind     string         `json:"kind"`
	Messages ValueStatement `json:"messages"`
	Bytes    ValueStatement `json:"bytes"`
}

type SweepInventory struct {
	ReadingsSHA256             string              `json:"readings_sha256"`
	Complete                   bool                `json:"complete"`
	SummarySweeps              int                 `json:"summary_sweeps"`
	FailedSweeps               int                 `json:"failed_sweeps"`
	SummaryRequestLower        float64             `json:"summary_request_lower"`
	SummaryRequestUpper        float64             `json:"summary_request_upper"`
	SummaryRange               ReadingValue        `json:"summary_range"`
	BusiestSummaryRequestUpper *float64            `json:"busiest_summary_request_upper"`
	SweepRequestCap            int                 `json:"sweep_request_cap"`
	FailedRequests             ReadingValue        `json:"failed_requests"`
	FailedModelSharePercent    *float64            `json:"failed_model_share_percent"`
	RedeliveryRequests         ReadingValue        `json:"redelivery_requests"`
	ProfileRedeliveryBasis     string              `json:"profile_redelivery_basis"`
	FailureShare               ReadingValue        `json:"failure_share"`
	RelayDeliveries            ReadingValue        `json:"relay_deliveries"`
	Writes                     ReadingValue        `json:"writes"`
	ListRequests               ReadingValue        `json:"list_requests"`
	MeanGapSeconds             *float64            `json:"mean_gap_seconds"`
	MeanPerSecond              map[string]*float64 `json:"mean_per_second"`
	BusiestHour                *SweepHour          `json:"busiest_hour"`
	OneTimesBasis              string              `json:"one_times_basis"`
}

// SweepHour is a second sweep reading over the combined busiest hour, where one is supplied.
type SweepHour struct {
	ReadingsSHA256 string              `json:"readings_sha256"`
	Window         ReadingWindow       `json:"window"`
	PerSecond      map[string]*float64 `json:"per_second"`
}

type InventoryEvidence struct {
	PopulationSHA256    string          `json:"population_sha256"`
	SweepReadingsSHA256 string          `json:"sweep_readings_sha256"`
	ProducerProofSHA256 string          `json:"producer_proof_sha256"`
	States              []StateEvidence `json:"states"`
	UsedInputs          []UsedInput     `json:"used_inputs"`
	InputSources        []DataPart      `json:"input_sources"`
}

type StateEvidence struct {
	Installation string         `json:"installation"`
	SHA256       string         `json:"sha256"`
	LocalSeq     uint64         `json:"local_seq"`
	Parts        []PartEvidence `json:"parts"`
}

type PartEvidence struct {
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	First  uint64 `json:"seq_from"`
	Last   uint64 `json:"seq_to"`
}

// UsedInput defines one logical dependency, including zero/out-of-window uses.
// Metric references set only ID; definitions live only in Evidence.UsedInputs.
// Sources is replay's temporary vector, normalized into bounded evidence rows.
type UsedInput struct {
	ID              string        `json:"id"`
	Purpose         string        `json:"purpose,omitempty"`
	CountUse        bool          `json:"count_use,omitempty"`
	TimingUse       bool          `json:"timing_use,omitempty"`
	SizeOrWeightUse bool          `json:"size_or_weight_use,omitempty"`
	Mark            string        `json:"mark,omitempty"`
	Reason          string        `json:"reason,omitempty"`
	Inputs          []string      `json:"inputs,omitempty"`
	SourceCount     int           `json:"source_count,omitempty"`
	Sources         []InputSource `json:"-"`
}

// InputSource identifies saved evidence, not a represented message. The private
// map resolves the part; its key reproduces the opaque record id from that exact
// answer's original record, without another per-record name vector.
type InputSource struct {
	Part   string `json:"part"`
	SHA256 string `json:"sha256"`
	Seq    uint64 `json:"answer_seq"`
	Record string `json:"record_id"`
}

func compareInputSource(a, b InputSource) int {
	return cmp.Or(cmp.Compare(a.Part, b.Part), cmp.Compare(a.SHA256, b.SHA256), cmp.Compare(a.Seq, b.Seq), cmp.Compare(a.Record, b.Record))
}

func inputMark(uses []UsedInput, count, timing, size bool) string {
	for _, use := range uses {
		if use.Mark == Model && (count && use.CountUse || timing && use.TimingUse || size && use.SizeOrWeightUse) {
			return Model
		}
	}
	return Measured
}

// componentMark derives a component's count (or timing) mark from its applied inputs of that
// use. With none of that use, no input shows the value measured, so the rule's own mark stands.
func componentMark(uses []UsedInput, timing bool, rule string) string {
	mark := rule
	for _, use := range uses {
		if timing && use.TimingUse || !timing && use.CountUse {
			if use.Mark == Model {
				return Model
			}
			mark = Measured
		}
	}
	return mark
}

// mergeUsedInputs merges canonical logical uses. Source slices are immutable after
// replay publication, so aggregates share them rather than clone and re-sort them.
func mergeUsedInputs(groups ...[]UsedInput) []UsedInput {
	byID := map[string]UsedInput{}
	for _, group := range groups {
		for _, use := range group {
			byID[use.ID] = use
		}
	}
	out := make([]UsedInput, 0, len(byID))
	for _, use := range byID {
		out = append(out, use)
	}
	slices.SortFunc(out, func(a, b UsedInput) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// PrivateInventory names what the public document keeps opaque. It stays on the issue volume.
type PrivateInventory struct {
	Schema          string        `json:"schema"`
	InventorySHA256 string        `json:"inventory_sha256"`
	Key             string        `json:"opaque_id_key"`
	Command         []string      `json:"command"`
	SweepCommand    string        `json:"sweep_command"`
	Names           []PrivateName `json:"names"`
	Refusals        []PrivateCall `json:"refusal_calls"`
}

type PrivateName struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	Name         string `json:"name"`
	Installation string `json:"installation,omitempty"`
	Excluded     string `json:"excluded,omitempty"`
}

type PrivateCall struct {
	Repository string `json:"repository"`
	Seq        uint64 `json:"seq"`
	Call       string `json:"call"`
}

// opaqueIDs are HMAC-SHA256 names: stable for one key, not derivable from a public name.
type opaqueIDs struct {
	key       []byte
	names     map[string]PrivateName
	sourceIDs map[sourceIdentity]InputSource
}

func newOpaqueIDs(key []byte) (*opaqueIDs, error) {
	if len(key) == 0 {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
	}
	if len(key) != 32 {
		return nil, errors.New("the opaque id key must be 32 bytes")
	}
	return &opaqueIDs{key: key, names: map[string]PrivateName{}, sourceIDs: map[sourceIdentity]InputSource{}}, nil
}

// hashID also identifies source records without a second per-record private-name
// vector: the private key and exact saved part/answer reconstruct their names.
func (o *opaqueIDs) hashID(kind, name string) string {
	m := hmac.New(sha256.New, o.key)
	m.Write([]byte(kind + "\x00" + name))
	return kind + "-" + hex.EncodeToString(m.Sum(nil)[:6])
}
func (o *opaqueIDs) id(kind, name string) string {
	id := o.hashID(kind, name)
	if _, ok := o.names[id]; !ok {
		o.names[id] = PrivateName{ID: id, Kind: kind, Name: name}
	}
	return id
}

type sourceIdentity struct {
	repository string
	source     InputSource
}

func (o *opaqueIDs) publicSource(repository string, source InputSource) InputSource {
	key := sourceIdentity{repository, source}
	if saved, ok := o.sourceIDs[key]; ok {
		return saved
	}
	source.Part = o.id("part", source.Part)
	source.Record = o.hashID("record", repository+"#"+source.Record)
	if o.sourceIDs == nil {
		o.sourceIDs = map[sourceIdentity]InputSource{}
	}
	o.sourceIDs[key] = source
	return source
}

//go:embed testdata/ci-inventory-v1.schema.json
var inventorySchemaJSON []byte

var inventorySchema = sync.OnceValues(func() (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(inventorySchemaJSON))
	if err != nil {
		return nil, err
	}
	compiler := jsonschema.NewCompiler()
	if err = compiler.AddResource("urn:cijobs:ci-inventory-v1", doc); err != nil {
		return nil, err
	}
	return compiler.Compile("urn:cijobs:ci-inventory-v1")
})

// ValidateInventory checks archival and extended inventories against ci-inventory-v1.schema.json.
// An absent used_inputs field is archival, never evidence that a rule was unused.
func ValidateInventory(raw []byte) error {
	schema, err := inventorySchema()
	if err != nil {
		return fmt.Errorf("compile the inventory schema: %w", err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("the inventory is not JSON: %w", err)
	}
	if err = schema.Validate(inst); err != nil {
		return fmt.Errorf("the inventory does not match %s: %w", InventorySchema, err)
	}
	var inventory Inventory
	if err := json.Unmarshal(raw, &inventory); err != nil {
		return err
	}
	return inventory.validateInputReferences()
}

// ReadInventory loads an archival or extended inventory only if it matches the schema.
// Readers must distinguish absent use evidence (nil) from an explicit empty use list.
func ReadInventory(path string) (Inventory, []byte, error) {
	var inventory Inventory
	raw, err := os.ReadFile(path)
	if err != nil {
		return inventory, nil, err
	}
	if err = ValidateInventory(raw); err != nil {
		return inventory, raw, err
	}
	if err = json.Unmarshal(raw, &inventory); err != nil {
		return inventory, raw, err
	}
	for key, d := range inventory.StoredSizeDistributions {
		if err = WalkStoredSizeDistribution(filepath.Dir(path), d, nil); err != nil {
			return inventory, raw, fmt.Errorf("%s distribution: %w", key, err)
		}
	}
	if inventory.Evidence.UsedInputs != nil {
		if err = WalkInputEvidence(filepath.Dir(path), inventory, nil); err != nil {
			return inventory, raw, err
		}
	}
	return inventory, raw, nil
}

func encodeIndented(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	err := e.Encode(v)
	return b.Bytes(), err
}

func fileSHA256(path string) (string, error) {
	_, sum, err := partDigest(path)
	return sum, err
}

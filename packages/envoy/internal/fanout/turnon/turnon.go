// Package turnon is the turn-on read's judge: Read makes every read that decides whether a stack
// may turn marks on, through the small readers Sources names, and Judge decides the read's report
// from what Read read, with no input or output, so envoy-infra fanout marks turn-on-read runs it
// with the infra module's adapters and markcheck's cases run it on the rig.
package turnon

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
)

// Owner is one entry of a stack's owner-serves file: its key, controller in the file's present
// shape, and where its Deployment runs.
type Owner struct {
	Key        string `json:"key"`
	Project    string `json:"project"`
	Location   string `json:"location"`
	Cluster    string `json:"cluster"`
	Namespace  string `json:"namespace"`
	Deployment string `json:"deployment"`
}

// NamedOwner is an owner the owner-serves file names, and whether its state is on.
type NamedOwner struct {
	Owner
	On bool
}

// Owners is an owner-serves file as the applied commit holds it: each owner it names, whatever its
// state. Their count is O, which sizes envoy_session_ends and the answered keys of envoy_fanout.
type Owners []NamedOwner

// Expected is the owners whose state is on, sorted by key: the owners the read checks.
func (o Owners) Expected() []Owner {
	expected := []Owner{}
	for _, named := range o {
		if named.On {
			expected = append(expected, named.Owner)
		}
	}
	slices.SortFunc(expected, func(a, b Owner) int { return strings.Compare(a.Key, b.Key) })
	return expected
}

// Population is the --population figures the stores are sized at: L, the live sessions, and S, the
// session starts a minute, rounded up to a whole start, as the sizing functions take it.
type Population struct {
	Live            uint64
	StartsPerMinute uint64
}

// Refusal is a committed input the read refused: one given at a commit other than the applied one,
// or whose value does not decode. Name is its flag's name with underscores, the name of its failed
// check.
type Refusal struct {
	Name   string
	Detail string
}

// The names of the committed inputs, each also the name of the check a refusal of it fails.
const (
	InputOwnerServes      = "owner_serves"
	InputOwnerServesLabel = "owner_serves_label"
	InputHubRelease       = "hub_release"
	InputPopulation       = "population"
	InputHostUsers        = "host_users"
	InputMarkOwners       = "mark_owners"
	InputMarksOnObject    = "marks_on_object"
	InputStack            = "stack"
)

// Inputs are the read's committed inputs at the applied commit. A refused input fails the read, and
// the checks that read it are left out.
type Inputs struct {
	AppliedCommit string
	Owners        Owners
	// OwnerServesLabel is the key of the label on an owner's Deployment that declares the rules it
	// serves, which the read takes as an input and never holds.
	OwnerServesLabel string
	// HubRelease is the hub's release, from which every scrape job the read selects follows
	// (FanoutJob, RolesJob, ListenerJobs).
	HubRelease string
	Population Population
	// HostUsers are the host users the broker stack's render gives, none on a stack that may turn
	// marks on.
	HostUsers []string
	// MarkOwners are the owners whose accounts import their own
	// notifications.envoy.mark.owner.<owner>.*, each of which ENVOY_FANOUT_OWNER_LANES must list.
	MarkOwners []string
	// MarksOnObject is the configured marks-on object, gs://<bucket>/<name>, as given.
	MarksOnObject string
	// Stack is the stack's project_id, cluster and namespace, the labels each of its series carries
	// in Managed Prometheus and the values of the rules' stack placeholders.
	Stack Stack
	// Rules is the alert rules file the read was built from, whose rendered mark rules are the form
	// each mark policy must hold until INFRA-9520 hands over the form envoy-cluster/ declares.
	Rules   alertrules.File
	Refused []Refusal
}

func (in Inputs) refused(name string) bool {
	return slices.ContainsFunc(in.Refused, func(r Refusal) bool { return r.Name == name })
}

// Stack is a stack's project_id, cluster and namespace.
type Stack struct {
	ProjectID string
	Cluster   string
	Namespace string
}

// alertrules is s as alertrules renders the rules for the hub of release, whose catch-up
// Deployment is <release>-catchup (infra/gcp's clusteredHubCatchupName).
func (s Stack) alertrules(release string) alertrules.Stack {
	return alertrules.Stack{ProjectID: s.ProjectID, Cluster: s.Cluster, Namespace: s.Namespace, CatchupDeployment: release + "-catchup"}
}

// Sources are the readers Read reads through.
type Sources struct {
	NATS        StoreReader
	MarksObject *marksobject.Reader
	Series      SeriesReader
	Policies    PolicyReader
	Owners      OwnerReader
	Deployment  DeploymentReader
}

// ErrMissing is wrapped by a StoreReader's error where the store answers that it holds no such
// stream or durable, or no stream answers the request at all, as a bucket outside the reach of the
// Store account's imports does.
var ErrMissing = errors.New("turnon: no such stream or durable answers")

// StoreReader makes the read's NATS reads, each answered by the stream's leader.
type StoreReader interface {
	// StreamInfo is stream's configuration, by STREAM.INFO.
	StreamInfo(ctx context.Context, stream string) (StreamInfo, error)
	// ConsumerInfo is durable's configuration on stream, by CONSUMER.INFO.
	ConsumerInfo(ctx context.Context, stream, durable string) (ConsumerInfo, error)
	// ListRecords is the subjects stream holds under filter, listed at one sequence of the stream,
	// as every listing of envoy_session_marks is.
	ListRecords(ctx context.Context, stream, filter string) ([]string, error)
	// ListKeys is the subjects stream holds under filter, listed by pages with no fence, as a
	// listing of envoy_fanout, which every partition commits to about once a second, is.
	ListKeys(ctx context.Context, stream, filter string) ([]string, error)
}

// StreamInfo is a stream's configuration as its leader answers it, with allow_atomic, which
// nats.go's StreamConfig cannot hold.
type StreamInfo struct {
	Config      natsgo.StreamConfig
	AllowAtomic bool
}

// ConsumerInfo is a durable's configuration as its leader answers it.
type ConsumerInfo struct {
	Config jetstream.ConsumerConfig
}

// Selector is one instant vector selector the read sends: a series name and the labels it must
// carry.
type Selector struct {
	Name   string
	Labels map[string]string
}

// String is the selector in PromQL.
func (s Selector) String() string {
	if len(s.Labels) == 0 {
		return s.Name
	}
	names := make([]string, 0, len(s.Labels))
	for name := range s.Labels {
		names = append(names, name)
	}
	slices.Sort(names)
	matchers := make([]string, 0, len(names))
	for _, name := range names {
		matchers = append(matchers, name+"="+strconv.Quote(s.Labels[name]))
	}
	return s.Name + "{" + strings.Join(matchers, ",") + "}"
}

// Sample is one series of a selector's answer: its labels and its value.
type Sample struct {
	Labels map[string]string
	Value  float64
}

// SeriesReader answers a selector with the series scraped from the stack's targets.
type SeriesReader interface {
	// Select answers s within the stack: the reader adds the stack's own labels to it.
	Select(ctx context.Context, s Selector) ([]Sample, error)
	// Query answers an instant vector selector as written.
	Query(ctx context.Context, query string) ([]Sample, error)
}

// Policy is an alert policy as Cloud Monitoring answers it: Validity is its validity error's
// message, "" where it has none.
type Policy struct {
	Name        string
	DisplayName string
	Enabled     bool
	Validity    string
	// Severity is the policy's severity, ERROR, WARNING, CRITICAL or "" for none.
	Severity   string
	Conditions []Condition
	Channels   []Channel
}

// Condition is one of a policy's conditions: for a PromQL condition its query, duration and
// evaluation interval; Query is "" for a condition of another kind.
type Condition struct {
	Query              string
	Duration           time.Duration
	EvaluationInterval time.Duration
}

// Channel is one of a policy's notification channels as Cloud Monitoring answers it: Verification
// is its verificationStatus, "" where the answer has none.
type Channel struct {
	Name         string
	Type         string
	Enabled      bool
	Verification string
}

// PolicyReader answers the alert policies of a display name, with their channels.
type PolicyReader interface {
	Policies(ctx context.Context, displayName string) ([]Policy, error)
}

// OwnerReader reads an owner's Deployment's labels on the cluster its entry names.
type OwnerReader interface {
	OwnerLabels(ctx context.Context, owner Owner) (map[string]string, error)
}

// DeploymentReader reads fan-out's Deployment: the environment of each of its containers.
type DeploymentReader interface {
	FanoutEnv(ctx context.Context) ([]map[string]string, error)
}

// StreamReading is a stream's STREAM.INFO, or the error that read gave.
type StreamReading struct {
	Info StreamInfo
	Err  error
}

// ConsumerReading is one partition's end-reader durable, or the error its read gave.
type ConsumerReading struct {
	Partition uint32
	Info      ConsumerInfo
	Err       error
}

// SeriesAnswer is a selector's answer.
type SeriesAnswer struct {
	Samples []Sample
	Err     error
}

// PolicyReading is the policies of one display name.
type PolicyReading struct {
	DisplayName string
	Policies    []Policy
	Err         error
}

// OwnerReading is an expected owner's Deployment labels.
type OwnerReading struct {
	Owner  Owner
	Labels map[string]string
	Err    error
}

// ObjectState is what the read of the marks-on object answered.
type ObjectState string

// The marks-on object's states as the report names them.
const (
	ObjectAbsent     ObjectState = "absent"
	ObjectPresent    ObjectState = "present"
	ObjectUnreadable ObjectState = "unreadable"
)

// PlantedListing is one listing of a first turn-on's planted-key check: the keys stream holds
// under filter, or the error the listing gave.
type PlantedListing struct {
	Stream string
	Filter string
	Keys   []string
	Err    error
}

// Reading is everything Read read.
type Reading struct {
	Inputs        Inputs
	Marks         StreamReading
	Ends          StreamReading
	Fanout        StreamReading
	Notifications StreamReading
	FanoutEnv     []map[string]string
	FanoutEnvErr  error
	EndReaders    []ConsumerReading
	Series        map[string]SeriesAnswer
	Policies      []PolicyReading
	// PolicySelectors are the answers to each selector of each policy's PromQL conditions, within
	// the stack, by the query sent (querySelector.withStack).
	PolicySelectors map[string]SeriesAnswer
	Owners          []OwnerReading
	Object          ObjectState
	ObjectErr       error
	Planted         []PlantedListing
}

// The results of a check.
const (
	Pass = "pass"
	Fail = "fail"
)

// Check is one check of the report.
type Check struct {
	Name   string `json:"name"`
	Result string `json:"result"`
	Detail string `json:"detail"`
}

// ObjectReport is the report's marks-on object: the --marks-on-object input exactly, and its read's
// state.
type ObjectReport struct {
	Name  string      `json:"name"`
	State ObjectState `json:"state"`
}

// Report is the read's one JSON document.
type Report struct {
	AppliedCommit string       `json:"applied_commit"`
	Owners        []Owner      `json:"owners"`
	Checks        []Check      `json:"checks"`
	MarksOnObject ObjectReport `json:"marks_on_object"`
}

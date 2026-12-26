//go:build natslive

package markcheck

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/alertrules"
	"github.com/sjawhar/envoy/alerts"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/turnon"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	turnOnRelease    = "hub-a"
	turnOnLabel      = "example.com/owner-serves"
	turnOnObject     = "gs://marks-on/stack"
	turnOnCommit     = "0123456789abcdef0123456789abcdef01234567"
	turnOnOwner      = "second-owner"
	turnOnPartitions = 2
	turnOnSettle     = 2 * time.Minute
	plantedSession   = "ses_planted"
)

var (
	turnOnPopulation = turnon.Population{Live: 100, StartsPerMinute: 1}
	turnOnController = turnon.Owner{
		Key: "controller", Project: "example-project", Location: "example-location", Cluster: "example-owner-cluster",
		Namespace: "example-namespace", Deployment: "example-session-controller",
	}
	turnOnStack     = turnon.Stack{ProjectID: "example-stack-project", Cluster: "example-stack-cluster", Namespace: "example-stack-namespace"}
	infra8633Series = []string{listenerwire.FanoutStandingMarksSeries, listenerwire.FanoutStandingMarkOldestAgeSeries, turnon.PartitionLagSeries}
)

// FanoutTarget is the scrape target of one fan-out replica on the rig: the replica's own /metrics,
// with a stand-in for INFRA-8633's export of envoy_fanout_standing_marks,
// envoy_fanout_standing_mark_oldest_age_seconds and envoy_fanout_partition_lag_seconds{partition},
// which the fan-out in this tree does not serve. The stand-in gives what INFRA-8633's export
// reports: the count of standing marks and the age of the oldest from its marked_at, as the
// replica's RegisterStandingMark reader (service.Service.StandingMarks) answers them over the
// partitions it runs, both left out where that reader errs; and each partition the replica runs
// at the lag its owner's own lag reading gives (scan.OwedRead.Lag), left out while that reading is
// unknown. A scrape of a replica that serves any of the three itself fails the test, so the
// stand-in goes once INFRA-8633's export serves them. Drop leaves series out of every later scrape,
// a component 7 series missing, until Keep.
type FanoutTarget struct {
	t       *testing.T
	f       *Fanout
	dropped []string
}

// NewFanoutTarget is f's scrape target, failing t on a scrape where f serves one of INFRA-8633's
// three series itself.
func NewFanoutTarget(t *testing.T, f *Fanout) *FanoutTarget { return &FanoutTarget{t: t, f: f} }

// Drop leaves each series of names out of the target's later scrapes.
func (x *FanoutTarget) Drop(names ...string) { x.dropped = append(x.dropped, names...) }

// Keep undoes every Drop.
func (x *FanoutTarget) Keep() { x.dropped = nil }

// ServeHTTP answers the replica's /metrics with the stand-in's series, less the dropped ones.
func (x *FanoutTarget) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	recorder := httptest.NewRecorder()
	x.f.Handler().ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		http.Error(w, recorder.Body.String(), recorder.Code)
		return
	}
	text := recorder.Body.String()
	for line := range strings.Lines(text) {
		if name := seriesName(line); slices.Contains(infra8633Series, name) {
			x.t.Errorf("%s's /metrics serves %s itself, from INFRA-8633's export: delete FanoutTarget's stand-in of it", x.f.Holder, name)
		}
	}
	var out strings.Builder
	for line := range strings.Lines(text + x.standIn(time.Now())) {
		if !slices.Contains(x.dropped, seriesName(line)) {
			out.WriteString(line)
		}
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	_, _ = io.WriteString(w, out.String())
}

func (x *FanoutTarget) standIn(now time.Time) string {
	var b strings.Builder
	if marks, err := x.f.StandingMarks(); err == nil {
		var oldest time.Duration
		for _, m := range marks {
			oldest = max(oldest, now.Sub(m.MarkedAt))
		}
		fmt.Fprintf(&b, "%s %d\n%s %g\n", listenerwire.FanoutStandingMarksSeries, len(marks), listenerwire.FanoutStandingMarkOldestAgeSeries, oldest.Seconds())
	}
	for _, p := range x.f.Owned() {
		owner := x.f.Owner(p)
		if owner == nil {
			continue
		}
		read, _ := owner.LastOwedRead()
		if lag, ok := read.Lag(now); ok {
			fmt.Fprintf(&b, "%s{partition=%q} %g\n", turnon.PartitionLagSeries, listenerwire.PartitionToken(p), lag.Seconds())
		}
	}
	return b.String()
}

func seriesName(line string) string {
	fields := strings.Fields(line)
	switch {
	case len(fields) == 0:
		return ""
	case fields[0] == "#":
		if len(fields) < 3 {
			return ""
		}
		return fields[2]
	}
	name, _, _ := strings.Cut(fields[0], "{")
	return name
}

type ownerDeployments map[turnon.Owner]map[string]string

func (o ownerDeployments) OwnerLabels(_ context.Context, owner turnon.Owner) (map[string]string, error) {
	labels, ok := o[owner]
	if !ok {
		return nil, fmt.Errorf("no Deployment %s/%s on %s/%s/%s", owner.Namespace, owner.Deployment, owner.Project, owner.Location, owner.Cluster)
	}
	return maps.Clone(labels), nil
}

type fanoutDeployment map[string]string

func (d fanoutDeployment) FanoutEnv(context.Context) ([]map[string]string, error) {
	return []map[string]string{maps.Clone(d)}, nil
}

// TurnOnStack is a stack the turn-on read judges on the rig: its fan-out replicas, each a
// FanoutTarget; two role service stand-ins and two of the rig's listeners as the other scrape
// targets; fanouttest.PolicyStore's policies from the rules file; a stand-in of the owner's
// Deployment on the cluster its owner-serves entry names; and a stand-in of fan-out's Deployment
// whose environment is the settings the replicas run with. Each read takes a reader of its own of
// the marks-on object, so no earlier read's answer stands in for its own, at ObjectURL where set
// and at the rig's stand-in of the object otherwise. A case plants a fault by changing a field and
// undoes it after its read.
type TurnOnStack struct {
	R          *Rig
	In         turnon.Inputs
	Fanout     []*FanoutTarget
	Roles      []*fanouttest.RoleService
	OlderRoles []http.Handler
	Listeners  []fanouttest.ListenerTarget
	Policies   *fanouttest.PolicyStore
	Owners     ownerDeployments
	FanoutEnv  fanoutDeployment
	ObjectURL  string
}

// TurnOnInputs are the turn-on read's committed inputs for a stack of the rig whose owners beyond
// nativeaccounts.RigOwner are owners: the controller's owner-serves entry on, its label key, the
// hub's release, a small population, no host user, every owner of the rig as an owner that can
// mark, the rig's marks-on object, a neutral stack identity and the rules file this binary holds
// (alerts.DeliveryRules).
func TurnOnInputs(t testing.TB, owners ...string) turnon.Inputs {
	t.Helper()
	rules, err := alertrules.Parse(alerts.DeliveryRules)
	if err != nil {
		t.Fatalf("parse the rules file: %v", err)
	}
	return turnon.Inputs{
		AppliedCommit: turnOnCommit, Owners: turnon.Owners{{Owner: turnOnController, On: true}}, OwnerServesLabel: turnOnLabel,
		HubRelease: turnOnRelease, Population: turnOnPopulation, MarkOwners: append([]string{nativeaccounts.RigOwner}, owners...),
		MarksOnObject: turnOnObject, Stack: turnOnStack, Rules: rules,
	}
}

// TurnOnRigOptions are o with envoy_session_marks', envoy_session_ends' and envoy_fanout's byte
// limits sized for in's population and owners at o's partition count (turnOnLimits), the room the
// read's store checks ask.
func TurnOnRigOptions(o RigOptions, in turnon.Inputs) RigOptions {
	o.MarksMaxBytes, o.EndsMaxBytes, o.FanoutMaxBytes = turnOnLimits(in.Population, uint64(len(in.Owners)), max(o.Partitions, 1))
	return o
}

// NewTurnOnStack is the turn-on read's stack of in on r around fanouts, r's fan-out replicas, which
// run with opts: it starts two role service stand-ins, on members 0 and 1, and two listeners, on
// members 1 and 2. r is made with TurnOnRigOptions of in for the read to pass.
func NewTurnOnStack(t *testing.T, r *Rig, in turnon.Inputs, opts service.Options, fanouts ...*Fanout) *TurnOnStack {
	t.Helper()
	s := &TurnOnStack{
		R: r, In: in, Policies: fanouttest.NewPolicyStore(t, filepath.Join("..", "..", "..", "alerts", "delivery.rules.yaml"), in.Stack, in.HubRelease),
		Owners: ownerDeployments{turnOnController: {turnOnLabel: strings.Join(turnon.OwnerServesRules(), ".")}},
		FanoutEnv: fanoutDeployment{
			service.PartitionsSetting:    strconv.FormatUint(uint64(opts.Settings.Partitions), 10),
			service.OwnerLanesSetting:    strings.Join(opts.Settings.OwnerLanes, ","),
			service.MarksOnObjectSetting: in.MarksOnObject,
		},
	}
	for _, f := range fanouts {
		s.Fanout = append(s.Fanout, NewFanoutTarget(t, f))
	}
	s.Roles = r.StartRoleServices(t, 2)
	for _, member := range []int{1, 2} {
		s.Listeners = append(s.Listeners, fanouttest.ListenerTarget{URL: r.StartListener(t, member, ListenerOptions{}).MetricsURL()})
	}
	return s
}

// StartTurnOnStack starts the stack of TestMarksVProduction1 and 2: a rig of two partitions with a
// second owner, the marks-on object absent from fan-out's start, as at a first turn-on, and two
// fan-out replicas, on members 0 and 2, with ENVOY_FANOUT_MARKS off, as fan-out runs before the
// setting goes on.
func StartTurnOnStack(t *testing.T) *TurnOnStack {
	t.Helper()
	in := TurnOnInputs(t, turnOnOwner)
	r := StartRig(t, TurnOnRigOptions(RigOptions{Partitions: turnOnPartitions, Owners: []string{turnOnOwner}}, in))
	r.Object.Set(fanouttest.MarksObjectAbsent)
	var opts service.Options
	var fanouts []*Fanout
	for i, holder := range []string{"fanout-a", "fanout-b"} {
		opts = r.FanoutOptions(holder)
		opts.Settings.Marks = false
		fanouts = append(fanouts, r.StartFanout(t, 2*i, opts))
	}
	return NewTurnOnStack(t, r, in, opts, fanouts...)
}

// Read is the turn-on read of the stack, judged.
func (s *TurnOnStack) Read(t *testing.T) turnon.Report {
	t.Helper()
	fanout := make([]http.Handler, 0, len(s.Fanout))
	for _, f := range s.Fanout {
		fanout = append(fanout, f)
	}
	roles := make([]http.Handler, 0, len(s.Roles)+len(s.OlderRoles))
	for _, role := range s.Roles {
		roles = append(roles, role.Registry().Handler())
	}
	roles = append(roles, s.OlderRoles...)
	return turnOnRead(t, turnon.Sources{
		NATS: turnon.BusStores(s.R.Ops.Leader("KV_" + native.MarksBucket)),
		Series: fanouttest.NewScrapeTarget(fanouttest.ScrapeTargetOptions{
			Release: s.In.HubRelease, Stack: s.In.Stack, Fanout: fanout, Roles: roles, Listeners: s.Listeners,
		}),
		Policies:   s.Policies,
		Owners:     s.Owners,
		Deployment: s.FanoutEnv,
	}, cmp.Or(s.ObjectURL, s.R.Object.URL()), s.In)
}

func turnOnRead(t *testing.T, src turnon.Sources, objectURL string, in turnon.Inputs) turnon.Report {
	t.Helper()
	reader, err := marksobject.New(in.MarksOnObject, option.WithEndpoint(objectURL+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("the marks-on object's reader: %v", err)
	}
	defer func() { _ = reader.Close() }()
	src.MarksObject = reader
	reading, err := turnon.Read(testnats.Context(t), src, in)
	if err != nil {
		t.Fatalf("the turn-on read: %v", err)
	}
	return turnon.Judge(reading)
}

// AwaitPassing reads the stack until its report passes and answers that report, failing the test,
// named by what, where none passes within two minutes.
func (s *TurnOnStack) AwaitPassing(t *testing.T, what string) turnon.Report {
	t.Helper()
	deadline := time.Now().Add(turnOnSettle)
	for {
		report := s.Read(t)
		if report.Passed() {
			return report
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: the turn-on read did not pass within %s: %s", what, turnOnSettle, checksOf(report))
		}
		testwait.Pause(250 * time.Millisecond)
	}
}

func checksOf(report turnon.Report) string {
	var out []string
	for _, c := range report.Checks {
		if c.Result != turnon.Pass {
			out = append(out, c.Name+": "+c.Detail)
		}
	}
	if len(out) == 0 {
		return fmt.Sprintf("every check passed: %+v", report.Checks)
	}
	return "failed " + strings.Join(out, "; ")
}

func checkOf(report turnon.Report, name string) (turnon.Check, bool) {
	i := slices.IndexFunc(report.Checks, func(c turnon.Check) bool { return c.Name == name })
	if i < 0 {
		return turnon.Check{}, false
	}
	return report.Checks[i], true
}

func expectFailed(t *testing.T, report turnon.Report, check, names string) {
	t.Helper()
	c, ok := checkOf(report, check)
	switch {
	case report.Passed():
		t.Errorf("the report passed: %+v", report.Checks)
	case !ok:
		t.Errorf("the report has no check %s: %s", check, checksOf(report))
	case c.Result != turnon.Fail || !strings.Contains(c.Detail, names):
		t.Errorf("check %s is %+v, want it failed naming %q; the report: %s", check, c, names, checksOf(report))
	}
}

func expectForm(t *testing.T, what string, report turnon.Report, owners []turnon.Owner, state turnon.ObjectState) {
	t.Helper()
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("%s: encode the report: %v", what, err)
	}
	var doc struct {
		AppliedCommit string              `json:"applied_commit"`
		Owners        []map[string]string `json:"owners"`
		Checks        []map[string]string `json:"checks"`
		MarksOnObject map[string]string   `json:"marks_on_object"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&doc); err != nil {
		t.Fatalf("%s: the report %s does not decode as the read's document: %v", what, raw, err)
	}
	want := []map[string]string{}
	for _, o := range owners {
		want = append(want, map[string]string{
			"key": o.Key, "project": o.Project, "location": o.Location, "cluster": o.Cluster, "namespace": o.Namespace, "deployment": o.Deployment,
		})
	}
	if doc.AppliedCommit != turnOnCommit {
		t.Errorf("%s: applied_commit is %q, want %s", what, doc.AppliedCommit, turnOnCommit)
	}
	if doc.Owners == nil || !reflect.DeepEqual(doc.Owners, want) {
		t.Errorf("%s: owners is %s, want %v", what, raw, want)
	}
	for _, c := range doc.Checks {
		if _, named := c["detail"]; c["name"] == "" || c["result"] != turnon.Pass || !named {
			t.Errorf("%s: the check %v is not named and passing", what, c)
		}
	}
	if len(doc.Checks) == 0 {
		t.Errorf("%s: the report holds no check", what)
	}
	if wantObject := map[string]string{"name": turnOnObject, "state": string(state)}; !reflect.DeepEqual(doc.MarksOnObject, wantObject) {
		t.Errorf("%s: marks_on_object is %v, want %v", what, doc.MarksOnObject, wantObject)
	}
}

// marks-v-production (1): a stack where every check passes, with its owner on the cluster its
// owner-serves entry names, read at its first turn-on with the marks-on object absent; the same
// stack with controller.state off; and the stack read again with the object present. Each report
// holds applied_commit, the sorted owners with each one's key and five location fields, each
// check named and passing, and marks_on_object naming the configured object exactly, absent on its
// 404 and present once found; the off stack's report holds no owner and no owner check.
// TestTheTurnOnReadCommandPrintsOneReportAndExits holds the print and the exit.
func TestMarksVProduction1(t *testing.T) {
	t.Parallel()
	s := StartTurnOnStack(t)
	first := s.AwaitPassing(t, "the first turn-on")
	expectForm(t, "the first turn-on", first, []turnon.Owner{turnOnController}, turnon.ObjectAbsent)
	for _, name := range []string{"owner." + turnOnController.Key, "first_turn_on_account", "planted_keys"} {
		if _, ok := checkOf(first, name); !ok {
			t.Errorf("the first turn-on's report has no check %s: %+v", name, first.Checks)
		}
	}

	on := s.In.Owners
	s.In.Owners = turnon.Owners{{Owner: turnOnController, On: false}}
	off := s.Read(t)
	s.In.Owners = on
	if !off.Passed() {
		t.Errorf("the off stack's read failed: %s", checksOf(off))
	}
	expectForm(t, "the off stack", off, nil, turnon.ObjectAbsent)
	for _, c := range off.Checks {
		if strings.HasPrefix(c.Name, "owner.") {
			t.Errorf("the off stack's read checked an owner: %+v", c)
		}
	}

	s.R.Object.Set(fanouttest.MarksObjectFound)
	present := s.Read(t)
	if !present.Passed() {
		t.Errorf("the read with the object present failed: %s", checksOf(present))
	}
	expectForm(t, "the object present", present, []turnon.Owner{turnOnController}, turnon.ObjectPresent)
	for _, name := range []string{"first_turn_on_account", "planted_keys"} {
		if c, ok := checkOf(present, name); ok {
			t.Errorf("%s ran with the object present: %+v", name, c)
		}
	}
}

type turnOnFault struct {
	name  string
	plant func(t *testing.T) (undo func())
	check string
	names string
}

func (s *TurnOnStack) changeStream(t *testing.T, stream string, change func(*jetstream.StreamConfig)) func() {
	t.Helper()
	js := s.R.Ops.JetStream(stream)
	info, err := js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	was := info.CachedInfo().Config
	cfg := was
	cfg.Subjects = slices.Clone(was.Subjects)
	change(&cfg)
	if _, err := js.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatalf("change %s: %v", stream, err)
	}
	return func() {
		if _, err := js.UpdateStream(testnats.Context(t), was); err != nil {
			t.Fatalf("give %s its settings again: %v", stream, err)
		}
	}
}

func (s *TurnOnStack) changeEndReader(t *testing.T, partition uint32, change func(*jetstream.ConsumerConfig)) func() {
	t.Helper()
	stream := "KV_" + native.EndsBucket
	js := s.R.Ops.JetStream(stream)
	cfg := scan.EndReaderConsumerConfig(partition)
	change(&cfg)
	if _, err := js.UpdateConsumer(testnats.Context(t), stream, cfg); err != nil {
		t.Fatalf("change %s: %v", cfg.Durable, err)
	}
	return func() {
		if _, err := js.UpdateConsumer(testnats.Context(t), stream, scan.EndReaderConsumerConfig(partition)); err != nil {
			t.Fatalf("give %s its settings again: %v", cfg.Durable, err)
		}
	}
}

func (s *TurnOnStack) faults() []turnOnFault {
	ends, marks, notifications := "KV_"+native.EndsBucket, "KV_"+native.MarksBucket, bus.Stream
	live, starts, owners := s.In.Population.Live, s.In.Population.StartsPerMinute, uint64(len(s.In.Owners))
	records := topology.MarkRecordsMaxCount(live, starts)
	held := records + topology.MarkTombstonesMaxCount(live, starts)
	values := records*uint64(native.MarkRecordMaxBytes) + held*uint64(native.HeldMaxBytes)
	valuesOnly := int64((values*10 + turnOnFillTenths - 1) / turnOnFillTenths)
	withoutCapture := func(family string) func(t *testing.T) func() {
		return func(t *testing.T) func() {
			return s.changeStream(t, notifications, func(c *jetstream.StreamConfig) {
				if !slices.Contains(c.Subjects, family) {
					t.Fatalf("%s captures no %s to take away: %q", notifications, family, c.Subjects)
				}
				c.Subjects = slices.DeleteFunc(c.Subjects, func(subject string) bool { return subject == family })
			})
		}
	}
	faults := []turnOnFault{
		{
			name: "envoy_session_ends below its terms", check: "store_room." + native.EndsBucket, names: "outside its 30% free room",
			plant: func(t *testing.T) func() {
				return s.changeStream(t, ends, func(c *jetstream.StreamConfig) {
					c.MaxBytes = int64(topology.SessionEndsNeedBytes(live, starts, owners) / 2)
				})
			},
		},
		{
			name: "envoy_session_marks holding its values alone", check: "store_room." + native.MarksBucket, names: "outside its 30% free room",
			plant: func(t *testing.T) func() {
				return s.changeStream(t, marks, func(c *jetstream.StreamConfig) { c.MaxBytes = valuesOnly })
			},
		},
		{
			name: "envoy_session_ends without allow_direct", check: "store_settings." + native.EndsBucket, names: "allow_direct false, want true",
			plant: func(t *testing.T) func() {
				return s.changeStream(t, ends, func(c *jetstream.StreamConfig) { c.AllowDirect = false })
			},
		},
		{
			name: "a missing end-reader durable", check: "end_readers", names: "p0: " + scan.ReaderDurable(native.EndsBucket, 0),
			plant: func(t *testing.T) func() {
				js := s.R.Ops.JetStream(ends)
				if err := js.DeleteConsumer(testnats.Context(t), ends, scan.ReaderDurable(native.EndsBucket, 0)); err != nil {
					t.Fatalf("delete partition 0's end-reader durable: %v", err)
				}
				return func() {
					if _, err := js.CreateConsumer(testnats.Context(t), ends, scan.EndReaderConsumerConfig(0)); err != nil {
						t.Fatalf("make partition 0's end-reader durable again: %v", err)
					}
				}
			},
		},
		{
			name: "an end-reader durable with another filter", check: "end_readers", names: "p1: " + scan.ReaderDurable(native.EndsBucket, 1) + ": filters",
			plant: func(t *testing.T) func() {
				return s.changeEndReader(t, 1, func(c *jetstream.ConsumerConfig) { c.FilterSubject = "$KV." + native.EndsBucket + ".hold.>" })
			},
		},
		{
			name: "ENVOY_NOTIFICATIONS without the marks' capture", check: "notifications_capture", names: native.MarkOwnerPrefix + ">",
			plant: withoutCapture(native.MarkOwnerPrefix + ">"),
		},
		{
			name: "ENVOY_NOTIFICATIONS without the owner lanes' capture", check: "notifications_capture", names: native.OwnerWakePrefix + ">",
			plant: withoutCapture(native.OwnerWakePrefix + ">"),
		},
	}
	for _, name := range append(turnon.ReplicaSeries(), turnon.PartitionSeries()...) {
		faults = append(faults, turnOnFault{
			name: name + " missing", check: "series." + name, names: name,
			plant: func(*testing.T) func() {
				for _, f := range s.Fanout {
					f.Drop(name)
				}
				return func() {
					for _, f := range s.Fanout {
						f.Keep()
					}
				}
			},
		})
	}
	const policy = "envoy_marks_fanout_lag"
	faults = append(faults, []turnOnFault{
		{
			name: "a missing alert policy", check: "policy." + policy, names: strconv.Quote(policy),
			plant: func(t *testing.T) func() {
				was, err := s.Policies.Policies(testnats.Context(t), policy)
				if err != nil || len(was) != 1 {
					t.Fatalf("the policy store holds %+v, %v of %s; want one policy", was, err, policy)
				}
				s.Policies.Remove(policy)
				return func() { s.Policies.Change(policy, func(p *turnon.Policy) { *p = was[0] }) }
			},
		},
		{
			name: "the owner's Deployment without the label", check: "owner." + turnOnController.Key, names: "has no label " + turnOnLabel,
			plant: s.ownerLabels(map[string]string{"app": "session-controller"}),
		},
		{
			name: "the owner's Deployment declaring two rules", check: "owner." + turnOnController.Key, names: "leaves out owner-lane",
			plant: s.ownerLabels(map[string]string{turnOnLabel: "restore-last-intent.lane-reader"}),
		},
		{
			name: "a rendered host user", check: turnon.InputHostUsers, names: `renders the host user "host-user"`,
			plant: func(*testing.T) func() {
				s.In.HostUsers = []string{"host-user"}
				return func() { s.In.HostUsers = nil }
			},
		},
		{
			name: "ENVOY_MARKS_ON_OBJECT naming another object", check: "fanout_marks_on_object", names: `"gs://marks-on/another"`,
			plant: s.fanoutSetting(service.MarksOnObjectSetting, "gs://marks-on/another"),
		},
		{
			name: "ENVOY_FANOUT_OWNER_LANES leaving out an owner", check: "fanout_owner_lanes", names: "leaves out the owner " + turnOnOwner,
			plant: s.fanoutSetting(service.OwnerLanesSetting, nativeaccounts.RigOwner),
		},
		{
			name: "a role service replica at 0", check: "roles_marks_reader_ready", names: "reads " + turnon.RolesReadySeries + " 0, want 1",
			plant: func(*testing.T) func() {
				s.Roles[1].SetMarksReaderReady(false)
				return func() { s.Roles[1].SetMarksReaderReady(true) }
			},
		},
		{
			name: "a role service replica of an older release", check: "roles_marks_reader_ready", names: "exports no " + turnon.RolesReadySeries,
			plant: func(*testing.T) func() {
				s.OlderRoles = []http.Handler{OlderRoleService()}
				return func() { s.OlderRoles = nil }
			},
		},
		{
			name: "a role on the legacy path", check: "roles_legacy_path_roles", names: "reads " + turnon.RolesLegacySeries + " 1, want 0",
			plant: func(*testing.T) func() {
				s.Roles[0].SetLegacyPathRoles(1)
				return func() { s.Roles[0].SetLegacyPathRoles(0) }
			},
		},
		{
			name: "a listener replica at 0", check: "listener_mark_families_private", names: "reads " + turnon.ListenerPrivateSeries + " 0, want 1",
			plant: s.plantedListener(fanouttest.ListenerAtZero),
		},
		{
			name: "a listener replica of an older release", check: "listener_mark_families_private", names: "exports no " + turnon.ListenerPrivateSeries,
			plant: s.plantedListener(fanouttest.ListenerWithoutSeries),
		},
	}...)
	return faults
}

func (s *TurnOnStack) ownerLabels(labels map[string]string) func(*testing.T) func() {
	return func(*testing.T) func() {
		was := s.Owners[turnOnController]
		s.Owners[turnOnController] = labels
		return func() { s.Owners[turnOnController] = was }
	}
}

func (s *TurnOnStack) fanoutSetting(name, value string) func(*testing.T) func() {
	return func(*testing.T) func() {
		was := s.FanoutEnv[name]
		s.FanoutEnv[name] = value
		return func() { s.FanoutEnv[name] = was }
	}
}

func (s *TurnOnStack) plantedListener(planted fanouttest.PlantedListener) func(*testing.T) func() {
	return func(*testing.T) func() {
		listening := s.Listeners
		s.Listeners = append(slices.Clone(listening), fanouttest.ListenerTarget{Planted: planted})
		return func() { s.Listeners = listening }
	}
}

type plantedKey struct{ bucket, key string }

func (p plantedKey) subject() string { return "$KV." + p.bucket + "." + p.key }

func (p plantedKey) plant(t *testing.T, ops fanouttest.Operators) {
	t.Helper()
	if _, err := ops.JetStream("KV_"+p.bucket).Publish(testnats.Context(t), p.subject(), []byte("{}")); err != nil {
		t.Fatalf("plant %s: %v", p.subject(), err)
	}
}

// marks-v-production (2): the stack of (1) with one check failing in turn, each planted on the
// running stack and undone before the next: a store below its terms, envoy_session_marks sized
// for its messages' values alone, a store setting off its fixed one, a missing and a misconfigured
// end-reader durable, ENVOY_NOTIFICATIONS without either mark family's capture, each series of
// component 7 missing, a missing policy, an owner without the label or with two rule names, a
// rendered host user, fan-out's Deployment naming another object or leaving an owner out of its
// lanes, a role service replica at 0 and one of an older release, a role on the legacy path, a
// listener at 0 and one of an older release; and at a first turn-on each planted key of
// envoy_fanout and a planted mark.<sid> record, each named, the same keys with the object present,
// which pass, an object read that errors, and a mark bucket outside the Store account, the one
// fault on a stack of its own, since a bucket's account is set where it is made. Each failing
// report names its failed check. --population's and the owner-serves file's faults are
// infra/fanoutcmd's (TestMarksVProduction2Population, TestMarksVProduction2OwnerServes).
func TestMarksVProduction2(t *testing.T) {
	t.Parallel()
	s := StartTurnOnStack(t)
	s.AwaitPassing(t, "the stack before its faults")
	for _, fault := range s.faults() {
		t.Run(fault.name, func(t *testing.T) {
			undo := fault.plant(t)
			report := s.Read(t)
			undo()
			expectFailed(t, report, fault.check, fault.names)
			s.AwaitPassing(t, "the stack once "+fault.name+" is undone")
		})
	}

	planted := []plantedKey{
		{native.FanoutBucket, native.WakeKeyKey},
		{native.FanoutBucket, native.MarkCopyKeyPrefix + plantedSession},
		{native.FanoutBucket, native.MarkHeldKeyPrefix + plantedSession},
		{native.FanoutBucket, native.MarksRepairKey},
		{native.FanoutBucket, native.MarksRepairKeyPrefix + "0"},
		{native.FanoutBucket, native.AnsweredKeyPrefix + nativeaccounts.RigOwner + "." + plantedSession},
		{native.MarksBucket, native.MarkRecordKeyPrefix + plantedSession},
	}
	var subjects []string
	for _, p := range planted {
		subjects = append(subjects, p.subject())
		t.Run("planted "+p.key+" in "+p.bucket, func(t *testing.T) {
			p.plant(t, s.R.Ops)
			report := s.Read(t)
			fanouttest.HeldPurge(t, s.R.Ops, p.subject())
			expectFailed(t, report, "planted_keys", p.bucket+" holds "+p.key)
			s.AwaitPassing(t, "the stack once the held purge took "+p.subject())
		})
	}

	t.Run("an object read that errors", func(t *testing.T) {
		forbidden := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":403,"message":"the read's account may not read the object"}}`))
		}))
		defer forbidden.Close()
		s.ObjectURL = forbidden.URL
		report := s.Read(t)
		s.ObjectURL = ""
		expectFailed(t, report, "object_read", turnOnObject+" is unreadable")
		if report.MarksOnObject != (turnon.ObjectReport{Name: turnOnObject, State: turnon.ObjectUnreadable}) {
			t.Errorf("marks_on_object is %+v, want %s unreadable", report.MarksOnObject, turnOnObject)
		}
		s.AwaitPassing(t, "the stack once the object reads absent again")
	})

	t.Run("the planted keys with the object present", func(t *testing.T) {
		for _, p := range planted {
			p.plant(t, s.R.Ops)
		}
		s.R.Object.Set(fanouttest.MarksObjectFound)
		report := s.Read(t)
		fanouttest.HeldPurge(t, s.R.Ops, subjects...)
		if !report.Passed() || report.MarksOnObject.State != turnon.ObjectPresent {
			t.Errorf("with every planted key and the object present the report is %+v: %s; want it passed and present", report.MarksOnObject, checksOf(report))
		}
	})

	t.Run("a mark bucket outside the Store account", func(t *testing.T) {
		placement := maps.Clone(joinedPlacement)
		placement["KV_"+native.EndsBucket] = nativeaccounts.MailboxesAccount
		rig := fanouttest.StartRig(t, fanouttest.RigConfig{Partitions: 1, Placement: placement})
		ops := rig.ConnectOperators(t, 0)
		fanouttest.Stores(t, ops, fanouttest.Options{Partitions: 1, Marks: true})
		object := fanouttest.NewMarksObject(t)
		object.Set(fanouttest.MarksObjectAbsent)
		env := maps.Clone(s.FanoutEnv)
		env[service.PartitionsSetting] = "1"
		report := turnOnRead(t, turnon.Sources{
			NATS:       turnon.BusStores(ops.Leader("KV_" + native.MarksBucket)),
			Series:     fanouttest.NewScrapeTarget(fanouttest.ScrapeTargetOptions{Release: s.In.HubRelease, Stack: s.In.Stack}),
			Policies:   s.Policies,
			Owners:     s.Owners,
			Deployment: env,
		}, object.URL(), s.In)
		expectFailed(t, report, "first_turn_on_account", native.EndsBucket+" reads as missing through the Store account's imports")
	})
}

type aheadClock struct {
	clock.Clock
	ahead atomic.Int64
}

func (c *aheadClock) Now() time.Time { return c.Clock.Now().Add(time.Duration(c.ahead.Load())) }

type objectPolls struct {
	turnon.SeriesReader
	instance string
	polls    chan float64
}

func (p *objectPolls) Select(ctx context.Context, sel turnon.Selector) ([]turnon.Sample, error) {
	samples, err := p.SeriesReader.Select(ctx, sel)
	if sel.Name == service.MarksOnObjectSeries && err == nil {
		value := -1.0
		for _, s := range samples {
			if s.Labels["instance"] == p.instance {
				value = s.Value
			}
		}
		select {
		case p.polls <- value:
		default:
		}
	}
	return samples, err
}

// marks-v-production (6): wait-object against three fan-out replicas, the third reading its
// marks-on series as 0: turnon.WaitObject fails at its deadline naming that replica alone, does not
// return while it reads 0, and returns once all three read 1. The third replica reads the object
// through a reader of its own, on a stand-in of its own and a clock the case moves past
// marksobject.AbsentEvery once the object is there, so its next read finds it without a minute's
// wait.
func TestMarksVProductionObject(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	late := fanouttest.NewMarksObject(t)
	late.Set(fanouttest.MarksObjectAbsent)
	lateClock := &aheadClock{Clock: clock.Real()}
	lateReader, err := marksobject.New(turnOnObject, option.WithEndpoint(late.URL()+"/storage/v1/"), option.WithoutAuthentication())
	if err != nil {
		t.Fatalf("the third replica's reader of the marks-on object: %v", err)
	}
	t.Cleanup(func() { _ = lateReader.Close() })
	lateReader.Pace(lateClock, r.Settings.ReWake)
	var replicas []*Fanout
	var handlers []http.Handler
	for i, holder := range []string{"fanout-a", "fanout-b", "fanout-c"} {
		opts := r.FanoutOptions(holder)
		opts.Settings.Marks = false
		if i == 2 {
			marks := *opts.Marks
			marks.Object = lateReader
			opts.Marks = &marks
		}
		f := r.StartFanout(t, i, opts)
		replicas = append(replicas, f)
		handlers = append(handlers, NewFanoutTarget(t, f))
	}
	objectSeries := func() []float64 {
		var values []float64
		for _, f := range replicas {
			value, ok := f.Scrape(t)[service.MarksOnObjectSeries]
			if !ok {
				value = -1
			}
			values = append(values, value)
		}
		return values
	}
	testwait.Until(t, "the replicas' marks-on series to read 1, 1 and 0", func() ([]float64, bool) {
		values := objectSeries()
		return values, slices.Equal(values, []float64{1, 1, 0})
	})
	scrape := fanouttest.NewScrapeTarget(fanouttest.ScrapeTargetOptions{Release: turnOnRelease, Fanout: handlers})
	job := turnon.FanoutJob(turnOnRelease)
	lateInstance := job + "-2:8090"

	err = turnon.WaitObject(testnats.Context(t), scrape, turnOnRelease, time.Now().Add(3*time.Second))
	if err == nil || !strings.Contains(err.Error(), "the "+job+" target "+lateInstance+" reads "+service.MarksOnObjectSeries+" 0") ||
		strings.Contains(err.Error(), job+"-0:") || strings.Contains(err.Error(), job+"-1:") {
		t.Fatalf("WaitObject at its deadline answered %v; want it to name %s alone, reading 0", err, lateInstance)
	}

	polls := &objectPolls{SeriesReader: scrape, instance: lateInstance, polls: make(chan float64, 1024)}
	done := make(chan error, 1)
	go func() {
		done <- turnon.WaitObject(testnats.Context(t), polls, turnOnRelease, time.Now().Add(turnOnSettle))
	}()
	for n := 0; n < 3; {
		select {
		case err := <-done:
			t.Fatalf("WaitObject returned %v after %d polls while %s read 0", err, n, lateInstance)
		case value := <-polls.polls:
			if value != 0 {
				t.Fatalf("WaitObject's poll %d read %s's %s as %v before the object was there; want 0", n+1, lateInstance, service.MarksOnObjectSeries, value)
			}
			n++
		case <-time.After(turnOnSettle):
			t.Fatalf("WaitObject made %d polls in %s", n, turnOnSettle)
		}
	}

	late.Set(fanouttest.MarksObjectFound)
	lateClock.ahead.Add(int64(marksobject.AbsentEvery))
	if err := testwait.Receive(t, "WaitObject's return once "+lateInstance+" reads 1", done); err != nil {
		t.Fatalf("WaitObject answered %v once the object was there for every replica", err)
	}
	if values := objectSeries(); !slices.Equal(values, []float64{1, 1, 1}) {
		t.Errorf("WaitObject returned while the replicas' marks-on series read %v", values)
	}
}

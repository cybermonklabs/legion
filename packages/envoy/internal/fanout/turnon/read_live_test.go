//go:build natslive

package turnon_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/turnon"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// noSeries, noPolicies, noOwners and twoPartitions stand in for the readers this test does not
// judge.
type noSeries struct{}

func (noSeries) Select(context.Context, turnon.Selector) ([]turnon.Sample, error) { return nil, nil }

func (noSeries) Query(context.Context, string) ([]turnon.Sample, error) { return nil, nil }

type noPolicies struct{}

func (noPolicies) Policies(context.Context, string) ([]turnon.Policy, error) { return nil, nil }

type noOwners struct{}

func (noOwners) OwnerLabels(context.Context, turnon.Owner) (map[string]string, error) {
	return nil, nil
}

type twoPartitions struct{}

func (twoPartitions) FanoutEnv(context.Context) ([]map[string]string, error) {
	return []map[string]string{{service.PartitionsSetting: "2"}}, nil
}

// TestTheTurnOnReadListsBothBuckets reads the two buckets fanouttest's in-process cluster makes
// with Options.Marks: a mark.<sid> record planted in envoy_session_marks and a key planted in
// envoy_fanout are each named and fail the read while the marks-on object reads absent, and pass
// once it reads present.
func TestTheTurnOnReadListsBothBuckets(t *testing.T) {
	t.Parallel()
	const partitions = 2
	rig := fanouttest.StartRig(t, fanouttest.RigConfig{Partitions: partitions})
	ops := rig.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{Partitions: partitions, Marks: true})
	marksStream, fanoutStream := "KV_"+native.MarksBucket, "KV_"+native.FanoutBucket
	ctx := testnats.Context(t)
	for stream, key := range map[string]string{
		marksStream:  "$KV." + native.MarksBucket + "." + native.MarkRecordKeyPrefix + "ses_planted",
		fanoutStream: "$KV." + native.FanoutBucket + "." + native.MarkHeldKeyPrefix + "ses_planted",
	} {
		if _, err := ops.JetStream(stream).Publish(ctx, key, []byte("{}")); err != nil {
			t.Fatalf("plant %s: %v", key, err)
		}
	}
	object := fanouttest.NewMarksObject(t)
	const setting = "gs://marks-on/stack"
	in := turnon.Inputs{AppliedCommit: strings.Repeat("a", 40), MarksOnObject: setting}

	read := func(t *testing.T, state fanouttest.MarksObjectState) turnon.Report {
		t.Helper()
		object.Set(state)
		reader, err := marksobject.New(setting, option.WithEndpoint(object.URL()+"/storage/v1/"), option.WithoutAuthentication())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = reader.Close() })
		src := turnon.Sources{
			NATS:        turnon.BusStores(ops.Leader(marksStream)),
			MarksObject: reader,
			Series:      noSeries{},
			Policies:    noPolicies{},
			Owners:      noOwners{},
			Deployment:  twoPartitions{},
		}
		reading, err := turnon.Read(ctx, src, in)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		return turnon.Judge(reading)
	}
	checkOf := func(report turnon.Report, name string) (turnon.Check, bool) {
		i := slices.IndexFunc(report.Checks, func(c turnon.Check) bool { return c.Name == name })
		if i < 0 {
			return turnon.Check{}, false
		}
		return report.Checks[i], true
	}

	t.Run("the object absent", func(t *testing.T) {
		report := read(t, fanouttest.MarksObjectAbsent)
		if report.MarksOnObject != (turnon.ObjectReport{Name: setting, State: turnon.ObjectAbsent}) {
			t.Errorf("marks_on_object is %+v, want %s absent", report.MarksOnObject, setting)
		}
		planted, ok := checkOf(report, "planted_keys")
		if !ok || planted.Result != turnon.Fail || report.Passed() {
			t.Fatalf("planted_keys is %+v (found %t), report passed %t; want it failed", planted, ok, report.Passed())
		}
		for _, key := range []string{native.MarksBucket + " holds mark.ses_planted", native.FanoutBucket + " holds markheld.ses_planted"} {
			if !strings.Contains(planted.Detail, key) {
				t.Errorf("planted_keys' detail %q does not name %q", planted.Detail, key)
			}
		}
		if c, ok := checkOf(report, "first_turn_on_account"); !ok || c.Result != turnon.Pass {
			t.Errorf("first_turn_on_account is %+v (found %t), want passed: both buckets sit in the Store account", c, ok)
		}
		if c, ok := checkOf(report, "end_readers"); !ok || c.Result != turnon.Pass {
			t.Errorf("end_readers is %+v (found %t), want each partition's durable read as provisioned", c, ok)
		}
	})

	t.Run("the object present", func(t *testing.T) {
		report := read(t, fanouttest.MarksObjectFound)
		if report.MarksOnObject != (turnon.ObjectReport{Name: setting, State: turnon.ObjectPresent}) {
			t.Errorf("marks_on_object is %+v, want %s present", report.MarksOnObject, setting)
		}
		for _, name := range []string{"planted_keys", "first_turn_on_account"} {
			if c, ok := checkOf(report, name); ok {
				t.Errorf("%s ran with the object present: %+v", name, c)
			}
		}
		for _, name := range []string{"object_read", "store_settings." + native.MarksBucket, "store_settings." + native.EndsBucket} {
			if c, ok := checkOf(report, name); !ok || c.Result != turnon.Pass {
				t.Errorf("%s is %+v (found %t), want passed", name, c, ok)
			}
		}
	})
}

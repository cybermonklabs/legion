package topology_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Each declared store's subject count follows R2's order: the message-count limit, the count the
// row states, ten times the measured count or the rate's messages where larger, and for a new store
// its byte limit ÷ its mean message size; a row whose input is owed counts at its stated terms where
// its byte limit is a placeholder below them, and names what it waits for. The breaks it catches:
// ENVOY_CI_EVENTS at one subject per message, a rate ignored, a placeholder floor taken as a bound.
func TestEachStoreTakesItsR2SubjectCount(t *testing.T) {
	t.Parallel()
	want := map[string]struct {
		count, rule string
		owed        bool
	}{
		topology.Stream:                          {"1496200", "ten times", false},
		topology.MailboxStream:                   {"85220", "one subject for each session", false},
		"KV_" + topology.DPoPProofBucket:         {"92310", "rates write in their hold", false},
		"KV_" + topology.LegionAgentBucket:       {"0", "ten times", false},
		"KV_legion_tasks":                        {"828505", "byte limit ÷ the mean size", false},
		topology.MeasureStream:                   {"0", "byte limit ÷ the mean size", false},
		topology.CIEventsStream:                  {"12120", "ci-census-model", false},
		topology.CICopiesStream:                  {"0", "byte limit ÷ the mean size", true},
		topology.CIReceiptsStream:                {"0", "byte limit ÷ the mean size", true},
		"KV_" + topology.InterestBucket:          {"150790", "ten times", false},
		"KV_" + topology.SessionBucket:           {"31550", "ten times", false},
		"KV_" + topology.KnownSessionBucket:      {"354130", "ten times", false},
		"KV_" + native.TransfersBucket:           {"21690", "one key for each of its records", false},
		"KV_" + topology.PresenceBucket:          {"0", "byte limit ÷ the mean size", true},
		"KV_" + topology.RoleClaimBucket:         {"360670", "ten times", false},
		"KV_" + topology.CIStateBucket:           {"1057160", "ten times", false},
		"KV_" + topology.WebhookRedeliveryBucket: {"188890", "ten times", false},
		"KV_" + topology.WebhookHandledBucket:    {"63930125", "2 keys for each of 123.322 deliveries", false},
		topology.IntakeDeliveriesStream:          {"1600000", "max_msgs", false},
		"OBJ_" + topology.IntakeBodiesBucket:     {"40706", "byte limit ÷ the mean size", false},
		"KV_" + topology.ListenerStateBucket:     {"808541", "byte limit ÷ the mean size", true},
		"KV_" + topology.LastSeenBucket:          {"319569", "byte limit ÷ the mean size", false},
		"KV_" + topology.PrivateProjectsBucket:   {"418248", "byte limit ÷ the mean size", false},
		"KV_" + topology.PrivacyAnswerBucket:     {"2", "answer and session_use_floor", false},
		"KV_" + topology.CIEvidenceBucket:        {"15099203", "byte limit ÷ the mean size", false},
		"KV_" + topology.MergeStateBucket:        {"75060", "at ten times", false},
		"KV_" + topology.SessionRecordsBucket:    {"176005", "44,000 records of each", false},
		"KV_" + topology.FanoutStateBucket:       {"255687", "one subject for each key", false},
		"KV_" + topology.FanoutLivenessBucket:    {"72071", "byte limit ÷ the mean size", false},
	}
	stores := topology.Declared()
	if len(stores) != len(want) {
		t.Errorf("the table declares %d stores, want %d", len(stores), len(want))
	}
	for _, store := range stores {
		name, got := store.Name(), store.SubjectCount()
		w, ok := want[name]
		if !ok {
			t.Errorf("%s: no subject count is pinned for it", name)
			continue
		}
		if got.Value != w.count || !strings.Contains(got.Source, w.rule) || (got.Owed != "") != w.owed {
			t.Errorf("%s counts %s subjects by %q, owed %q; want %s by %q, owed %t", name, got.Value, got.Source, got.Owed, w.count, w.rule, w.owed)
		}
	}
}

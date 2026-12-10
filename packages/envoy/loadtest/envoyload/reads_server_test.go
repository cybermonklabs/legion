package envoyload

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/pprof/profile"
)

// capturedServerID is the server nats-0 of the captures under testdata/captured/nats and audit.
const capturedServerID = "NCV4W2574E2SRYQXNNOHHYID7OFYPI4NYZSK7BRG2ABGH5WROEQHHQUL"

func capturedTime(t *testing.T, text string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// replaceOnce replaces the one old of s, failing where s has none.
func replaceOnce(t *testing.T, s, old, replacement string) string {
	t.Helper()
	if strings.Count(s, old) != 1 {
		t.Fatalf("the text has %d of %q, want 1", strings.Count(s, old), old)
	}
	return strings.Replace(s, old, replacement, 1)
}

func TestTheServerReadsParseTheCapturedMonitorAnswers(t *testing.T) {
	t.Parallel()

	t.Run("varz", func(t *testing.T) {
		t.Parallel()
		got, err := ParseVarz(capturedBytes(t, "nats/varz.json"))
		if err != nil {
			t.Fatal(err)
		}
		if now := capturedTime(t, "2026-12-09T23:57:37.582413718Z"); !got.Now.Equal(now) {
			t.Errorf("now: got %v, want %v", got.Now, now)
		}
		got.Now = time.Time{}
		want := VarzSnapshot{
			ServerID:       capturedServerID,
			ServerName:     "nats-0",
			Version:        "2.15.3",
			Mem:            21549056,
			Connections:    1,
			InMsgs:         10084,
			InBytes:        1102725,
			InClientMsgs:   37,
			InClientBytes:  1624,
			OutMsgs:        10221,
			OutBytes:       1132362,
			OutClientMsgs:  147,
			OutClientBytes: 98108,
			JetStream:      VarzJetStream{Stats: VarzJetStreamStats{Memory: 338, Storage: 552, API: JetStreamAPIStats{Level: 5, Total: 14}}},
		}
		if got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
		if _, err := ParseVarz([]byte(`{"server_name":"nats-0"}`)); err == nil {
			t.Error("ParseVarz read an answer without server_id or now")
		}
	})

	t.Run("jsz", func(t *testing.T) {
		t.Parallel()
		pageData := [][]byte{capturedBytes(t, "nats/jsz-page-0.json"), capturedBytes(t, "nats/jsz-page-1.json")}
		first, err := ParseJszPage(pageData[0])
		if err != nil {
			t.Fatal(err)
		}
		if first.ServerID != capturedServerID || first.Total != 1 || first.Accounts != 1 || first.Streams != 4 || first.Consumers != 4 ||
			first.Messages != 10 || first.Bytes != 890 || first.Memory != 338 || first.Storage != 552 ||
			first.API != (JetStreamAPIStats{Level: 5, Total: 14}) || len(first.AccountDetails) != 1 || first.IsTerminalPage() {
			t.Fatalf("page 0: got %+v", first)
		}
		account := first.AccountDetails[0]
		if account.Name != "ENVOY" || account.ID != "ENVOY" || account.Memory != 1014 || account.Storage != 1656 ||
			account.API != (JetStreamAPIStats{Total: 53, Errors: 3}) || len(account.Streams) != 4 {
			t.Fatalf("page 0 account: got %+v", account)
		}
		type streamSummary struct {
			name, storage, leader      string
			messages, bytes            uint64
			replicas, consumers, peers int
		}
		var streams []streamSummary
		var messages, bytes uint64
		for _, s := range account.Streams {
			if s.Cluster == nil {
				t.Fatalf("stream %s has no cluster", s.Name)
			}
			streams = append(streams, streamSummary{s.Name, s.Config.Storage, s.Cluster.Leader, s.State.Messages, s.State.Bytes, s.Config.Replicas, len(s.Consumers), len(s.Cluster.Replicas)})
			messages += s.State.Messages
			bytes += s.State.Bytes
		}
		wantStreams := []streamSummary{
			{"CAPTURE_DIRECT", "memory", "nats-0", 3, 306, 3, 0, 2},
			{"ENVOY_NOTIFICATIONS", "file", "nats-2", 6, 552, 3, 0, 2},
			{"CAPTURE_PAGES", "memory", "nats-0", 0, 0, 3, 4, 2},
			{"CAPTURE_PUBLISH", "memory", "nats-1", 1, 32, 3, 0, 2},
		}
		if !slices.Equal(streams, wantStreams) {
			t.Errorf("page 0 streams: got %+v, want %+v", streams, wantStreams)
		}
		if messages != first.Messages || bytes != first.Bytes {
			t.Errorf("the streams hold %d messages of %d bytes, the page says %d of %d", messages, bytes, first.Messages, first.Bytes)
		}
		direct := account.Streams[0]
		wantReplicas := []JszPeerInfo{
			{Name: "nats-1", Current: true, Active: 400920561, Peer: "yrzKKRBu"},
			{Name: "nats-2", Current: true, Active: 400911938, Peer: "cnrtt3eg"},
		}
		if !direct.Created.Equal(capturedTime(t, "2026-12-09T23:45:53.155078367Z")) || direct.Cluster.RaftGroup != "S-R3M-do2F0oOS" ||
			!slices.Equal(direct.Cluster.Replicas, wantReplicas) || !slices.Equal(direct.Config.Subjects, []string{"capture.direct"}) ||
			direct.Config.Retention != "limits" || direct.State != (JszStreamState{Messages: 3, Bytes: 306, FirstSeq: 1, LastSeq: 3, NumSubjects: 1}) {
			t.Errorf("stream CAPTURE_DIRECT: got %+v with cluster %+v", direct, direct.Cluster)
		}
		var consumers []string
		for _, c := range account.Streams[2].Consumers {
			if c.StreamName != "CAPTURE_PAGES" || c.Cluster == nil || c.Delivered != (JszSequenceInfo{}) || c.NumPending != 0 {
				t.Errorf("consumer %+v", c)
			}
			consumers = append(consumers, c.Name)
		}
		if want := []string{"capture_page_0", "capture_page_1", "capture_page_2", "capture_page_3"}; !slices.Equal(consumers, want) {
			t.Errorf("CAPTURE_PAGES consumers: got %v, want %v", consumers, want)
		}
		if c := account.Streams[2].Consumers[0]; c.Cluster.Leader != "nats-1" || c.Cluster.RaftGroup != "C-R3M-WLtwqZtr" {
			t.Errorf("capture_page_0 cluster: got %+v", c.Cluster)
		}

		second, err := ParseJszPage(pageData[1])
		if err != nil {
			t.Fatal(err)
		}
		if !second.IsTerminalPage() || second.Total != 1 || second.ServerID != capturedServerID || second.Streams != 4 ||
			!second.Now.Equal(capturedTime(t, "2026-12-09T23:57:37.644260308Z")) {
			t.Errorf("page 1: got %+v", second)
		}

		var offsets []int
		pages, err := CollectJszPages(t.Context(), func(_ context.Context, offset int) ([]byte, error) {
			offsets = append(offsets, offset)
			if offset >= len(pageData) {
				t.Fatalf("CollectJszPages read past the terminal page, at offset %d", offset)
			}
			return pageData[offset], nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(pages) != 2 || !reflect.DeepEqual(pages[0], first) || !reflect.DeepEqual(pages[1], second) || !slices.Equal(offsets, []int{0, 1}) {
			t.Errorf("CollectJszPages: read offsets %v into %d pages", offsets, len(pages))
		}
		ignoresOffset := func(context.Context, int) ([]byte, error) { return pageData[0], nil }
		if _, err := CollectJszPages(t.Context(), ignoresOffset); err == nil || !strings.Contains(err.Error(), "ignores offset") {
			t.Errorf("a server that ignores offset: got %v", err)
		}
		refused := errors.New("connection refused")
		failing := func(context.Context, int) ([]byte, error) { return nil, refused }
		if _, err := CollectJszPages(t.Context(), failing); !errors.Is(err, refused) {
			t.Errorf("a failed read: got %v, want %v", err, refused)
		}
	})

	t.Run("raftz", func(t *testing.T) {
		t.Parallel()
		got, err := ParseRaftz(capturedBytes(t, "nats/raftz.json"))
		if err != nil {
			t.Fatal(err)
		}
		want := RaftzSnapshot{Groups: []RaftGroup{{
			Account:       "SYS",
			Group:         "_meta_",
			ID:            "S1Nunr6R",
			State:         "FOLLOWER",
			Size:          3,
			QuorumNeeded:  2,
			Committed:     33,
			Applied:       33,
			Leader:        "yrzKKRBu",
			EverHadLeader: true,
			Term:          1,
			PTerm:         1,
			PIndex:        33,
			Peers: map[string]RaftPeer{
				"cnrtt3eg": {Name: "nats-2", Known: true},
				"yrzKKRBu": {Name: "nats-1", Known: true, LastSeen: "5.782123ms"},
			},
		}}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("got %+v, want %+v", got, want)
		}
		if _, err := ParseRaftz([]byte(`{"SYS":{"_meta_":{"id":"S1Nunr6R"}}}`)); err == nil {
			t.Error("ParseRaftz read a group without a state")
		}
	})

	t.Run("subsz", func(t *testing.T) {
		t.Parallel()
		before, err := ParseSubsz(capturedBytes(t, "audit/subsz-ENVOY-before.json"))
		if err != nil {
			t.Fatal(err)
		}
		after, err := ParseSubsz(capturedBytes(t, "audit/subsz-ENVOY-after.json"))
		if err != nil {
			t.Fatal(err)
		}
		if !before.Now.Equal(capturedTime(t, "2026-12-09T23:45:17.316353397Z")) || !after.Now.Equal(capturedTime(t, "2026-12-09T23:45:19.64024483Z")) {
			t.Errorf("now: got %v and %v", before.Now, after.Now)
		}
		before.Now, after.Now = time.Time{}, time.Time{}
		wantBefore := SubszSnapshot{ServerID: capturedServerID, NumSubscriptions: 5, NumInserts: 5, Limit: 1024}
		if !reflect.DeepEqual(before, wantBefore) {
			t.Errorf("before: got %+v, want %+v", before, wantBefore)
		}
		wantAfter := SubszSnapshot{
			ServerID:         capturedServerID,
			NumSubscriptions: 8,
			NumInserts:       8,
			Total:            1,
			Limit:            1024,
			Subscriptions:    []SubszEntry{{Account: auditAccount, AccountTag: auditAccount, Subject: advisorySubject, SID: "1", CID: 27}},
		}
		if !reflect.DeepEqual(after, wantAfter) {
			t.Errorf("after: got %+v, want %+v", after, wantAfter)
		}
	})

	t.Run("heap profile", func(t *testing.T) {
		t.Parallel()
		p, err := ParseHeapProfile(capturedBytes(t, "nats/heap.pb.gz"))
		if err != nil {
			t.Fatal(err)
		}
		var sampleTypes []string
		for _, st := range p.SampleType {
			sampleTypes = append(sampleTypes, st.Type+"/"+st.Unit)
		}
		if want := []string{"alloc_objects/count", "alloc_space/bytes", "inuse_objects/count", "inuse_space/bytes"}; !slices.Equal(sampleTypes, want) {
			t.Errorf("sample types: got %v, want %v", sampleTypes, want)
		}
		if len(p.Sample) != 38 || p.Period != 524288 || p.PeriodType == nil || p.PeriodType.Type != "space" || p.TimeNanos != 1796860657698452887 {
			t.Errorf("got %d samples, period %d of %+v at %d", len(p.Sample), p.Period, p.PeriodType, p.TimeNanos)
		}
		const queueOutbound = "github.com/nats-io/nats-server/v2/server.(*client).queueOutbound"
		if !slices.ContainsFunc(p.Function, func(f *profile.Function) bool { return f.Name == queueOutbound }) {
			t.Errorf("the profile has no function %s", queueOutbound)
		}
		if _, err := ParseHeapProfile(capturedBytes(t, "nats/heap-debug1.txt")); err == nil {
			t.Error("ParseHeapProfile read the debug=1 text")
		}
	})

	t.Run("heap debug1", func(t *testing.T) {
		t.Parallel()
		got, err := ParseHeapDebug1MemStats(capturedBytes(t, "nats/heap-debug1.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if got.MaxRSS == nil || *got.MaxRSS != 22089728 {
			t.Errorf("MaxRSS: got %v, want 22089728", got.MaxRSS)
		}
		got.MaxRSS = nil
		want := MemStats{
			Alloc:         6350000,
			TotalAlloc:    24374464,
			Sys:           22386952,
			Mallocs:       203631,
			Frees:         174057,
			HeapAlloc:     6350000,
			HeapSys:       15335424,
			HeapIdle:      7249920,
			HeapInuse:     8085504,
			HeapReleased:  6463488,
			HeapObjects:   29574,
			StackInuse:    1441792,
			StackSys:      1441792,
			MSpanInuse:    98400,
			MSpanSys:      130560,
			MCacheInuse:   4592,
			MCacheSys:     16072,
			BuckHashSys:   1451874,
			GCSys:         3347184,
			OtherSys:      664046,
			NextGC:        7663930,
			LastGC:        1796860580554019689,
			NumGC:         9,
			GCCPUFraction: 3.891039759946211e-06,
		}
		copy(want.PauseNs[:], []uint64{70005, 23626, 26229, 25258, 31037, 79389, 50096, 59520, 65487})
		copy(want.PauseEnd[:], []uint64{
			1796859919640897058, 1796859934866682428, 1796859971334420751, 1796859996079369154, 1796860116153993164,
			1796860220425003166, 1796860340454112745, 1796860460475510565, 1796860580554019689,
		})
		if got != want {
			t.Errorf("got %+v, want %+v", got, want)
		}
		if got.PauseEnd[(got.NumGC+255)%256] != got.LastGC {
			t.Errorf("the last pause ends at %d, not at LastGC %d", got.PauseEnd[(got.NumGC+255)%256], got.LastGC)
		}
	})
}

func TestTheMemStatsSectionSumsToSys(t *testing.T) {
	t.Parallel()
	captured := string(capturedBytes(t, "nats/heap-debug1.txt"))
	// A copy whose Stack has less in use than its sys, so that reading in use as sys shows.
	stackSplit := replaceOnce(t, captured, "# Stack = 1441792 / 1441792\n", "# Stack = 1048576 / 1441792\n")
	for _, row := range []struct {
		name     string
		text     func(t *testing.T) string
		parseErr bool
		sumErr   bool
	}{
		{name: "the captured section", text: func(*testing.T) string { return captured }},
		{name: "a Stack with less in use than sys", text: func(*testing.T) string { return stackSplit }},
		{
			name:     "the section cut off",
			text:     func(*testing.T) string { return captured[:strings.Index(captured, "\n"+memStatsHeader+"\n")] },
			parseErr: true,
		},
		{
			name: "the section cut after GCSys",
			text: func(*testing.T) string {
				end := strings.Index(captured, "# GCSys = ")
				return captured[:end+strings.IndexByte(captured[end:], '\n')+1]
			},
			parseErr: true,
		},
		{
			name: "GCSys changed",
			text: func(t *testing.T) string {
				return replaceOnce(t, captured, "# GCSys = 3347184\n", "# GCSys = 3347185\n")
			},
			sumErr: true,
		},
		{
			name: "Stack's in use read as its sys",
			text: func(t *testing.T) string {
				return replaceOnce(t, stackSplit, "# Stack = 1048576 / 1441792\n", "# Stack = 1048576 / 1048576\n")
			},
			sumErr: true,
		},
		{
			name: "MSpan's in use read as its sys",
			text: func(t *testing.T) string {
				return replaceOnce(t, captured, "# MSpan = 98400 / 130560\n", "# MSpan = 98400 / 98400\n")
			},
			sumErr: true,
		},
		{
			name: "MCache's in use read as its sys",
			text: func(t *testing.T) string {
				return replaceOnce(t, captured, "# MCache = 4592 / 16072\n", "# MCache = 4592 / 4592\n")
			},
			sumErr: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, err := ParseHeapDebug1MemStats([]byte(row.text(t)))
			if row.parseErr {
				if err == nil {
					t.Fatal("ParseHeapDebug1MemStats read it")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := m.VerifySysSum(); (err != nil) != row.sumErr {
				t.Errorf("VerifySysSum: got %v, want an error %v", err, row.sumErr)
			}
		})
	}
}

func TestAQuietVarzHasNoInflight(t *testing.T) {
	t.Parallel()
	quiet, err := ParseVarz(capturedBytes(t, "audit/quiet-varz.json"))
	if err != nil {
		t.Fatal(err)
	}
	if api := quiet.JetStream.Stats.API; api != (JetStreamAPIStats{Level: 5}) {
		t.Errorf("quiet: got %+v, want inflight 0 and absent", api)
	}
	busy, err := ParseVarz(capturedBytes(t, "audit/busy-varz.json"))
	if err != nil {
		t.Fatal(err)
	}
	if api := busy.JetStream.Stats.API; api != (JetStreamAPIStats{Level: 5, Total: 14, Inflight: 24, InflightPresent: true}) {
		t.Errorf("busy: got %+v, want inflight 24 and present", api)
	}
	var zero JetStreamAPIStats
	if err := zero.UnmarshalJSON([]byte(`{"level":5,"total":14,"errors":0,"inflight":0}`)); err != nil || !zero.InflightPresent || zero.Inflight != 0 {
		t.Errorf("an inflight of 0: got %+v, %v, want it present", zero, err)
	}
}

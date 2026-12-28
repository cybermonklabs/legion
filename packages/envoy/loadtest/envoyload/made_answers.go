package envoyload

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/pprof/profile"

	"github.com/sjawhar/envoy/internal/bus"
)

const (
	madeNATSVersion = "2.15.4"
	madeDiskLine    = " 259       0 nvme1n1 39709 6334 3519699 39391 564228 1938248 67993346 2932671 0 219818 2972062 0 0 0 0 0 0\n"
	madeAuditClient = 7
)

type madeServer struct {
	name     string
	now      time.Time
	groups   int
	apiTotal int64
	audited  bool
}

func (s madeServer) answer(path string) ([]byte, error) {
	asked, err := url.Parse(path)
	if err != nil {
		return nil, err
	}
	query := asked.Query()
	switch asked.Path {
	case "/debug/pprof/heap":
		if query.Get("debug") == "1" {
			return madeHeapDebug1(), nil
		}
		return madeHeapProfile()
	case "/varz":
		return json.Marshal(VarzSnapshot{ServerID: madeServerID(s.name), ServerName: s.name, Version: madeNATSVersion, Now: s.now,
			JetStream: VarzJetStream{Stats: VarzJetStreamStats{API: JetStreamAPIStats{Total: uint64(s.apiTotal)}}}})
	case "/jsz":
		return json.Marshal(s.jsz(query.Get("offset") == "0"))
	case "/raftz":
		return json.Marshal(s.raftz(query.Get("acc")))
	case "/subsz":
		if s.audited && query.Get("acc") == auditAccount {
			return s.auditSubsz()
		}
		return json.Marshal(SubszSnapshot{ServerID: madeServerID(s.name), Now: s.now, Subscriptions: []SubszEntry{}})
	case "diskstats":
		return []byte(madeDiskLine), nil
	}
	return CgroupSnapshot{MemoryCurrent: 1 << 30, MemoryStat: map[string]uint64{"anon": 1 << 29}, IOStat: []IOStatEntry{{Device: "259:0", WBytes: 1 << 20, WIOs: 330}},
		IOPressure: map[string]Pressure{"some": {TotalUS: 2}, "full": {TotalUS: 1}}}.file(asked.Path), nil
}

func (s madeServer) auditSubsz() ([]byte, error) {
	return json.Marshal(SubszSnapshot{ServerID: madeServerID(s.name), Now: s.now, Total: 1, Subscriptions: []SubszEntry{{Account: auditAccount, Subject: ">", CID: madeAuditClient}}})
}

func (s madeServer) jsz(first bool) map[string]any {
	page := map[string]any{"server_id": madeServerID(s.name), "now": s.now, "accounts": 1, "total": 1}
	if !first {
		return page
	}
	var peers []map[string]any
	for _, server := range jobServers {
		if server != s.name {
			peers = append(peers, map[string]any{"name": server, "current": true})
		}
	}
	cluster := map[string]any{"leader": jobServers[0], "replicas": peers}
	var streams []map[string]any
	for _, name := range []string{bus.Stream, "KV_envoy_sessions", "KV_envoy_interests"} {
		streams = append(streams, map[string]any{"name": name, "cluster": cluster})
	}
	var consumers []map[string]any
	for i := range s.groups - len(streams) {
		consumers = append(consumers, map[string]any{"name": madeSession(i), "cluster": cluster})
	}
	streams[0]["consumer_detail"] = consumers
	streams[0]["config"] = JszStreamConfig{Name: bus.Stream, MaxAge: madeStreamAge, Duplicates: madeStreamAge, Metadata: map[string]string{bus.StreamIDMetadataKey: madeStreamID}}
	streams[0]["state"] = JszStreamState{FirstSeq: madeFirstSeq}
	page["account_details"] = []any{map[string]any{"name": AccountENVOY, "id": AccountENVOY, "stream_detail": streams}}
	return page
}

func (s madeServer) raftz(account string) map[string]map[string]any {
	group := map[string]any{"state": "FOLLOWER", "size": len(jobServers)}
	if account == "" {
		return map[string]map[string]any{AccountSYS: {"_meta_": group}}
	}
	groups := map[string]any{}
	for i := range s.groups {
		groups[fmt.Sprintf("group-%d", i)] = group
	}
	return map[string]map[string]any{account: groups}
}

func madeHeapDebug1() []byte {
	var text strings.Builder
	pauses := "[" + strings.TrimSpace(strings.Repeat("0 ", 256)) + "]"
	values := map[string]string{"Sys": "7", "Stack": "1 / 1", "MSpan": "1 / 1", "MCache": "1 / 1", "PauseNs": pauses, "PauseEnd": pauses, "GCCPUFraction": "0", "DebugGC": "false"}
	fmt.Fprintf(&text, "heap profile: 0: 0 [0: 0] @ heap/1048576\n\n%s\n", memStatsHeader)
	for _, name := range memStatsRequired {
		fmt.Fprintf(&text, "# %s = %s\n", name, cmp.Or(values[name], "1"))
	}
	return []byte(text.String())
}

func madeHeapProfile() ([]byte, error) {
	var out bytes.Buffer
	zipped, err := gzip.NewWriterLevel(&out, gzip.NoCompression)
	if err != nil {
		return nil, err
	}
	heap := profile.Profile{SampleType: []*profile.ValueType{{Type: "inuse_space", Unit: "bytes"}}}
	if err := heap.WriteUncompressed(zipped); err != nil {
		return nil, err
	}
	err = zipped.Close()
	return out.Bytes(), err
}

func (m *madeRecord) auditReadiness(server, account string, at time.Time) (AuditReadinessRecord, error) {
	raw, err := madeServer{name: server, now: at}.auditSubsz()
	return AuditReadinessRecord{Server: server, Account: account, Listed: true,
		Read: TimedRead{StartedAt: at, CompletedAt: &at, Object: m.put("audit/"+server+"/subsz-"+account+".json", raw)}}, err
}

func (m *madeRecord) auditPoint(server, name string, at time.Time, total int64) (AuditVarzPoint, error) {
	raw, err := madeServer{name: server, now: at, apiTotal: total}.answer("/varz")
	if err != nil {
		return AuditVarzPoint{}, err
	}
	snap, err := ParseVarz(raw)
	return auditVarzPoint(snap, &TimedRead{StartedAt: at, CompletedAt: &at, Object: m.put("audit/"+server+"/"+name, raw)}), err
}

func (m *madeRecord) auditDrain(server string, from time.Time, total int64) (AuditDrainRecord, error) {
	at := func(s time.Duration) *time.Time { return new(from.Add(s * time.Second)) }
	drain := AuditDrainRecord{Server: server, EqualReads: []AuditVarzPoint{}, SystemVarz: AuditSystemVarz{RequestedAt: *at(11), AnsweredAt: at(12), Now: at(11), APITotal: &total},
		Marker: AuditMarkerRecord{PublishedAt: at(13), ReceivedAt: at(14)}}
	for i := range 2 {
		point, err := m.auditPoint(server, fmt.Sprintf("drain-%d.json", i), *at(time.Duration(10 * i)), total)
		if err != nil {
			return drain, err
		}
		drain.EqualReads = append(drain.EqualReads, point)
	}
	return drain, nil
}

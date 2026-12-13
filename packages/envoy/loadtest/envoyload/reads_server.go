package envoyload

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/pprof/profile"
)

// JetStreamAPIStats is the JetStream API counters of /varz (jetstream.stats.api) and /jsz
// (api). The server leaves inflight out while no API request is in flight: it reads as 0, with
// InflightPresent false.
type JetStreamAPIStats struct {
	Level           int    `json:"level"`
	Total           uint64 `json:"total"`
	Errors          uint64 `json:"errors"`
	Inflight        uint64 `json:"inflight"`
	InflightPresent bool   `json:"-"`
}

// UnmarshalJSON records whether the answer has inflight.
func (s *JetStreamAPIStats) UnmarshalJSON(data []byte) error {
	type fields JetStreamAPIStats
	var answer struct {
		fields
		Inflight *uint64 `json:"inflight"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return err
	}
	*s = JetStreamAPIStats(answer.fields)
	if answer.Inflight != nil {
		s.Inflight, s.InflightPresent = *answer.Inflight, true
	}
	return nil
}

// VarzSnapshot is the part of a /varz answer a read keeps.
type VarzSnapshot struct {
	ServerID       string        `json:"server_id"`
	ServerName     string        `json:"server_name"`
	Version        string        `json:"version"`
	Now            time.Time     `json:"now"`
	Mem            int64         `json:"mem"`
	CPU            float64       `json:"cpu"`
	Connections    int           `json:"connections"`
	InMsgs         int64         `json:"in_msgs"`
	InBytes        int64         `json:"in_bytes"`
	InClientMsgs   int64         `json:"in_client_msgs"`
	InClientBytes  int64         `json:"in_client_bytes"`
	OutMsgs        int64         `json:"out_msgs"`
	OutBytes       int64         `json:"out_bytes"`
	OutClientMsgs  int64         `json:"out_client_msgs"`
	OutClientBytes int64         `json:"out_client_bytes"`
	SlowConsumers  int64         `json:"slow_consumers"`
	JetStream      VarzJetStream `json:"jetstream"`
}

// VarzJetStream is the jetstream object of /varz.
type VarzJetStream struct {
	Stats VarzJetStreamStats `json:"stats"`
}

// VarzJetStreamStats is jetstream.stats of /varz.
type VarzJetStreamStats struct {
	Memory  uint64            `json:"memory"`
	Storage uint64            `json:"storage"`
	API     JetStreamAPIStats `json:"api"`
}

// ParseVarz reads a /varz answer.
func ParseVarz(data []byte) (VarzSnapshot, error) {
	var v VarzSnapshot
	if err := json.Unmarshal(data, &v); err != nil {
		return VarzSnapshot{}, fmt.Errorf("varz: %w", err)
	}
	if err := checkServerAnswer("varz", v.ServerID, v.Now); err != nil {
		return VarzSnapshot{}, err
	}
	return v, nil
}

// JszPage is one /jsz answer with accounts, streams and consumers. Total is the server's count
// of accounts; AccountDetails are the accounts of the page.
type JszPage struct {
	ServerID       string             `json:"server_id"`
	Now            time.Time          `json:"now"`
	Memory         uint64             `json:"memory"`
	Storage        uint64             `json:"storage"`
	Accounts       int                `json:"accounts"`
	HAAssets       int                `json:"ha_assets"`
	API            JetStreamAPIStats  `json:"api"`
	Streams        int                `json:"streams"`
	Consumers      int                `json:"consumers"`
	Messages       uint64             `json:"messages"`
	Bytes          uint64             `json:"bytes"`
	Total          int                `json:"total"`
	AccountDetails []JszAccountDetail `json:"account_details"`
}

// JszAccountDetail is one account of a /jsz page.
type JszAccountDetail struct {
	Name    string            `json:"name"`
	ID      string            `json:"id"`
	Memory  uint64            `json:"memory"`
	Storage uint64            `json:"storage"`
	API     JetStreamAPIStats `json:"api"`
	Streams []JszStreamDetail `json:"stream_detail"`
}

// JszStreamDetail is one stream of a /jsz account.
type JszStreamDetail struct {
	Name      string              `json:"name"`
	Created   time.Time           `json:"created"`
	Cluster   *JszClusterInfo     `json:"cluster"`
	Config    JszStreamConfig     `json:"config"`
	State     JszStreamState      `json:"state"`
	Consumers []JszConsumerDetail `json:"consumer_detail"`
}

// JszStreamConfig is the part of a stream's config a read keeps.
type JszStreamConfig struct {
	Name      string   `json:"name"`
	Subjects  []string `json:"subjects"`
	Retention string   `json:"retention"`
	Storage   string   `json:"storage"`
	Replicas  int      `json:"num_replicas"`
}

// JszStreamState is the part of a stream's state a read keeps.
type JszStreamState struct {
	Messages      uint64 `json:"messages"`
	Bytes         uint64 `json:"bytes"`
	FirstSeq      uint64 `json:"first_seq"`
	LastSeq       uint64 `json:"last_seq"`
	NumSubjects   int    `json:"num_subjects"`
	ConsumerCount int    `json:"consumer_count"`
}

// JszClusterInfo is the raft group of a stream or a consumer. Replicas are the peers other than
// the server that answered.
type JszClusterInfo struct {
	Name      string        `json:"name"`
	RaftGroup string        `json:"raft_group"`
	Leader    string        `json:"leader"`
	Replicas  []JszPeerInfo `json:"replicas"`
}

// JszPeerInfo is one replica of a raft group. Active is the time since the peer was last heard.
type JszPeerInfo struct {
	Name    string        `json:"name"`
	Current bool          `json:"current"`
	Active  time.Duration `json:"active"`
	Lag     uint64        `json:"lag"`
	Peer    string        `json:"peer"`
}

// JszConsumerDetail is one consumer of a /jsz stream.
type JszConsumerDetail struct {
	StreamName     string          `json:"stream_name"`
	Name           string          `json:"name"`
	Created        time.Time       `json:"created"`
	Delivered      JszSequenceInfo `json:"delivered"`
	AckFloor       JszSequenceInfo `json:"ack_floor"`
	NumAckPending  int             `json:"num_ack_pending"`
	NumRedelivered int             `json:"num_redelivered"`
	NumWaiting     int             `json:"num_waiting"`
	NumPending     uint64          `json:"num_pending"`
	Cluster        *JszClusterInfo `json:"cluster"`
}

// JszSequenceInfo is a consumer's delivered or ack floor position.
type JszSequenceInfo struct {
	ConsumerSeq uint64 `json:"consumer_seq"`
	StreamSeq   uint64 `json:"stream_seq"`
}

// ParseJszPage reads one /jsz answer.
func ParseJszPage(data []byte) (JszPage, error) {
	var p JszPage
	if err := json.Unmarshal(data, &p); err != nil {
		return JszPage{}, fmt.Errorf("jsz: %w", err)
	}
	if err := checkServerAnswer("jsz", p.ServerID, p.Now); err != nil {
		return JszPage{}, err
	}
	return p, nil
}

// IsTerminalPage is whether the page ends the account pages: v2.15.3 echoes neither offset nor
// limit, and answers an offset past its last account with a page of no account_details.
func (p JszPage) IsTerminalPage() bool {
	return len(p.AccountDetails) == 0
}

// CollectJszPages reads /jsz pages from offset 0, each next offset past the accounts read so far,
// through the terminal page, which it returns last. fetchPage answers the page at an account
// offset. It refuses a page that takes the accounts read past the page's Total, as a server that
// ignores offset answers.
func CollectJszPages(ctx context.Context, fetchPage func(ctx context.Context, offset int) ([]byte, error)) ([]JszPage, error) {
	var pages []JszPage
	offset := 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data, err := fetchPage(ctx, offset)
		if err != nil {
			return nil, fmt.Errorf("jsz page at offset %d: %w", offset, err)
		}
		page, err := ParseJszPage(data)
		if err != nil {
			return nil, fmt.Errorf("jsz page at offset %d: %w", offset, err)
		}
		pages = append(pages, page)
		if page.IsTerminalPage() {
			return pages, nil
		}
		offset += len(page.AccountDetails)
		if offset > page.Total {
			return nil, fmt.Errorf("jsz page %d: %d accounts read of a total of %d: the server ignores offset", len(pages)-1, offset, page.Total)
		}
	}
}

// RaftzSnapshot is a /raftz answer: its raft groups ordered by account, then group.
type RaftzSnapshot struct {
	Groups []RaftGroup `json:"groups"`
}

// RaftGroup is one raft group of /raftz, as the answering server sees it. Account and Group are
// the keys /raftz files it under (the meta group is SYS's _meta_).
type RaftGroup struct {
	Account       string              `json:"account"`
	Group         string              `json:"group"`
	ID            string              `json:"id"`
	State         string              `json:"state"`
	Size          int                 `json:"size"`
	QuorumNeeded  int                 `json:"quorum_needed"`
	Committed     uint64              `json:"committed"`
	Applied       uint64              `json:"applied"`
	Leader        string              `json:"leader"`
	EverHadLeader bool                `json:"ever_had_leader"`
	Term          uint64              `json:"term"`
	PTerm         uint64              `json:"pterm"`
	PIndex        uint64              `json:"pindex"`
	Peers         map[string]RaftPeer `json:"peers"`
}

// RaftPeer is one peer of a raft group, by its peer id. LastSeen is the server's duration text.
type RaftPeer struct {
	Name     string `json:"name"`
	Known    bool   `json:"known"`
	LastSeen string `json:"last_seen"`
}

// ParseRaftz reads a /raftz answer: groups by name by account.
func ParseRaftz(data []byte) (RaftzSnapshot, error) {
	var byAccount map[string]map[string]RaftGroup
	if err := json.Unmarshal(data, &byAccount); err != nil {
		return RaftzSnapshot{}, fmt.Errorf("raftz: %w", err)
	}
	var s RaftzSnapshot
	for _, account := range slices.Sorted(maps.Keys(byAccount)) {
		groups := byAccount[account]
		for _, name := range slices.Sorted(maps.Keys(groups)) {
			g := groups[name]
			if g.State == "" {
				return RaftzSnapshot{}, fmt.Errorf("raftz %s %s: no state", account, name)
			}
			g.Account, g.Group = account, name
			s.Groups = append(s.Groups, g)
		}
	}
	return s, nil
}

// SubszSnapshot is a /subsz answer with subs=1: Total is the count of matching subscriptions,
// Subscriptions the page of them.
type SubszSnapshot struct {
	ServerID         string       `json:"server_id"`
	Now              time.Time    `json:"now"`
	NumSubscriptions uint32       `json:"num_subscriptions"`
	NumCache         uint32       `json:"num_cache"`
	NumInserts       uint64       `json:"num_inserts"`
	NumRemoves       uint64       `json:"num_removes"`
	NumMatches       uint64       `json:"num_matches"`
	Total            int          `json:"total"`
	Offset           int          `json:"offset"`
	Limit            int          `json:"limit"`
	Subscriptions    []SubszEntry `json:"subscriptions_list"`
}

// SubszEntry is one subscription of /subsz. CID is its client's connection id.
type SubszEntry struct {
	Account    string `json:"account"`
	AccountTag string `json:"account_tag"`
	Subject    string `json:"subject"`
	Queue      string `json:"qgroup"`
	SID        string `json:"sid"`
	Msgs       int64  `json:"msgs"`
	CID        uint64 `json:"cid"`
}

// ParseSubsz reads a /subsz answer.
func ParseSubsz(data []byte) (SubszSnapshot, error) {
	var s SubszSnapshot
	if err := json.Unmarshal(data, &s); err != nil {
		return SubszSnapshot{}, fmt.Errorf("subsz: %w", err)
	}
	if err := checkServerAnswer("subsz", s.ServerID, s.Now); err != nil {
		return SubszSnapshot{}, err
	}
	return s, nil
}

func checkServerAnswer(what, serverID string, now time.Time) error {
	if serverID == "" || now.IsZero() {
		return fmt.Errorf("%s: the answer has no server_id or now", what)
	}
	return nil
}

// MemStats is the '# runtime.MemStats' section that ends a debug=1 heap profile, by the field
// names of results-v1.schema.json's memstats. MaxRSS is nil where the server's Go prints none.
type MemStats struct {
	Alloc         uint64      `json:"alloc"`
	TotalAlloc    uint64      `json:"total_alloc"`
	Sys           uint64      `json:"sys"`
	Lookups       uint64      `json:"lookups"`
	Mallocs       uint64      `json:"mallocs"`
	Frees         uint64      `json:"frees"`
	HeapAlloc     uint64      `json:"heap_alloc"`
	HeapSys       uint64      `json:"heap_sys"`
	HeapIdle      uint64      `json:"heap_idle"`
	HeapInuse     uint64      `json:"heap_inuse"`
	HeapReleased  uint64      `json:"heap_released"`
	HeapObjects   uint64      `json:"heap_objects"`
	StackInuse    uint64      `json:"stack_inuse"`
	StackSys      uint64      `json:"stack_sys"`
	MSpanInuse    uint64      `json:"mspan_inuse"`
	MSpanSys      uint64      `json:"mspan_sys"`
	MCacheInuse   uint64      `json:"mcache_inuse"`
	MCacheSys     uint64      `json:"mcache_sys"`
	BuckHashSys   uint64      `json:"buck_hash_sys"`
	GCSys         uint64      `json:"gc_sys"`
	OtherSys      uint64      `json:"other_sys"`
	NextGC        uint64      `json:"next_gc"`
	LastGC        uint64      `json:"last_gc"`
	PauseNs       [256]uint64 `json:"pause_ns"`
	PauseEnd      [256]uint64 `json:"pause_end"`
	NumGC         uint32      `json:"num_gc"`
	NumForcedGC   uint32      `json:"num_forced_gc"`
	GCCPUFraction float64     `json:"gc_cpu_fraction"`
	DebugGC       bool        `json:"debug_gc"`
	MaxRSS        *uint64     `json:"max_rss,omitempty"`
}

// memStatsHeader opens the MemStats section of a debug=1 heap profile.
const memStatsHeader = "# runtime.MemStats"

// memStatsRequired is every name of the MemStats section but MaxRSS, in the order Go prints them.
var memStatsRequired = []string{
	"Alloc", "TotalAlloc", "Sys", "Lookups", "Mallocs", "Frees", "HeapAlloc", "HeapSys", "HeapIdle",
	"HeapInuse", "HeapReleased", "HeapObjects", "Stack", "MSpan", "MCache", "BuckHashSys", "GCSys",
	"OtherSys", "NextGC", "LastGC", "PauseNs", "PauseEnd", "NumGC", "NumForcedGC", "GCCPUFraction",
	"DebugGC",
}

// ParseHeapDebug1MemStats reads the '# runtime.MemStats' section of a debug=1 heap profile: one
// '# <name> = <value>' per line, with Stack, MSpan and MCache as '<in use> / <sys>'. It refuses a
// profile without the section or with a name missing from it.
func ParseHeapDebug1MemStats(data []byte) (MemStats, error) {
	var m MemStats
	counts := map[string]*uint64{
		"Alloc":        &m.Alloc,
		"TotalAlloc":   &m.TotalAlloc,
		"Sys":          &m.Sys,
		"Lookups":      &m.Lookups,
		"Mallocs":      &m.Mallocs,
		"Frees":        &m.Frees,
		"HeapAlloc":    &m.HeapAlloc,
		"HeapSys":      &m.HeapSys,
		"HeapIdle":     &m.HeapIdle,
		"HeapInuse":    &m.HeapInuse,
		"HeapReleased": &m.HeapReleased,
		"HeapObjects":  &m.HeapObjects,
		"BuckHashSys":  &m.BuckHashSys,
		"GCSys":        &m.GCSys,
		"OtherSys":     &m.OtherSys,
		"NextGC":       &m.NextGC,
		"LastGC":       &m.LastGC,
	}
	inuseSys := map[string][2]*uint64{
		"Stack":  {&m.StackInuse, &m.StackSys},
		"MSpan":  {&m.MSpanInuse, &m.MSpanSys},
		"MCache": {&m.MCacheInuse, &m.MCacheSys},
	}
	pauses := map[string]*[256]uint64{"PauseNs": &m.PauseNs, "PauseEnd": &m.PauseEnd}
	gcCounts := map[string]*uint32{"NumGC": &m.NumGC, "NumForcedGC": &m.NumForcedGC}
	seen := map[string]bool{}
	inSection := false
	for line := range strings.Lines(string(data)) {
		line = strings.TrimRight(line, "\r\n")
		if !inSection {
			inSection = line == memStatsHeader
			continue
		}
		rest, ok := strings.CutPrefix(line, "# ")
		if !ok {
			break
		}
		key, value, ok := strings.Cut(rest, " = ")
		if !ok {
			return MemStats{}, fmt.Errorf("memstats: line %q is not '# <name> = <value>'", line)
		}
		if seen[key] {
			return MemStats{}, fmt.Errorf("memstats: %s twice", key)
		}
		seen[key] = true
		var err error
		switch {
		case counts[key] != nil:
			*counts[key], err = strconv.ParseUint(value, 10, 64)
		case inuseSys[key][0] != nil:
			err = parseInuseSys(value, inuseSys[key])
		case pauses[key] != nil:
			err = parsePauses(value, pauses[key])
		case gcCounts[key] != nil:
			var n uint64
			n, err = strconv.ParseUint(value, 10, 32)
			*gcCounts[key] = uint32(n)
		case key == "GCCPUFraction":
			m.GCCPUFraction, err = strconv.ParseFloat(value, 64)
		case key == "DebugGC":
			m.DebugGC, err = strconv.ParseBool(value)
		case key == "MaxRSS":
			var n uint64
			n, err = strconv.ParseUint(value, 10, 64)
			m.MaxRSS = &n
		}
		if err != nil {
			return MemStats{}, fmt.Errorf("memstats %s: %w", key, err)
		}
	}
	if !inSection {
		return MemStats{}, fmt.Errorf("memstats: no %q section", memStatsHeader)
	}
	var missing []string
	for _, key := range memStatsRequired {
		if !seen[key] {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		return MemStats{}, fmt.Errorf("memstats: the section has no %s", strings.Join(missing, ", "))
	}
	return m, nil
}

func parseInuseSys(value string, dst [2]*uint64) error {
	inuse, sys, ok := strings.Cut(value, " / ")
	if !ok {
		return fmt.Errorf("%q is not '<in use> / <sys>'", value)
	}
	var err error
	if *dst[0], err = strconv.ParseUint(inuse, 10, 64); err != nil {
		return err
	}
	*dst[1], err = strconv.ParseUint(sys, 10, 64)
	return err
}

func parsePauses(value string, dst *[256]uint64) error {
	list, ok := strings.CutPrefix(value, "[")
	if ok {
		list, ok = strings.CutSuffix(list, "]")
	}
	if !ok {
		return errors.New("the value is not a [...] list")
	}
	fields := strings.Fields(list)
	if len(fields) != len(dst) {
		return fmt.Errorf("%d values, want %d", len(fields), len(dst))
	}
	for i, f := range fields {
		n, err := strconv.ParseUint(f, 10, 64)
		if err != nil {
			return err
		}
		dst[i] = n
	}
	return nil
}

// VerifySysSum checks that Sys is the sum of the system bytes of each part of the runtime.
func (m MemStats) VerifySysSum() error {
	sum := m.HeapSys + m.StackSys + m.MSpanSys + m.MCacheSys + m.BuckHashSys + m.GCSys + m.OtherSys
	if sum != m.Sys {
		return fmt.Errorf("memstats: Sys is %d, but HeapSys + StackSys + MSpanSys + MCacheSys + BuckHashSys + GCSys + OtherSys is %d", m.Sys, sum)
	}
	return nil
}

// ParseHeapProfile reads a /debug/pprof/heap answer: a gzip-compressed profile protocol buffer
// with an inuse_space sample type. It refuses the text a debug=1 read answers.
func ParseHeapProfile(data []byte) (*profile.Profile, error) {
	gz, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("heap profile: %w", err)
	}
	raw, err := io.ReadAll(gz)
	if err != nil {
		return nil, fmt.Errorf("heap profile: %w", err)
	}
	p, err := profile.ParseUncompressed(raw)
	if err != nil {
		return nil, fmt.Errorf("heap profile: %w", err)
	}
	if err := p.CheckValid(); err != nil {
		return nil, fmt.Errorf("heap profile: %w", err)
	}
	for _, st := range p.SampleType {
		if st.Type == "inuse_space" {
			return p, nil
		}
	}
	return nil, errors.New("heap profile: no inuse_space sample type")
}

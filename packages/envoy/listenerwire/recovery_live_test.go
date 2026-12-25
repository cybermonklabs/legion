//go:build natslive

package listenerwire_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestRecoveryChainMapsEveryRestoreBoundary(t *testing.T) {
	t.Parallel()
	chain, err := listenerwire.NewRecoveryChain("ENVOY_NOTIFICATIONS", "current",
		listenerwire.RecoveryLink{RecoveryID: "first", From: "original", To: "middle", RestoredThrough: 80},
		listenerwire.RecoveryLink{RecoveryID: "second", From: "middle", To: "current", RestoredThrough: 50},
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		identity  string
		seq, want uint64
		ok        bool
	}{
		{"original", 0, 0, true}, {"original", 49, 49, true}, {"original", 50, 50, true},
		{"original", 51, 50, true}, {"original", 79, 50, true}, {"original", 80, 50, true}, {"original", 81, 50, true},
		{"middle", 49, 49, true}, {"middle", 50, 50, true}, {"middle", 51, 50, true},
		{"current", 81, 81, true}, {"unrelated", 1, 0, false},
	} {
		got, ok := chain.Map(row.identity, row.seq)
		if got != row.want || ok != row.ok {
			t.Errorf("Map(%q, %d) = %d, %t; want %d, %t", row.identity, row.seq, got, ok, row.want, row.ok)
		}
	}
	link, ok := chain.LinkTo("middle")
	if !ok || link.From != "original" || link.RestoredThrough != 80 {
		t.Errorf("LinkTo(middle) = %+v, %t", link, ok)
	}
	if link, ok := chain.Restore(); !ok || link.To != "current" || link.From != "middle" || link.RestoredThrough != 50 {
		t.Errorf("Restore() = %+v, %t", link, ok)
	}
	if _, ok := chain.LinkTo("unrelated"); ok {
		t.Error("an unrelated identity has a restore")
	}
}

func TestRecoveryChainRejectsSelfLinksAndDuplicateDestinations(t *testing.T) {
	t.Parallel()
	link := listenerwire.RecoveryLink{RecoveryID: "restore", From: "old", To: "new", RestoredThrough: 40}
	self := link
	self.From = self.To
	for name, links := range map[string][]listenerwire.RecoveryLink{
		"self link": {self}, "duplicate destination": {link, link},
	} {
		if _, err := listenerwire.NewRecoveryChain("ENVOY_NOTIFICATIONS", "new", links...); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	for _, identity := range []string{"", "bad identity"} {
		if _, err := listenerwire.NewRecoveryChain("ENVOY_NOTIFICATIONS", identity, link); err == nil {
			t.Errorf("links without a valid current identity %q accepted", identity)
		}
	}
}

func TestRecoveryChainReadsSharedMetadataVectors(t *testing.T) {
	t.Parallel()
	type row struct {
		Name     string                     `json:"name"`
		Stream   string                     `json:"stream"`
		Identity string                     `json:"identity"`
		Metadata map[string]string          `json:"metadata"`
		Restore  *listenerwire.RecoveryLink `json:"restore"`
		Maps     []struct {
			Identity string `json:"identity"`
			Seq      uint64 `json:"seq"`
			Want     uint64 `json:"want"`
			OK       bool   `json:"ok"`
		} `json:"maps"`
		FirstStored []struct {
			Identity string `json:"identity"`
			Seq      uint64 `json:"seq"`
			Want     string `json:"want"`
		} `json:"first_stored"`
		Paths []struct {
			From string   `json:"from"`
			IDs  []string `json:"ids"`
			OK   bool     `json:"ok"`
		} `json:"paths"`
		Links []listenerwire.RecoveryLink `json:"links"`
	}
	valid, refused := readCatchupRows[row](t, "RecoveryChain")
	for _, r := range valid {
		t.Run(r.Name, func(t *testing.T) {
			chain, err := listenerwire.DecodeRecoveryChain(r.Stream, r.Identity, r.Metadata)
			if err != nil {
				t.Fatal(err)
			}
			if chain.Stream != r.Stream || chain.Identity != r.Identity {
				t.Fatalf("chain identity = %q/%q", chain.Stream, chain.Identity)
			}
			link, ok := chain.Restore()
			if r.Restore == nil {
				if ok {
					t.Errorf("unexpected restore %+v", link)
				}
			} else if !ok || link != *r.Restore {
				t.Errorf("Restore() = %+v, %t; want %+v", link, ok, *r.Restore)
			}
			for _, m := range r.Maps {
				got, ok := chain.Map(m.Identity, m.Seq)
				if got != m.Want || ok != m.OK {
					t.Errorf("Map(%q, %d) = %d, %t; want %d, %t", m.Identity, m.Seq, got, ok, m.Want, m.OK)
				}
			}
			for _, f := range r.FirstStored {
				if got := chain.FirstStored(f.Identity, f.Seq); got != f.Want {
					t.Errorf("FirstStored(%q, %d) = %q; want %q", f.Identity, f.Seq, got, f.Want)
				}
			}
			for _, p := range r.Paths {
				path, ok := chain.Path(p.From)
				ids := make([]string, len(path))
				for i, link := range path {
					ids[i] = link.RecoveryID
				}
				if ok != p.OK || !slices.Equal(ids, p.IDs) {
					t.Errorf("Path(%q) = %v, %t; want %v, %t", p.From, ids, ok, p.IDs, p.OK)
				}
				if len(path) > 0 {
					link := path[0]
					path[0].From = "changed"
					if got, _ := chain.LinkTo(link.To); got != link {
						t.Errorf("a caller changed the chain through Path: %+v", got)
					}
				}
			}
			if r.Links != nil {
				links := chain.Links()
				if !slices.Equal(links, r.Links) {
					t.Errorf("Links() = %+v; want %+v", links, r.Links)
				}
				if len(links) > 0 {
					link := links[0]
					links[0].From = "changed"
					if got, _ := chain.LinkTo(link.To); got != link {
						t.Errorf("a caller changed the chain through Links: %+v", got)
					}
				}
			}
		})
	}
	for _, r := range refused {
		if chain, err := listenerwire.DecodeRecoveryChain(r.Stream, r.Identity, r.Metadata); err == nil {
			t.Errorf("refused %q accepted as %+v", r.Name, chain)
		}
	}
}

// longestBucketRecord is record's restore of the context bucket with each field after
// restored_through at its longest: chain_cut is false, the longer boolean.
func longestBucketRecord(record listenerwire.CatchupRecoveryRecord, sync bool) listenerwire.CatchupBucketRecoveryRecord {
	return listenerwire.CatchupBucketRecoveryRecord{
		RecoveryID: record.RecoveryID, PreviousStreamID: record.PreviousStreamID,
		StreamID: record.StreamID, RestoredThrough: record.RestoredThrough,
		Epoch: native.JSONSequenceMax, SyncCompleted: sync,
		ReplacedStreamID: strings.Repeat("r", native.StreamIDMaxBytes),
		LandedThrough:    new(uint64(native.JSONSequenceMax)),
		StartedAt:        time.Date(2999, 12, 31, 23, 59, 59, 999999999, time.UTC),
		ChainCut:         new(bool),
	}
}

func TestRecoveryRecordEncodedMaximaAndBoundaries(t *testing.T) {
	t.Parallel()
	for _, id := range []string{strings.Repeat(`"`, listenerwire.CatchupRecoveryIDMaxBytes), strings.Repeat(`\`, listenerwire.CatchupRecoveryIDMaxBytes), strings.Repeat("é", listenerwire.CatchupRecoveryIDMaxBytes/2), strings.Repeat("😀", listenerwire.CatchupRecoveryIDMaxBytes/4)} {
		record := listenerwire.CatchupRecoveryRecord{RecoveryID: id, PreviousStreamID: strings.Repeat("a", native.StreamIDMaxBytes), StreamID: strings.Repeat("b", native.StreamIDMaxBytes), RestoredThrough: native.JSONSequenceMax}
		raw, err := listenerwire.EncodeCatchup(record)
		if err != nil {
			t.Fatal(err)
		}
		want := listenerwire.CatchupRecoveryRecordMaxBytes
		if id[0] != '"' && id[0] != '\\' {
			want -= listenerwire.CatchupRecoveryIDMaxBytes
		}
		if len(raw) != want {
			t.Errorf("recovery encoding = %d bytes; want %d", len(raw), want)
		}
		if _, err := listenerwire.DecodeCatchup[listenerwire.CatchupRecoveryRecord](raw); err != nil {
			t.Fatal(err)
		}
		if want == listenerwire.CatchupRecoveryRecordMaxBytes {
			t.Logf("ordinary encoded maximum: %d bytes", len(raw))
		}
		for _, sync := range []bool{false, true} {
			raw, err := listenerwire.EncodeCatchup(longestBucketRecord(record, sync))
			if err != nil {
				t.Fatal(err)
			}
			bucketWant := want + listenerwire.CatchupBucketRecoveryRecordMaxBytes - listenerwire.CatchupRecoveryRecordMaxBytes
			if sync {
				bucketWant--
			}
			if len(raw) != bucketWant {
				t.Errorf("bucket encoding = %d bytes; want %d", len(raw), bucketWant)
			}
			if want == listenerwire.CatchupRecoveryRecordMaxBytes {
				t.Logf("bucket encoded maximum (sync_completed=%t): %d bytes", sync, len(raw))
			}
		}
		record.RecoveryID += "x"
		if _, err := listenerwire.EncodeCatchup(record); err == nil {
			t.Error("recovery id one UTF-8 byte past its bound encoded")
		}
	}
}

func TestRecoverySharedUnicodeAndEscapingBoundaries(t *testing.T) {
	t.Parallel()
	type row struct {
		Name         string `json:"name"`
		Unit         string `json:"unit"`
		Repeat       int    `json:"repeat"`
		Valid        bool   `json:"valid"`
		EncodedBytes int    `json:"encoded_bytes"`
	}
	valid, refused := readCatchupRows[row](t, "RecoveryBoundaries")
	for _, r := range append(valid, refused...) {
		record := listenerwire.CatchupRecoveryRecord{
			RecoveryID:       strings.Repeat(r.Unit, r.Repeat),
			PreviousStreamID: strings.Repeat("a", native.StreamIDMaxBytes),
			StreamID:         strings.Repeat("b", native.StreamIDMaxBytes),
			RestoredThrough:  native.JSONSequenceMax,
		}
		raw, err := listenerwire.EncodeCatchup(record)
		if !r.Valid {
			if err == nil {
				t.Errorf("refused %q encoded as %s", r.Name, raw)
			}
			continue
		}
		if err != nil || len(raw) != r.EncodedBytes {
			t.Fatalf("%s encoded %d bytes, %v; want %d", r.Name, len(raw), err, r.EncodedBytes)
		}
		if decoded, err := listenerwire.DecodeCatchup[listenerwire.CatchupRecoveryRecord](raw); err != nil || decoded != record {
			t.Errorf("%s decoded as %+v, %v; want %+v", r.Name, decoded, err, record)
		}
		for _, sync := range []bool{false, true} {
			encoded, err := listenerwire.EncodeCatchup(longestBucketRecord(record, sync))
			want := r.EncodedBytes + listenerwire.CatchupBucketRecoveryRecordMaxBytes - listenerwire.CatchupRecoveryRecordMaxBytes
			if sync {
				want--
			}
			if err != nil || len(encoded) != want {
				t.Errorf("%s bucket (sync=%t) encoded %d bytes, %v; want %d", r.Name, sync, len(encoded), err, want)
			}
		}
	}
}

func TestRecoveryChainValidatesDirectLinksAndOwnsItsIndex(t *testing.T) {
	// Not parallel: AllocsPerRun changes GOMAXPROCS and refuses a parallel test.
	base := listenerwire.RecoveryLink{RecoveryID: "restore", From: "old", To: "new", RestoredThrough: 40}
	for name, change := range map[string]func(*listenerwire.RecoveryLink){
		"empty recovery id":            func(l *listenerwire.RecoveryLink) { l.RecoveryID = "" },
		"recovery id past UTF-8 bound": func(l *listenerwire.RecoveryLink) { l.RecoveryID = strings.Repeat("é", 129) },
		"malformed UTF-8":              func(l *listenerwire.RecoveryLink) { l.RecoveryID = string([]byte{0xff}) },
		"non-graphic recovery id":      func(l *listenerwire.RecoveryLink) { l.RecoveryID = "word\u200b" },
		"no destination":               func(l *listenerwire.RecoveryLink) { l.To = "" },
		"long destination":             func(l *listenerwire.RecoveryLink) { l.To = strings.Repeat("n", native.StreamIDMaxBytes+1) },
		"bad previous identity":        func(l *listenerwire.RecoveryLink) { l.From = "bad identity" },
		"sequence past native bound":   func(l *listenerwire.RecoveryLink) { l.RestoredThrough = native.JSONSequenceMax + 1 },
		"epoch on ordinary stream":     func(l *listenerwire.RecoveryLink) { l.Epoch = 1 },
		"sync on ordinary stream":      func(l *listenerwire.RecoveryLink) { l.SyncCompleted = true },
		"replaced on ordinary stream":  func(l *listenerwire.RecoveryLink) { l.ReplacedStreamID = "live" },
		"landed on ordinary stream":    func(l *listenerwire.RecoveryLink) { l.LandedThrough = 1 },
		"started on ordinary stream":   func(l *listenerwire.RecoveryLink) { l.StartedAt = time.Unix(1, 0) },
		"cut on ordinary stream":       func(l *listenerwire.RecoveryLink) { l.ChainCut = true },
	} {
		link := base
		change(&link)
		if _, err := listenerwire.NewRecoveryChain("ENVOY_NOTIFICATIONS", "new", link); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	for _, epoch := range []uint64{0, native.JSONSequenceMax + 1} {
		link := base
		link.Epoch = epoch
		if _, err := listenerwire.NewRecoveryChain("KV_"+native.ContextRecordsBucket, "new", link); err == nil {
			t.Errorf("bucket epoch %d accepted", epoch)
		}
	}
	for name, change := range map[string]func(*listenerwire.RecoveryLink){
		"bad replaced identity":             func(l *listenerwire.RecoveryLink) { l.ReplacedStreamID = "bad identity" },
		"landed revision past native bound": func(l *listenerwire.RecoveryLink) { l.LandedThrough = native.JSONSequenceMax + 1 },
	} {
		link := base
		link.Epoch = 2
		change(&link)
		if _, err := listenerwire.NewRecoveryChain("KV_"+native.ContextRecordsBucket, "new", link); err == nil {
			t.Errorf("bucket link with %s accepted", name)
		}
	}
	links := []listenerwire.RecoveryLink{base}
	chain, err := listenerwire.NewRecoveryChain("ENVOY_NOTIFICATIONS", "new", links...)
	if err != nil {
		t.Fatal(err)
	}
	links[0].RestoredThrough = 99
	if got, ok := chain.Map("old", 41); !ok || got != 40 {
		t.Errorf("caller changed chain: %d, %t", got, ok)
	}
	if allocations := testing.AllocsPerRun(100, func() {
		chain.Map("old", 41)
		chain.FirstStored("new", 39)
		chain.LinkTo("new")
		chain.Restore()
	}); allocations != 0 {
		t.Errorf("chain walks allocate %g times", allocations)
	}
}

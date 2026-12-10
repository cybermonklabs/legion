package cijobs

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDistributionPartsPreserveEveryWeightedBin(t *testing.T) {
	t.Parallel()
	bins := make([]WeightedSizeBin, 5000)
	for i := range bins {
		bins[i] = WeightedSizeBin{SizeBytes: i + 1, Messages: float64(i%7+1) / 3}
	}
	d, err := distributionFromBins(bins)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err = writeDistribution(dir, "controlled-raw", &d, 4096); err != nil {
		t.Fatal(err)
	}
	if len(d.Parts) < 2 {
		t.Fatal("controlled scale did not cross a part boundary")
	}
	var got []WeightedSizeBin
	if err = WalkStoredSizeDistribution(dir, d, func(b WeightedSizeBin) error { got = append(got, b); return nil }); err != nil || !reflect.DeepEqual(got, bins) {
		t.Fatalf("lost bins: %v", err)
	}
	before := append([]DataPart(nil), d.Parts...)
	calibration, err := distributionFromBins([]WeightedSizeBin{{SizeBytes: 7, Messages: 9}})
	if err != nil {
		t.Fatal(err)
	}
	if err = writeDistribution(dir, "controlled-calibration", &calibration, 4096); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, d.Parts) {
		t.Fatal("calibration rewrote raw references")
	}
	if err = WalkStoredSizeDistribution(dir, d, nil); err != nil {
		t.Fatal(err)
	}
	for _, control := range []string{"missing late part", "bad hash", "duplicate boundary", "out of order boundary", "wrong mass"} {
		t.Run(control, func(t *testing.T) {
			copy := copyDir(t, dir)
			changed := d
			changed.Parts = append([]DataPart(nil), d.Parts...)
			switch control {
			case "missing late part":
				if err := os.Remove(filepath.Join(copy, changed.Parts[len(changed.Parts)-1].Path)); err != nil {
					t.Fatal(err)
				}
			case "bad hash":
				changed.Parts[len(changed.Parts)-1].SHA256 = fmt.Sprintf("%064d", 0)
			case "wrong mass":
				changed.Messages += 1
			default:
				var first []WeightedSizeBin
				if err := walkDataParts(copy, changed.Parts[:1], func(raw json.RawMessage) error {
					var b WeightedSizeBin
					if err := json.Unmarshal(raw, &b); err != nil {
						return err
					}
					first = append(first, b)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				var second []WeightedSizeBin
				if err := walkDataParts(copy, changed.Parts[1:2], func(raw json.RawMessage) error {
					var b WeightedSizeBin
					if err := json.Unmarshal(raw, &b); err != nil {
						return err
					}
					second = append(second, b)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				second[0].SizeBytes = first[len(first)-1].SizeBytes
				if control == "out of order boundary" {
					second[0].SizeBytes--
				}
				path := filepath.Join(copy, changed.Parts[1].Path)
				f, err := os.Create(path)
				if err != nil {
					t.Fatal(err)
				}
				g := gzip.NewWriter(f)
				for _, b := range second {
					if err := json.NewEncoder(g).Encode(b); err != nil {
						t.Fatal(err)
					}
				}
				if err := g.Close(); err != nil {
					t.Fatal(err)
				}
				if err := f.Close(); err != nil {
					t.Fatal(err)
				}
				n, sum, err := partDigest(path)
				if err != nil {
					t.Fatal(err)
				}
				changed.Parts[1].Bytes, changed.Parts[1].SHA256 = n, sum
			}
			if err := WalkStoredSizeDistribution(copy, changed, nil); err == nil {
				t.Fatal("corrupt distribution passed")
			}
		})
	}
}

func TestInputEvidenceKeepsOneSourceIdentityAtControlledScale(t *testing.T) {
	t.Parallel()
	const records = 200000
	const logicalUses = 16
	sources := make([]InputSource, records)
	hash := fmt.Sprintf("%064x", 1)
	for i := range sources {
		sources[i] = InputSource{Part: "controlled-source.tar.gz", SHA256: hash, Seq: uint64(i + 1), Record: fmt.Sprintf("record:%d", i+1)}
	}
	var table sourceTable
	replay := replayUses{}
	for i := range logicalUses {
		replay.add(&table, fmt.Sprint("controlled-", i), "controlled record use", Model, "Derived scale fixture, including a used zero population.", true, false, false, sources)
	}
	ids, err := newOpaqueIDs(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s := &Summary{ids: ids, Inventory: Inventory{Axes: map[string]Axis{}, StoredSizeDistributions: map[string]StoredSizeDistribution{}}}
	for i := range 100 {
		s.Inventory.Axes[fmt.Sprint(i)] = Axis{UsedInputs: mergeUsedInputs(replay.public(&s.edges, ids, "owner-a/repo-0001"))}
	}
	s.edges.publishTable(ids, "owner-a/repo-0001", &table)
	if len(ids.names) != logicalUses+1 {
		t.Fatalf("the private map repeats per-record names: %d entries", len(ids.names))
	}
	replay = nil
	s.normalizeInputEvidence()
	if s.edges.rowCount() != records || len(s.Inventory.Evidence.UsedInputs) != logicalUses {
		t.Fatalf("canonical identities=%d uses=%d", s.edges.rowCount(), len(s.Inventory.Evidence.UsedInputs))
	}
	for _, a := range s.Inventory.Axes {
		for _, u := range a.UsedInputs {
			if u.Purpose != "" || u.Mark != "" {
				t.Fatal("metric repeats an authoritative definition")
			}
		}
	}
	dir := t.TempDir()
	if err := s.writeInputEvidence(dir, DefaultPartBytes); err != nil {
		t.Fatal(err)
	}
	if len(s.Inventory.Evidence.InputSources) < 2 {
		t.Fatal("controlled source evidence did not cross the production part threshold")
	}
	largest := int64(0)
	rows := 0
	for _, p := range s.Inventory.Evidence.InputSources {
		largest = max(largest, p.Bytes)
		rows += p.Rows
		if p.Bytes > MaxPartBytes {
			t.Fatal("part exceeds the hard artifact limit")
		}
	}
	count := 0
	if err := WalkInputEvidence(dir, s.Inventory, func(row InputEvidenceRow) error {
		count++
		if len(row.Inputs) != logicalUses {
			t.Fatal("logical dependencies were dropped")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if count != records || rows != records {
		t.Fatal("source identities were lost or repeated")
	}
	last := s.Inventory.Evidence.InputSources[len(s.Inventory.Evidence.InputSources)-1]
	if err := os.Remove(filepath.Join(dir, last.Path)); err != nil {
		t.Fatal(err)
	}
	if err := WalkInputEvidence(dir, s.Inventory, nil); err == nil {
		t.Fatal("missing late source-evidence part passed")
	}
	t.Logf("CONTROLLED_SCALE records=%d logical_uses=%d metric_references=%d source_rows=%d parts=%d largest_output_part_bytes=%d hard_limit_bytes=%d", records, logicalUses, 100*logicalUses, count, len(s.Inventory.Evidence.InputSources), largest, MaxPartBytes)
}

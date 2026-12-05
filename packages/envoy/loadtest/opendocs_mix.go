package main

import (
	"cmp"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"slices"
)

// openDocsDefaultMixName is the committed reading the drive holds when -mix is empty: production's
// peak of open documents of 2026-11-30, which open-docs-day wrote. The binary carries it, so the
// drive holds it from any working directory.
const openDocsDefaultMixName = "open-docs-2026-11-30.json"

//go:embed open-docs-2026-11-30.json
var openDocsDefaultMix []byte

const (
	openDocsMixSourceLog             = "Dispatch's access log in Cloud Logging: the `_Default` bucket (30 days), or the deployment's 90-day request-log view"
	openDocsMixSourceViewAfter30Days = "For a day older than 30 days, pass -view projects/<project>/locations/global/buckets/<bucket>/views/<view>."
	openDocsMixSourceSizes           = "Dispatch API GET /api/v1/artifacts/{id}: the size of the newest version with created_at <= peak.at (model.VersionSize)."
	openDocsMixRule                  = "A document is open while at least one document socket (GET /ws/doc/{room}, status=101) to it is open (open = time - elapsed_ms <= t < time), counted once across processes; readings every 15 s from day.from; peak is the highest reading (first on a tie)."
)

// openDocsMix is the reading file (e.g. open-docs-2026-11-30.json) written by
// open-docs-day -mix-out and read by open-docs.
type openDocsMix struct {
	Day       openDocsSeriesWindow `json:"day"`
	Rule      string               `json:"rule"`
	Source    openDocsMixSource    `json:"source"`
	ReadingsS int                  `json:"readings_s"`
	Peak      openDocsMixPeak      `json:"peak"`
	Rows      []openDocsMixRow     `json:"rows"`
	Bands     []openDocsMixBand    `json:"bands"`
	Reading   string               `json:"reading"`
}

// openDocsMixSource describes the production log, filter and size rule with no project,
// bucket or view names.
type openDocsMixSource struct {
	Log             string `json:"log"`
	Query           string `json:"query"`
	ViewAfter30Days string `json:"view_after_30_days"`
	Sizes           string `json:"sizes"`
}

// openDocsMixPeak holds the peak count, instant and socket count of the reading.
type openDocsMixPeak struct {
	Documents int    `json:"documents"`
	At        string `json:"at"`
	Sockets   int    `json:"sockets"`
}

// openDocsMixRow is one document open at the peak: its stored markdown bytes and socket count.
type openDocsMixRow struct {
	Bytes   int64 `json:"bytes"`
	Sockets int   `json:"sockets"`
}

// openDocsMixBand is one size or socket band of the reading's distribution tables.
// Sockets is present only for size bands.
type openDocsMixBand struct {
	By        string  `json:"by"`
	Label     string  `json:"label"`
	Min       int64   `json:"min"`
	Max       *int64  `json:"max"`
	Documents int     `json:"documents"`
	Share     float64 `json:"share"`
	Sockets   *int    `json:"sockets,omitempty"`
}

// openDocsBuildMix builds the reading file from the day window, filter text, peak reading,
// rows (unsorted or sorted) and reading link.
func openDocsBuildMix(
	day openDocsSeriesWindow,
	query string,
	readingsS int,
	peakAt string,
	rows []openDocsMixRow,
	readingLink string,
) openDocsMix {
	sorted := slices.Clone(rows)
	slices.SortFunc(sorted, func(a, b openDocsMixRow) int {
		return cmp.Or(cmp.Compare(b.Bytes, a.Bytes), cmp.Compare(b.Sockets, a.Sockets))
	})

	totalSockets := 0
	for _, r := range sorted {
		totalSockets += r.Sockets
	}

	return openDocsMix{
		Day:  day,
		Rule: openDocsMixRule,
		Source: openDocsMixSource{
			Log:             openDocsMixSourceLog,
			Query:           query,
			ViewAfter30Days: openDocsMixSourceViewAfter30Days,
			Sizes:           openDocsMixSourceSizes,
		},
		ReadingsS: readingsS,
		Peak: openDocsMixPeak{
			Documents: len(sorted),
			At:        peakAt,
			Sockets:   totalSockets,
		},
		Rows:    sorted,
		Bands:   openDocsBuildMixBands(sorted),
		Reading: readingLink,
	}
}

func openDocsBuildMixBands(rows []openDocsMixRow) []openDocsMixBand {
	const kib = int64(1024)
	type bandSpec struct {
		label string
		min   int64
		max   *int64
	}
	sizeSpecs := []bandSpec{
		{label: "under 4 KiB", min: 0, max: new(4 * kib)},
		{label: "4 KiB to 16 KiB", min: 4 * kib, max: new(16 * kib)},
		{label: "16 KiB to 64 KiB", min: 16 * kib, max: new(64 * kib)},
		{label: "64 KiB to 256 KiB", min: 64 * kib, max: new(256 * kib)},
		{label: "256 KiB or more", min: 256 * kib, max: nil},
	}
	sizeDocs := make([]int, len(sizeSpecs))
	sizeSocks := make([]int, len(sizeSpecs))
	for _, r := range rows {
		for i, sp := range sizeSpecs {
			if r.Bytes >= sp.min && (sp.max == nil || r.Bytes < *sp.max) {
				sizeDocs[i]++
				sizeSocks[i] += r.Sockets
				break
			}
		}
	}
	sizeShares := openDocsLargestRemainderShares(sizeDocs)

	sockSpecs := []bandSpec{
		{label: "1 socket", min: 1, max: new(int64(1))},
		{label: "2 sockets", min: 2, max: new(int64(2))},
		{label: "3 sockets", min: 3, max: new(int64(3))},
		{label: "4 to 6 sockets", min: 4, max: new(int64(6))},
		{label: "7 or more sockets", min: 7, max: nil},
	}
	sockDocs := make([]int, len(sockSpecs))
	for _, r := range rows {
		s := int64(r.Sockets)
		for i, sp := range sockSpecs {
			if s >= sp.min && (sp.max == nil || s <= *sp.max) {
				sockDocs[i]++
				break
			}
		}
	}
	sockShares := openDocsLargestRemainderShares(sockDocs)

	bands := make([]openDocsMixBand, 0, len(sizeSpecs)+len(sockSpecs))
	for i, sp := range sizeSpecs {
		bands = append(bands, openDocsMixBand{
			By:        "size",
			Label:     sp.label,
			Min:       sp.min,
			Max:       sp.max,
			Documents: sizeDocs[i],
			Share:     sizeShares[i],
			Sockets:   new(sizeSocks[i]),
		})
	}
	for i, sp := range sockSpecs {
		bands = append(bands, openDocsMixBand{
			By:        "sockets",
			Label:     sp.label,
			Min:       sp.min,
			Max:       sp.max,
			Documents: sockDocs[i],
			Share:     sockShares[i],
		})
	}
	return bands
}

// openDocsLargestRemainderShares converts counts to percentages rounded to one decimal place
// by the largest-remainder method so that non-empty totals sum to exactly 100.0.
func openDocsLargestRemainderShares(counts []int) []float64 {
	total := 0
	for _, c := range counts {
		total += c
	}
	shares := make([]float64, len(counts))
	if total == 0 {
		return shares
	}
	type item struct {
		idx    int
		tenths int
		rem    int
	}
	items := make([]item, len(counts))
	sumTenths := 0
	for i, c := range counts {
		num := c * 1000
		q := num / total
		r := num % total
		items[i] = item{idx: i, tenths: q, rem: r}
		sumTenths += q
	}
	left := 1000 - sumTenths
	order := slices.Clone(items)
	slices.SortFunc(order, func(a, b item) int {
		return cmp.Or(cmp.Compare(b.rem, a.rem), cmp.Compare(a.idx, b.idx))
	})
	for i := range left {
		items[order[i].idx].tenths++
	}
	for i, it := range items {
		shares[i] = float64(it.tenths) / 10.0
	}
	return shares
}

// openDocsReadMix reads and validates a reading file written by open-docs-day -mix-out.
func openDocsReadMix(path string) (openDocsMix, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return openDocsMix{}, fmt.Errorf("read mix %s: %w", path, err)
	}
	return openDocsParseMix(path, b)
}

// openDocsParseMix decodes and validates a reading file's bytes, naming path in errors.
func openDocsParseMix(path string, b []byte) (openDocsMix, error) {
	var mix openDocsMix
	if err := json.Unmarshal(b, &mix); err != nil {
		return openDocsMix{}, fmt.Errorf("decode mix %s: %w", path, err)
	}
	if len(mix.Rows) == 0 {
		return openDocsMix{}, fmt.Errorf("mix %s has no rows", path)
	}
	sockSum := 0
	for i, r := range mix.Rows {
		if r.Bytes < 0 {
			return openDocsMix{}, fmt.Errorf("mix %s row %d has negative bytes %d", path, i, r.Bytes)
		}
		if r.Sockets < 1 {
			return openDocsMix{}, fmt.Errorf("mix %s row %d has invalid sockets %d", path, i, r.Sockets)
		}
		sockSum += r.Sockets
	}
	if mix.Peak.Documents != len(mix.Rows) {
		return openDocsMix{}, fmt.Errorf("mix %s peak.documents=%d does not match %d rows", path, mix.Peak.Documents, len(mix.Rows))
	}
	if mix.Peak.Sockets != sockSum {
		return openDocsMix{}, fmt.Errorf("mix %s peak.sockets=%d does not match row socket sum %d", path, mix.Peak.Sockets, sockSum)
	}
	return mix, nil
}

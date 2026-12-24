package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	gh "github.com/sjawhar/legion/tools/bazelci/github"
)

const (
	intervalSchema  = 1
	intervalFile    = "interval.json"
	intervalsDir    = "intervals"
	collectionFile  = "collection.json"
	catalogFile     = "catalog.json"
	stampLayout     = "2006-01-02T15Z"
	discoverySource = "discovery"
)

func stamp(until time.Time) string { return until.UTC().Format(stampLayout) }

const (
	kindReport = "report"
	kindLeg    = "leg"
	kindRun    = "run"
)

type catalogSource struct {
	ID       string               `json:"id"`
	Kind     string               `json:"kind"`
	Run      int64                `json:"run"`
	Attempt  int                  `json:"attempt,omitempty"`
	Artifact *artifactObservation `json:"artifact,omitempty"`
}

func sourceID(kind string, id int64) string { return kind + ":" + strconv.FormatInt(id, 10) }

type catalog struct {
	Schema     int             `json:"schema"`
	Repository string          `json:"repository"`
	From       time.Time       `json:"from"`
	Until      time.Time       `json:"until"`
	Discovery  bool            `json:"discovery_complete"`
	Sources    []catalogSource `json:"sources"`
}

func (c *catalog) add(s catalogSource) bool {
	if slices.ContainsFunc(c.Sources, func(o catalogSource) bool { return o.ID == s.ID }) {
		return false
	}
	c.Sources = append(c.Sources, s)
	return true
}

type resolvedRun struct {
	Run      int64  `json:"run"`
	Attempt  int    `json:"attempt"`
	Excluded bool   `json:"excluded,omitempty"`
	Outcome  string `json:"outcome"`
}

type heldSource struct {
	Report   int64            `json:"report"`
	Artifact artifactIdentity `json:"artifact"`
	Job      int64            `json:"job"`
}

type supersededReport struct {
	Artifact artifactIdentity `json:"artifact"`
	Reason   string           `json:"reason"`
}

type intervalRecord struct {
	Schema                 int                `json:"schema"`
	Repository             string             `json:"repository"`
	From                   time.Time          `json:"from"`
	Until                  time.Time          `json:"until"`
	CatalogSHA256          string             `json:"catalog_sha256,omitempty"`
	Reports                []artifactIdentity `json:"reports"`
	Held                   []heldSource       `json:"held"`
	Superseded             []supersededReport `json:"superseded"`
	Legs                   []artifactIdentity `json:"legs"`
	Runs                   []resolvedRun      `json:"runs"`
	Unread                 []unreadSource     `json:"unread"`
	ListingDisorderSeconds int64              `json:"listing_disorder_seconds"`
	BeforeProducer         bool               `json:"before_producer"`
	Complete               bool               `json:"complete"`
	Origin                 int64              `json:"origin,omitempty"`
}

func newInterval(repository string, from, until time.Time) loadedInterval {
	return loadedInterval{
		Record: intervalRecord{Schema: intervalSchema, Repository: repository, From: from, Until: until,
			Reports: []artifactIdentity{}, Held: []heldSource{}, Superseded: []supersededReport{}, Legs: []artifactIdentity{}, Runs: []resolvedRun{}, Unread: []unreadSource{}},
		Catalog: &catalog{Schema: intervalSchema, Repository: repository, From: from, Until: until, Sources: []catalogSource{}},
	}
}

func beforeProducer(repository string, from, until time.Time) loadedInterval {
	iv := newInterval(repository, from, until)
	iv.Record.BeforeProducer, iv.Record.Complete, iv.Catalog = true, true, nil
	return iv
}

type loadedInterval struct {
	Record        intervalRecord
	Rows          []sourceRow
	Catalog       *catalog
	catalogDigest string
}

func (iv loadedInterval) processed() map[string]bool {
	done := map[string]bool{}
	for _, a := range iv.Record.Reports {
		done[sourceID(kindReport, a.ID)] = true
	}
	for _, s := range iv.Record.Superseded {
		done[sourceID(kindReport, s.Artifact.ID)] = true
	}
	for _, a := range iv.Record.Legs {
		done[sourceID(kindLeg, a.ID)] = true
	}
	excluded := map[int64]bool{}
	for _, r := range iv.Record.Runs {
		done[sourceID(kindRun, r.Run)] = true
		excluded[r.Run] = excluded[r.Run] || r.Excluded
	}
	if iv.Catalog != nil {
		for _, s := range iv.Catalog.Sources {
			if excluded[s.Run] || (s.Kind == kindLeg && iv.holds(s.Artifact.artifact())) {
				done[s.ID] = true
			}
		}
	}
	return done
}

func (iv *loadedInterval) readHeld(h heldSource) bool {
	return slices.ContainsFunc(iv.Record.Reports, func(r artifactIdentity) bool { return r.ID == h.Report })
}

func (iv *loadedInterval) holds(a gh.Artifact) bool {
	return slices.ContainsFunc(iv.Record.Held, func(h heldSource) bool {
		return h.Artifact.ID == a.ID && h.Artifact.Digest == a.Digest && iv.readHeld(h)
	})
}

func (iv loadedInterval) complete() bool {
	if iv.Record.BeforeProducer {
		return true
	}
	return iv.Catalog != nil && iv.Catalog.Discovery && len(iv.Record.Unread) == 0
}

func (iv loadedInterval) faults() []string {
	name := "the interval ending " + stamp(iv.Record.Until)
	var faults []string
	if iv.Record.BeforeProducer {
		if iv.Catalog != nil || len(iv.Rows) > 0 || len(iv.processed()) > 0 || len(iv.Record.Unread) > 0 {
			faults = append(faults, name+" ended before the producer and holds sources")
		}
		return faults
	}
	if iv.Catalog == nil {
		return append(faults, name+" holds no "+catalogFile)
	}
	if iv.catalogDigest != iv.Record.CatalogSHA256 {
		faults = append(faults, fmt.Sprintf("%s: %s's SHA-256 is %s, and %s names %s", name, catalogFile, iv.catalogDigest, intervalFile, iv.Record.CatalogSHA256))
	}
	if c := iv.Catalog; c.Repository != iv.Record.Repository || !c.From.Equal(iv.Record.From) || !c.Until.Equal(iv.Record.Until) {
		faults = append(faults, fmt.Sprintf("%s: its catalog is of %s [%s, %s)", name, c.Repository, c.From.Format(time.RFC3339), c.Until.Format(time.RFC3339)))
	}
	known := map[string]bool{}
	for _, s := range iv.Catalog.Sources {
		if known[s.ID] {
			faults = append(faults, fmt.Sprintf("%s: its catalog lists %s twice", name, s.ID))
		}
		known[s.ID] = true
	}
	done := iv.processed()
	unread := map[string]bool{}
	for _, u := range iv.Record.Unread {
		if u.Source == "" || u.Source == discoverySource {
			continue
		}
		if unread[u.Source] {
			faults = append(faults, fmt.Sprintf("%s: %s is unread twice", name, u.Source))
		}
		unread[u.Source] = true
		if !known[u.Source] {
			faults = append(faults, fmt.Sprintf("%s: the unread %s is no source of its catalog", name, u.Source))
		}
		if done[u.Source] {
			faults = append(faults, fmt.Sprintf("%s: %s is both read and unread", name, u.Source))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(done)) {
		if !known[id] {
			faults = append(faults, fmt.Sprintf("%s: the read %s is no source of its catalog", name, id))
		}
	}
	digests := map[int64]string{}
	for _, h := range iv.Record.Held {
		if !slices.ContainsFunc(iv.Record.Reports, func(r artifactIdentity) bool { return r.ID == h.Report }) {
			faults = append(faults, fmt.Sprintf("%s: leg %d is held by report %d, which it did not read", name, h.Artifact.ID, h.Report))
		}
		if d, ok := digests[h.Artifact.ID]; ok && d != h.Artifact.Digest {
			faults = append(faults, fmt.Sprintf("%s: leg %d is held with the digests %s and %s", name, h.Artifact.ID, d, h.Artifact.Digest))
		}
		digests[h.Artifact.ID] = h.Artifact.Digest
	}
	for _, s := range iv.Catalog.Sources {
		if !done[s.ID] && !unread[s.ID] {
			faults = append(faults, fmt.Sprintf("%s: its catalog's %s is neither read nor unread", name, s.ID))
		}
	}
	for _, r := range iv.Rows {
		id := sourceID(kindLeg, r.Artifact.ID)
		if r.Report != nil {
			id = sourceID(kindReport, r.Report.ID)
		}
		if !done[id] {
			faults = append(faults, fmt.Sprintf("%s: a row of %s in run %d is from %s, which it did not read", name, r.Target, r.Run.ID, id))
			break
		}
	}
	if iv.Record.Complete != iv.complete() {
		faults = append(faults, fmt.Sprintf("%s says complete %v, and its catalog and unread sources make it %v", name, iv.Record.Complete, iv.complete()))
	}
	return faults
}

func encodeJSON(v any) ([]byte, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

func digestOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func writeInterval(dir string, iv *loadedInterval) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	iv.Record.Complete = iv.complete()
	if iv.Catalog != nil {
		data, err := encodeJSON(iv.Catalog)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, catalogFile), data, 0o644); err != nil {
			return err
		}
		iv.catalogDigest, iv.Record.CatalogSHA256 = digestOf(data), digestOf(data)
	}
	if err := writeJSONFile(filepath.Join(dir, intervalFile), iv.Record); err != nil {
		return err
	}
	return writeRows(filepath.Join(dir, rowsFile), iv.Rows)
}

func loadInterval(dir string) (loadedInterval, error) {
	data, err := os.ReadFile(filepath.Join(dir, intervalFile))
	if err != nil {
		return loadedInterval{}, err
	}
	var iv loadedInterval
	if err := decodeStrict(data, &iv.Record); err != nil {
		return loadedInterval{}, fmt.Errorf("%s: %w", filepath.Join(dir, intervalFile), err)
	}
	if iv.Record.Schema != intervalSchema {
		return loadedInterval{}, fmt.Errorf("%s: schema %d, and this reader reads %d", dir, iv.Record.Schema, intervalSchema)
	}
	if data, err := os.ReadFile(filepath.Join(dir, catalogFile)); err == nil {
		var c catalog
		if err := decodeStrict(data, &c); err != nil {
			return loadedInterval{}, fmt.Errorf("%s: %w", filepath.Join(dir, catalogFile), err)
		}
		if c.Schema != intervalSchema {
			return loadedInterval{}, fmt.Errorf("%s: catalog schema %d, and this reader reads %d", dir, c.Schema, intervalSchema)
		}
		iv.Catalog, iv.catalogDigest = &c, digestOf(data)
	} else if !os.IsNotExist(err) {
		return loadedInterval{}, err
	}
	if iv.Rows, err = readRows(dir); err != nil {
		return loadedInterval{}, fmt.Errorf("%s: %w", dir, err)
	}
	return iv, nil
}

type collectionRecord struct {
	Schema        int              `json:"schema"`
	Repository    string           `json:"repository"`
	Since         time.Time        `json:"since"`
	Until         time.Time        `json:"until"`
	Run           int64            `json:"run,omitempty"`
	Attempt       int              `json:"attempt,omitempty"`
	Diagnostic    bool             `json:"diagnostic"`
	CatalogSHA256 string           `json:"catalog_sha256"`
	Commits       []string         `json:"main_commits"`
	Own           []string         `json:"own_intervals"`
	FirstRate     *gh.RateHeaders  `json:"first_rate,omitempty"`
	Readings      []gh.RateReading `json:"rate_readings"`
	Complete      bool             `json:"complete"`
	Problems      []string         `json:"problems"`
}

type collection struct {
	Repository string
	Until      time.Time
	Diagnostic bool
	Intervals  []loadedInterval
	Commits    []string
	Readings   []gh.RateReading
}

func writeCollection(out string, rec *collectionRecord, intervals []loadedInterval) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	for i := range intervals {
		if err := writeInterval(filepath.Join(out, intervalsDir, stamp(intervals[i].Record.Until)), &intervals[i]); err != nil {
			return err
		}
		if intervals[i].Record.Until.Equal(rec.Until) {
			rec.CatalogSHA256 = intervals[i].Record.CatalogSHA256
		}
	}
	return writeJSONFile(filepath.Join(out, collectionFile), rec)
}

func loadCollection(dir string) (collection, collectionRecord, error) {
	data, err := os.ReadFile(filepath.Join(dir, collectionFile))
	if err != nil {
		return collection{}, collectionRecord{}, err
	}
	var rec collectionRecord
	if err := decodeStrict(data, &rec); err != nil {
		return collection{}, collectionRecord{}, fmt.Errorf("%s: %w", collectionFile, err)
	}
	if rec.Schema != intervalSchema {
		return collection{}, collectionRecord{}, fmt.Errorf("%s: schema %d, and this reader reads %d", collectionFile, rec.Schema, intervalSchema)
	}
	c := collection{Repository: rec.Repository, Until: rec.Until, Diagnostic: rec.Diagnostic, Commits: rec.Commits, Readings: rec.Readings}
	entries, err := os.ReadDir(filepath.Join(dir, intervalsDir))
	if err != nil && !os.IsNotExist(err) {
		return collection{}, collectionRecord{}, err
	}
	for _, e := range entries {
		iv, err := loadInterval(filepath.Join(dir, intervalsDir, e.Name()))
		if err != nil {
			return collection{}, collectionRecord{}, err
		}
		if stamp(iv.Record.Until) != e.Name() || iv.Record.Repository != rec.Repository {
			return collection{}, collectionRecord{}, fmt.Errorf("%s holds the interval ending %s of %s", e.Name(), stamp(iv.Record.Until), iv.Record.Repository)
		}
		c.Intervals = append(c.Intervals, iv)
	}
	return c, rec, nil
}

func collectionFaults(c collection, rec collectionRecord) []string {
	var faults []string
	if !rec.Since.Equal(rec.Until.Add(-24 * time.Hour)) {
		faults = append(faults, fmt.Sprintf("the collection's new interval [%s, %s) is no day", rec.Since.Format(time.RFC3339), rec.Until.Format(time.RFC3339)))
	}
	newest := slices.IndexFunc(c.Intervals, func(iv loadedInterval) bool { return iv.Record.Until.Equal(rec.Until) })
	switch {
	case newest < 0:
		faults = append(faults, fmt.Sprintf("the collection holds no interval ending at its cutoff %s", stamp(rec.Until)))
	case !slices.Contains(rec.Own, stamp(rec.Until)):
		faults = append(faults, fmt.Sprintf("the collection did not read its new interval %s itself: an earlier reading's output never stands for it", stamp(rec.Until)))
	case c.Intervals[newest].Catalog == nil:
		faults = append(faults, fmt.Sprintf("the new interval %s holds no catalog", stamp(rec.Until)))
	case c.Intervals[newest].catalogDigest != rec.CatalogSHA256:
		faults = append(faults, fmt.Sprintf("the collection names the catalog %s, and its new interval's catalog is %s", rec.CatalogSHA256, c.Intervals[newest].catalogDigest))
	}
	for _, iv := range c.Intervals {
		if d := rec.Until.Sub(iv.Record.Until); d < 0 || d >= readingDays*24*time.Hour || d%(24*time.Hour) != 0 || !iv.Record.From.Equal(iv.Record.Until.Add(-24*time.Hour)) {
			faults = append(faults, fmt.Sprintf("the interval [%s, %s) is no day of the seven before the cutoff %s", iv.Record.From.Format(time.RFC3339), iv.Record.Until.Format(time.RFC3339), stamp(rec.Until)))
		}
		faults = append(faults, iv.faults()...)
	}
	return faults
}

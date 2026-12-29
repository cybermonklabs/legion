package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type replayInputs struct {
	RateFactor     float64            `json:"rate_factor"`
	ReadsPerWrite  float64            `json:"reads_per_write"`
	ReadMix        map[string]float64 `json:"read_mix"`
	UploadShare    float64            `json:"upload_share"`
	RNGSeed        uint64             `json:"rng_seed"`
	FromS          float64            `json:"from_s"`
	ToS            float64            `json:"to_s"`
	BundleSHA256   string             `json:"bundle_sha256"`
	SeedDumpSHA256 string             `json:"seed_dump_sha256"`
	GOMAXPROCS     int                `json:"gomaxprocs"`
	DispatchCommit string             `json:"dispatch_commit"`
}

type replayWriteCount struct {
	Planned int `json:"planned"`
	Sent    int `json:"sent"`
	Failed  int `json:"failed"`
	// Refused counts the writes that the product refuses today (refusedToday), which are no failures.
	Refused int `json:"refused"`
}

type replaySubstitutes struct {
	Quote int `json:"quote"`
	Edit  int `json:"edit"`
}

type replayEdits struct {
	Diff       int `json:"diff"`
	Substitute int `json:"substitute"`
}

type replayBaseDocs struct {
	Read      int      `json:"read"`
	Unread    int      `json:"unread"`
	Differed  int      `json:"differed"`
	Replanned bool     `json:"replanned"`
	Documents []string `json:"documents"`
}

type replayRecord struct {
	Inputs                     replayInputs                `json:"inputs"`
	WindowS                    float64                     `json:"window_s"`
	CPUSource                  string                      `json:"cpu_source"`
	DispatchCPUS               *float64                    `json:"dispatch_cpu_s"`
	CoresFullRate              *float64                    `json:"cores_full_rate"`
	IdleCoresBefore            *float64                    `json:"idle_cores_before"`
	CoresFullRateIdleCorrected *float64                    `json:"cores_full_rate_idle_corrected"`
	DrainCPUS                  *float64                    `json:"drain_cpu_s"`
	Writes                     map[string]replayWriteCount `json:"writes"`
	Refused                    []replayRefusedWrite        `json:"refused"`
	SkippedMissingDep          map[string]int              `json:"skipped_missing_dep"`
	Substitutes                replaySubstitutes           `json:"substitutes"`
	Edits                      replayEdits                 `json:"edits"`
	InflightAtEnd              int                         `json:"inflight_at_end"`
	Timeouts                   int                         `json:"timeouts"`
	Saturated                  bool                        `json:"saturated"`
	SaturatedReasons           []string                    `json:"saturated_reasons"`
	SaturationCores            float64                     `json:"saturation_cores"`
	SaturationCoresFrom        string                      `json:"saturation_cores_from"`
	Roster                     int                         `json:"roster"`
	RosterSkipped              int                         `json:"roster_skipped"`
	DocOrderWaits              int                         `json:"doc_order_waits"`
	DocOrderWaitS              stat                        `json:"doc_order_wait_s"`
	BaseDocs                   *replayBaseDocs             `json:"base_docs"`
	EndState                   *replayEndState             `json:"end_state"`
}

type replayCgroupQuota struct {
	Version  int   `json:"version"`
	QuotaUS  int64 `json:"quota_us"`
	PeriodUS int64 `json:"period_us"`
}

func (q replayCgroupQuota) cores() (float64, bool) {
	if q.QuotaUS <= 0 || q.PeriodUS <= 0 {
		return 0, false
	}
	return float64(q.QuotaUS) / float64(q.PeriodUS), true
}

func (q replayCgroupQuota) source() string {
	if q.Version == 1 {
		return "cgroup_cpu_quota"
	}
	return "cgroup_cpu_max"
}

type replayMetaRecord struct {
	Inputs         replayInputs       `json:"inputs"`
	CgroupCPUMax   string             `json:"cgroup_cpu_max"`
	CgroupCPUQuota *replayCgroupQuota `json:"cgroup_cpu_quota"`
	HeapStartAt    time.Time          `json:"heap_start_at,omitzero"`
	HeapEndAt      time.Time          `json:"heap_end_at,omitzero"`
	LastReset      json.RawMessage    `json:"last_reset,omitempty"`
	// Events above this seed boundary belong to the replay or the server after it started.
	SeedMaxEventID int64             `json:"replay_seed_max_event_id"`
	OutboxWait     *replayOutboxWait `json:"outbox_wait,omitempty"`
}

type replayIDRow struct {
	Kind     string `json:"kind"`
	LoggedID string `json:"logged_id"`
	LocalID  string `json:"local_id"`
}

const replayIDsFile = "replay-ids.jsonl"

func (rr *replayRun) idRecord() []replayIDRow {
	var rows []replayIDRow
	for ref := range rr.futures {
		if local, ok := rr.localNow(ref); ok {
			rows = append(rows, replayIDRow{Kind: ref.Kind, LoggedID: ref.Logged, LocalID: local})
		}
	}
	slices.SortFunc(rows, func(a, b replayIDRow) int {
		if c := strings.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		return strings.Compare(a.LoggedID, b.LoggedID)
	})
	return rows
}

func (rr *replayRun) writeIDRecord() {
	var b bytes.Buffer
	rows := rr.idRecord()
	err := encodeReplayIDs(&b, rows)
	if err == nil {
		err = os.WriteFile(filepath.Join(rr.out, replayIDsFile), b.Bytes(), 0o644)
	}
	if err != nil {
		rr.lg.Printf("replay: write %s: %v", replayIDsFile, err)
		return
	}
	rr.lg.Printf("replay: %d ids the run produced in %s", len(rows), replayIDsFile)
}

func encodeReplayIDs(w io.Writer, rows []replayIDRow) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, row := range rows {
		if err := enc.Encode(row); err != nil {
			return err
		}
	}
	return nil
}

func decodeReplayIDs(r io.Reader) ([]replayIDRow, error) {
	var rows []replayIDRow
	dec := json.NewDecoder(r)
	for line := 1; ; line++ {
		var row replayIDRow
		if err := dec.Decode(&row); errors.Is(err, io.EOF) {
			return rows, nil
		} else if err != nil {
			return nil, fmt.Errorf("row %d: %w", line, err)
		}
		if row.Kind == "" || row.LoggedID == "" || row.LocalID == "" {
			return nil, fmt.Errorf("row %d names no kind, logged id or local id", line)
		}
		rows = append(rows, row)
	}
}

type cpuReading struct {
	at    time.Time
	ticks float64
	ok    bool
}

type replayCPU struct {
	idle, start, end, drain cpuReading
}

const (
	saturatedCPU      = "dispatch_cpu"
	saturatedTimeouts = "timeouts"
	saturatedInflight = "inflight_at_end"
)

func collectReplayMeta(in replayInputs, pid int, root, configuredGOMAXPROCS string, seedMaxEventID int64) replayMetaRecord {
	m := replayMetaRecord{SeedMaxEventID: seedMaxEventID}
	if b, err := os.ReadFile(filepath.Join(root, "replay", "last-reset.json")); err == nil && json.Valid(b) {
		m.LastReset = b
		var r struct {
			SeedDump string `json:"seed_dump_sha256"`
			Dump     string `json:"dump_sha256"`
		}
		if json.Unmarshal(b, &r) == nil {
			in.SeedDumpSHA256 = r.SeedDump
			if in.SeedDumpSHA256 == "" {
				in.SeedDumpSHA256 = r.Dump
			}
		}
	}
	in.GOMAXPROCS = dispatchGOMAXPROCS(pid, configuredGOMAXPROCS)
	if bld, ok := readDispatchBuild(root); ok {
		in.DispatchCommit = bld.commit
	}
	if q, cpuMax, ok := readCgroupCPUQuota(cgroupCPURoot); ok {
		m.CgroupCPUMax, m.CgroupCPUQuota = cpuMax, &q
	}
	m.Inputs = in
	return m
}

func dispatchGOMAXPROCS(pid int, configured string) int {
	if v, _ := readDispatchGOMAXPROCS(pid); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	if n, err := strconv.Atoi(configured); err == nil && n > 0 {
		return n
	}
	return runtime.NumCPU()
}

func replayCoresFullRate(cpuS, windowS, rate float64) float64 {
	return cpuS / windowS / rate
}

func replayIdleCorrected(cpuS, idleCores, windowS, rate float64) float64 {
	return (cpuS - idleCores*windowS) / windowS / rate
}

func dispatchCoreSamples(ss []sample) []float64 {
	var out []float64
	var prev *sample
	for i := range ss {
		s := &ss[i]
		if !s.InWindow {
			continue
		}
		if _, ok := s.CPUTicks["dispatch"]; !ok {
			continue
		}
		if prev != nil {
			if dt := s.At.Sub(prev.At).Seconds(); dt > 0 {
				out = append(out, (s.CPUTicks["dispatch"]-prev.CPUTicks["dispatch"])/clkTck/dt)
			}
		}
		prev = s
	}
	return out
}

const cgroupCPURoot = "/sys/fs/cgroup"

func parseCgroupCPUMax(cpuMax string) (replayCgroupQuota, bool) {
	q, p, ok := strings.Cut(strings.TrimSpace(cpuMax), " ")
	if !ok {
		return replayCgroupQuota{}, false
	}
	period, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64)
	if err != nil || period <= 0 {
		return replayCgroupQuota{}, false
	}
	if q == "max" {
		return replayCgroupQuota{Version: 2, QuotaUS: -1, PeriodUS: period}, true
	}
	quota, err := strconv.ParseInt(q, 10, 64)
	if err != nil {
		return replayCgroupQuota{}, false
	}
	return replayCgroupQuota{Version: 2, QuotaUS: quota, PeriodUS: period}, true
}

func readCgroupCPUQuota(root string) (q replayCgroupQuota, cpuMax string, ok bool) {
	if b, err := os.ReadFile(filepath.Join(root, "cpu.max")); err == nil {
		cpuMax = strings.TrimSpace(string(b))
		q, ok = parseCgroupCPUMax(cpuMax)
		return q, cpuMax, ok
	}
	readUS := func(name string) (int64, bool) {
		b, err := os.ReadFile(filepath.Join(root, "cpu", name))
		if err != nil {
			return 0, false
		}
		n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		return n, err == nil
	}
	quota, qOK := readUS("cpu.cfs_quota_us")
	period, pOK := readUS("cpu.cfs_period_us")
	if !qOK || !pOK || period <= 0 {
		return replayCgroupQuota{}, "", false
	}
	return replayCgroupQuota{Version: 1, QuotaUS: quota, PeriodUS: period}, "", true
}

func saturationCores(gomaxprocs, nproc int, cgroup *replayCgroupQuota) (float64, string) {
	cores, from := float64(gomaxprocs), "gomaxprocs"
	if nproc > 0 && float64(nproc) < cores {
		cores, from = float64(nproc), "nproc"
	}
	if cgroup != nil {
		if q, ok := cgroup.cores(); ok && q < cores {
			cores, from = q, cgroup.source()
		}
	}
	return cores, from
}

func replaySaturation(cores []float64, satCores float64, timeouts, inflightAtEnd int) (bool, []string) {
	reasons := []string{}
	if len(cores) > 0 && satCores > 0 {
		high := 0
		for _, c := range cores {
			if c >= 0.9*satCores {
				high++
			}
		}
		if float64(high) >= 0.1*float64(len(cores)) {
			reasons = append(reasons, saturatedCPU)
		}
	}
	if timeouts > 0 {
		reasons = append(reasons, saturatedTimeouts)
	}
	if inflightAtEnd > 20 {
		reasons = append(reasons, saturatedInflight)
	}
	return len(reasons) > 0, reasons
}

func (rr *replayRun) record(ss []sample, windowS float64) *replayRecord {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	rec := &replayRecord{
		Inputs: rr.meta.Inputs, WindowS: windowS, CPUSource: "none", Writes: map[string]replayWriteCount{}, SkippedMissingDep: map[string]int{},
		Substitutes: rr.subs, Edits: rr.edits, InflightAtEnd: rr.inflightAtEnd, Timeouts: int(rr.timeouts.Load()), Roster: len(rr.setup.roster),
		RosterSkipped: rr.setup.rosterSkipped,
		DocOrderWaits: len(rr.docWaits), DocOrderWaitS: mkStat(rr.docWaits), BaseDocs: rr.baseDocs, EndState: rr.endState,
	}
	for k, w := range rr.writes {
		rec.Writes[k] = *w
	}
	rec.Refused = sortedRefused(rr.refused)
	for k, n := range rr.skipped {
		rec.SkippedMissingDep[k] = n
	}
	rate := rr.setup.opt.rate
	if c := rr.cpu; c.start.ok && c.end.ok {
		rec.CPUSource = "proc"
		if dt := c.end.at.Sub(c.start.at).Seconds(); dt > 0 {
			rec.WindowS = dt
		}
		cpu := (c.end.ticks - c.start.ticks) / clkTck
		cores := replayCoresFullRate(cpu, rec.WindowS, rate)
		rec.DispatchCPUS, rec.CoresFullRate = &cpu, &cores
		if dt := c.start.at.Sub(c.idle.at).Seconds(); c.idle.ok && dt > 0 {
			idle := (c.start.ticks - c.idle.ticks) / clkTck / dt
			corrected := replayIdleCorrected(cpu, idle, rec.WindowS, rate)
			rec.IdleCoresBefore, rec.CoresFullRateIdleCorrected = &idle, &corrected
		}
		if c.drain.ok {
			drain := (c.drain.ticks - c.end.ticks) / clkTck
			rec.DrainCPUS = &drain
		}
	}
	rec.SaturationCores, rec.SaturationCoresFrom = saturationCores(rec.Inputs.GOMAXPROCS, processCPUs(rr.pid), rr.meta.CgroupCPUQuota)
	rec.Saturated, rec.SaturatedReasons = replaySaturation(dispatchCoreSamples(ss), rec.SaturationCores, rec.Timeouts, rec.InflightAtEnd)
	return rec
}

type replayEndState struct {
	Documents int    `json:"documents"`
	SHA256    string `json:"sha256"`
}

type replayEndAnchor struct {
	QuoteSHA256 string `json:"quote_sha256"`
	BlockID     string `json:"block_id"`
	BlockIndex  string `json:"block_index"`
}

const endStateBlockUnknown = "-1"

type replayEndDoc struct {
	ArtifactID string            `json:"artifact_id"`
	Version    int               `json:"version"`
	Size       int               `json:"size"`
	Anchors    []replayEndAnchor `json:"anchors"`
}

const endStateDigestFields = "sha256 over, per document sorted by artifact_id: artifact_id, version, size, " +
	"and each anchor's quote_sha256@block_index sorted; block_id is not covered, as Dispatch mints " +
	"a fresh uuid for every block a write creates"

type replayEndStateFile struct {
	Documents []replayEndDoc `json:"documents"`
	SHA256    string         `json:"sha256"`
	Digest    string         `json:"digest"`
}

func endStateDigest(docs []replayEndDoc) string {
	slices.SortFunc(docs, func(a, b replayEndDoc) int { return strings.Compare(a.ArtifactID, b.ArtifactID) })
	h := sha256.New()
	for _, d := range docs {
		slices.SortFunc(d.Anchors, func(a, b replayEndAnchor) int {
			if c := strings.Compare(a.QuoteSHA256, b.QuoteSHA256); c != 0 {
				return c
			}
			return strings.Compare(a.BlockIndex, b.BlockIndex)
		})
		anchors := make([]string, len(d.Anchors))
		for i, a := range d.Anchors {
			anchors[i] = a.QuoteSHA256 + "@" + a.BlockIndex
		}
		fmt.Fprintf(h, "%s %d %d %s\n", d.ArtifactID, d.Version, d.Size, strings.Join(anchors, ","))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func endStateBlockIndexes(served []servedBlock) map[string]string {
	ix := make(map[string]string, len(served))
	for i, b := range served {
		top := strconv.Itoa(i)
		if b.ID != "" {
			ix[b.ID] = top
		}
		if b.Table == nil {
			continue
		}
		for r, row := range b.Table.Rows {
			rp := top + "." + strconv.Itoa(r)
			if row.ID != "" {
				ix[row.ID] = rp
			}
			for c, cell := range row.Cells {
				if cell.ID != "" {
					ix[cell.ID] = rp + "." + strconv.Itoa(c)
				}
			}
		}
	}
	return ix
}

func (rr *replayRun) readEndState(a *api) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	rr.mu.Lock()
	logged := slices.Sorted(maps.Keys(rr.wrote))
	rr.mu.Unlock()
	docs, local, err := rr.queryEndState(ctx, logged)
	if err == nil {
		err = readEndStateBlocks(ctx, a, docs, local)
	}
	if err != nil {
		rr.lg.Printf("replay: end state not read (end_state is null): %v", err)
		return
	}
	f := replayEndStateFile{Documents: docs, SHA256: endStateDigest(docs), Digest: endStateDigestFields}
	writeJSONFile(filepath.Join(rr.out, "end_state.json"), f, 0o644, rr.lg)
	rr.mu.Lock()
	rr.endState = &replayEndState{Documents: len(docs), SHA256: f.SHA256}
	rr.mu.Unlock()
	rr.lg.Printf("replay: end state of %d documents, sha256 %s", len(docs), f.SHA256)
}

func readEndStateBlocks(ctx context.Context, a *api, docs []replayEndDoc, local map[string]string) error {
	for i := range docs {
		d := &docs[i]
		if len(d.Anchors) == 0 {
			continue
		}
		id, ok := local[d.ArtifactID]
		if !ok {
			return fmt.Errorf("artifact %s blocks: no local id", d.ArtifactID)
		}
		res := a.callRetry(ctx, "GET", "/api/v1/artifacts/"+url.PathEscape(id)+"/blocks", who{}, nil)
		if !res.ok() {
			return fmt.Errorf("artifact %s blocks: status %d %s: %v", d.ArtifactID, res.status, res.errorCode(), res.err)
		}
		var served []servedBlock
		if err := json.Unmarshal(res.body, &served); err != nil {
			return fmt.Errorf("artifact %s blocks: %w", d.ArtifactID, err)
		}
		ix := endStateBlockIndexes(served)
		for j := range d.Anchors {
			bi, ok := ix[d.Anchors[j].BlockID]
			if !ok {
				bi = endStateBlockUnknown
			}
			d.Anchors[j].BlockIndex = bi
		}
	}
	return nil
}

func (rr *replayRun) queryEndState(ctx context.Context, logged []string) ([]replayEndDoc, map[string]string, error) {
	if rr.pg == "" {
		return nil, nil, errors.New("no Postgres URL")
	}
	conn, err := pgx.Connect(ctx, rr.pg)
	if err != nil {
		return nil, nil, fmt.Errorf("postgres: %w", err)
	}
	defer conn.Close(context.Background())
	form, err := versionForm(ctx, conn)
	if err != nil {
		return nil, nil, fmt.Errorf("artifact_versions: %w", err)
	}
	latestVersion := `select coalesce(max(number), 0),
				coalesce((select coalesce(` + form.SizeOf("") + `, octet_length(content), 0) from public.artifact_versions
					where artifact_id = $1 order by number desc limit 1), 0)
				from public.artifact_versions where artifact_id = $1`
	docs := make([]replayEndDoc, 0, len(logged))
	locals := make(map[string]string, len(logged))
	for _, id := range logged {
		d := replayEndDoc{ArtifactID: id, Anchors: []replayEndAnchor{}}
		if local, ok := rr.localNow(replayRef{idArtifact, id}); ok {
			locals[id] = local
			if err := conn.QueryRow(ctx, latestVersion, local).Scan(&d.Version, &d.Size); err != nil {
				return nil, nil, fmt.Errorf("artifact_versions: %w", err)
			}
			rows, err := conn.Query(ctx, `select coalesce(anchor->>'quote', ''), coalesce(anchor->>'block_id', '') from public.comments
				where anchor is not null and reply_to is null and not resolved and anchor->>'artifact_id' = $1`, local)
			if err != nil {
				return nil, nil, fmt.Errorf("comments: %w", err)
			}
			var quote, block string
			if _, err := pgx.ForEachRow(rows, []any{&quote, &block}, func() error {
				d.Anchors = append(d.Anchors, replayEndAnchor{QuoteSHA256: sha256Hex([]byte(quote)), BlockID: block})
				return nil
			}); err != nil {
				return nil, nil, fmt.Errorf("comments: %w", err)
			}
		}
		docs = append(docs, d)
	}
	return docs, locals, nil
}

func (rr *replayRun) localNow(ref replayRef) (string, bool) {
	if f, ok := rr.futures[ref]; ok {
		select {
		case <-f.done:
			return f.local, f.ok
		default:
			return "", false
		}
	}
	v, ok := rr.ids[[2]string{ref.Kind, ref.Logged}]
	return v, ok
}

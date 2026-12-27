package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
)

//go:embed refs-sample-2026-10-27.json
var refsSampleJSON []byte

const (
	refRNGSeed       = 650
	refTargetCount   = 1000
	refWriterPool    = 600
	refAuthorBytes   = 231
	refWorkers       = 8
	refTargetPrefix  = "ref-target-"
	refSourceName    = "references.md"
	refTimeout       = 5 * time.Minute
	refProdRows      = 3187
	refShapeBand     = 0.25
	refDistinctLow   = 0.03
	refDistinctHigh  = 0.12
	refProgressEvery = 1000
)

type refTarget struct {
	n        int
	issue    string
	versions int
	writers  []int
	order    []int
}

type refPlan struct {
	targets []refTarget
	sources map[string][]int
	lga     []string
}

type refActor struct {
	Kind   string     `json:"kind"`
	ID     string     `json:"id"`
	Origin *refOrigin `json:"origin,omitempty"`
}

type refOrigin struct {
	Host         string `json:"host,omitempty"`
	Machine      string `json:"machine,omitempty"`
	Cwd          string `json:"cwd,omitempty"`
	SessionTitle string `json:"session_title,omitempty"`
}

func refsSample() ([][]int, error) {
	var rows [][]int
	if err := json.Unmarshal(refsSampleJSON, &rows); err != nil {
		return nil, fmt.Errorf("reference sample: %w", err)
	}
	if len(rows) == 0 {
		return nil, errors.New("the reference sample holds no issue")
	}
	return rows, nil
}

func makeRefPlan(sf seedFile, sample [][]int, targets int) (refPlan, error) {
	rng := rand.New(rand.NewPCG(refRNGSeed, refRNGSeed))
	var pooled []int
	for _, row := range sample {
		pooled = append(pooled, row...)
	}
	var hosts, lga []string
	for _, is := range sf.Issues {
		switch is.Project {
		case "LGA":
			lga = append(lga, is.Key)
		case "LGB", "LGC", "LGD":
			hosts = append(hosts, is.Key)
		}
	}
	if len(pooled) == 0 || len(hosts) == 0 || len(lga) == 0 {
		return refPlan{}, fmt.Errorf("the reference plan needs sampled version counts (%d), host issues of LGB, LGC and LGD (%d) and LGA issues (%d)", len(pooled), len(hosts), len(lga))
	}
	sort.Strings(hosts)
	sort.Strings(lga)
	p := refPlan{sources: map[string][]int{}, lga: lga}
	for n := range targets {
		t := refTarget{n: n, issue: hosts[n%len(hosts)], versions: pooled[rng.IntN(len(pooled))]}
		perm := rng.Perm(refWriterPool)
		t.writers = perm[:1+rng.IntN(3)]
		t.order = make([]int, t.versions)
		for v := range t.order {
			if v == 0 {
				t.order[v] = t.writers[0]
			} else {
				t.order[v] = t.writers[rng.IntN(len(t.writers))]
			}
		}
		p.targets = append(p.targets, t)
	}
	for i, key := range lga {
		m := len(sample[i%len(sample)])
		cited := rng.Perm(targets)[:min(m, targets)]
		sort.Ints(cited)
		p.sources[key] = cited
	}
	return p, nil
}

func refWriter(w int) refActor {
	a := refActor{Kind: "session", ID: fmt.Sprintf("ses-ref-%04d", w), Origin: &refOrigin{
		Host:    fmt.Sprintf("example-host-%03d", w%40),
		Machine: fmt.Sprintf("example-machine-%03d", w%40),
		Cwd:     fmt.Sprintf("/work/example/agents/ref-%04d/workspace", w),
	}}
	base, _ := json.Marshal([]refActor{a})
	title := fmt.Sprintf("Reference writer %04d ", w)
	pad := refAuthorBytes - len(base) - len(`,"session_title":""`)
	if pad > len(title) {
		title += strings.Repeat("x", pad-len(title))
	}
	a.Origin.SessionTitle = title[:pad]
	return a
}

func refsAPI(ep endpoints) *api {
	a := newAPI(ep.dispatch, ep.token, refWorkers)
	a.client.Timeout = refTimeout
	return a
}

type refsFlags struct {
	endpointFlags
	seed string
}

func (f *refsFlags) register(fs *flag.FlagSet) {
	f.endpointFlags.register(fs)
	fs.StringVar(&f.seed, "seed", "", "seed.json path (default $LOADTEST_ROOT/seed.json)")
}

func (f *refsFlags) resolveRefs(ctx context.Context) (*api, seedFile, error) {
	ep, err := f.endpointFlags.resolve()
	if err != nil {
		return nil, seedFile{}, err
	}
	if err := checkStack(ctx, ep); err != nil {
		return nil, seedFile{}, err
	}
	path := f.seed
	if path == "" {
		path = filepath.Join(loadtestRoot(), "seed.json")
	}
	sf, err := readSeed(path)
	if err != nil {
		return nil, seedFile{}, err
	}
	return refsAPI(ep), sf, nil
}

func runSeedRefs(args []string) error {
	fs := newCommandFlagSet("seed-refs", "[flags]", "Adds production-shaped dispatch:// references to the seed through the Dispatch API.\nPrints counts of target documents, versions and citations. The stack and seed default to $LOADTEST_ROOT.")
	var f refsFlags
	f.register(fs)
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	ctx := context.Background()
	a, sf, err := f.resolveRefs(ctx)
	if err != nil {
		return err
	}
	sample, err := refsSample()
	if err != nil {
		return err
	}
	p, err := makeRefPlan(sf, sample, refTargetCount)
	if err != nil {
		return err
	}
	start := time.Now()
	versions, err := writeRefTargets(ctx, a, p)
	if err != nil {
		return err
	}
	issues, cites, err := writeRefSources(ctx, a, p)
	if err != nil {
		return err
	}
	fmt.Printf("seed-refs: %d targets, %d target versions, %s on %d issues citing %d targets in %s\n",
		len(p.targets), versions, refSourceName, issues, cites, time.Since(start).Round(time.Second))
	return nil
}

func refTargetKey(n, v int) string { return fmt.Sprintf("refs-t%d-v%d", n, v) }

func refSourceKey(issue string) string { return "refs-s-" + issue }

func writeRefTargets(ctx context.Context, a *api, p refPlan) (int, error) {
	start, lg := time.Now(), newLogger("seed-refs")
	total := 0
	for _, t := range p.targets {
		total += t.versions
	}
	order := append([]refTarget(nil), p.targets...)
	sort.SliceStable(order, func(i, j int) bool { return order[i].versions > order[j].versions })

	var done, written atomic.Int64
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(refWorkers)
	for _, t := range order {
		g.Go(func() error {
			name := fmt.Sprintf("%s%d.md", refTargetPrefix, t.n)
			var artifactID string
			for v := range t.versions {
				body := map[string]any{
					"name":    name,
					"content": fmt.Sprintf("# Reference target %d\n\nRevision %d of a document other issues cite.\n", t.n, v+1),
					"actor":   refWriter(t.order[v]),
				}
				if v > 0 {
					token, err := refDocumentToken(gctx, a, artifactID)
					if err != nil {
						return err
					}
					body["precondition"] = map[string]any{"document": token}
				}
				res := a.callRetryKeyed(gctx, "POST", "/api/v1/issues/"+t.issue+"/artifacts", who{}, body, refTargetKey(t.n, v+1))
				landed := res.landed()
				if !landed && (res.err != nil || res.status != http.StatusCreated) {
					return fmt.Errorf("write %s version %d on %s: %d %s %v, want 201", name, v+1, t.issue, res.status, trunc(res.body), res.err)
				}
				switch {
				case !landed:
					artifactID = idOf(res.body)
				case v == 0:
					id, err := refReadBack(gctx, a, t.issue, name)
					if err != nil {
						return err
					}
					artifactID = id
				}
				if artifactID == "" {
					return fmt.Errorf("write %s version %d on %s: no artifact id in %s", name, v+1, t.issue, trunc(res.body))
				}
				if n := written.Add(1); n%refProgressEvery == 0 {
					lg.Printf("%d/%d versions, %d targets done, %s", n, total, done.Load(), time.Since(start).Round(time.Second))
				}
			}
			done.Add(1)
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return 0, err
	}
	lg.Printf("wrote %d targets, %d versions in %s", len(p.targets), written.Load(), time.Since(start).Round(time.Second))
	return int(written.Load()), nil
}

func refDocumentToken(ctx context.Context, a *api, artifactID string) (string, error) {
	res := a.callRetry(ctx, "GET", "/api/v1/artifacts/"+artifactID+"/text", who{}, nil)
	if res.err != nil || res.status != http.StatusOK {
		return "", fmt.Errorf("read %s before its next version: %d %s %v, want 200", artifactID, res.status, trunc(res.body), res.err)
	}
	var doc documentText
	if err := json.Unmarshal(res.body, &doc); err != nil || doc.Token == "" {
		return "", fmt.Errorf("read %s before its next version: no document token in %s (%v)", artifactID, trunc(res.body), err)
	}
	return doc.Token, nil
}

func refReadBack(ctx context.Context, a *api, issue, name string) (string, error) {
	res := a.callRetry(ctx, "GET", "/api/v1/issues/"+issue+"/artifacts", who{}, nil)
	if !res.ok() {
		return "", fmt.Errorf("read back %s on %s: %d %s %v, want 200", name, issue, res.status, trunc(res.body), res.err)
	}
	var rows []servedArtifact
	if err := json.Unmarshal(res.body, &rows); err != nil {
		return "", fmt.Errorf("read back %s on %s: %w", name, issue, err)
	}
	for _, row := range rows {
		if row.Name == name && row.ID != "" {
			return row.ID, nil
		}
	}
	return "", fmt.Errorf("read back %s on %s: the landed write made no document of that name in %s", name, issue, trunc(res.body))
}

func writeRefSources(ctx context.Context, a *api, p refPlan) (issues, cites int, err error) {
	start := time.Now()
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(refWorkers)
	for _, key := range p.lga {
		cited := p.sources[key]
		if len(cited) == 0 {
			continue
		}
		issues++
		cites += len(cited)
		g.Go(func() error {
			var b strings.Builder
			b.WriteString("# References\n\nThe documents this issue builds on:\n\n")
			for _, n := range cited {
				fmt.Fprintf(&b, "- dispatch://%s/artifact/%s%d-md\n", p.targets[n].issue, refTargetPrefix, n)
			}
			body := map[string]any{"name": refSourceName, "content": b.String(), "actor": refWriter(0)}
			res := a.callRetryKeyed(gctx, "POST", "/api/v1/issues/"+key+"/artifacts", who{}, body, refSourceKey(key))
			if !res.landed() && (res.err != nil || res.status != http.StatusCreated) {
				return fmt.Errorf("write %s on %s: %d %s %v, want 201", refSourceName, key, res.status, trunc(res.body), res.err)
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return 0, 0, err
	}
	newLogger("seed-refs").Printf("wrote %s on %d of %d LGA issues, citing %d targets in %s", refSourceName, issues, len(p.lga), cites, time.Since(start).Round(time.Second))
	return issues, cites, nil
}

type refsAnswer struct {
	Members []struct {
		Artifact struct {
			Versions []struct {
				Authors json.RawMessage `json:"authors"`
			} `json:"versions"`
		} `json:"artifact"`
	} `json:"members"`
}

func runRefsShape(args []string) error {
	fs := newCommandFlagSet("refs-shape", "[flags]", `Compares the seeded LGA issues' references responses with production's shape.
Prints response sizes, version counts, author-list statistics and PASS or FAIL.
Exits 1 on a failed check. Run after stack.sh reset, with Dispatch running.
The stack and seed default to $LOADTEST_ROOT.`)
	var f refsFlags
	f.register(fs)
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	ctx := context.Background()
	a, sf, err := f.resolveRefs(ctx)
	if err != nil {
		return err
	}
	return refsShape(ctx, a, sf)
}

func refsShape(ctx context.Context, a *api, sf seedFile) error {
	var members, rows, bodyBytes []float64
	distinct, sumRows, sumAuthorBytes := 0.0, 0.0, 0.0
	for _, is := range sf.Issues {
		if is.Project != "LGA" {
			continue
		}
		res := a.callRetry(ctx, "GET", "/api/v1/issues/"+is.Key+"/references", who{}, nil)
		if !res.ok() {
			return fmt.Errorf("references of %s: %d %s %v", is.Key, res.status, trunc(res.body), res.err)
		}
		var answer refsAnswer
		if err := json.Unmarshal(res.body, &answer); err != nil {
			return fmt.Errorf("references of %s: %w", is.Key, err)
		}
		seen := map[string]bool{}
		r, ab := 0, 0
		for _, m := range answer.Members {
			for _, v := range m.Artifact.Versions {
				authors, _ := json.Marshal(v.Authors)
				seen[string(authors)] = true
				ab += len(authors)
				r++
			}
		}
		members = append(members, float64(len(answer.Members)))
		rows = append(rows, float64(r))
		bodyBytes = append(bodyBytes, float64(len(res.body)))
		distinct += float64(len(seen))
		sumRows += float64(r)
		sumAuthorBytes += float64(ab)
	}
	if len(rows) == 0 {
		return errors.New("the seed holds no LGA issue")
	}
	meanRows := refMean(rows)
	share := distinct / sumRows
	perRow := sumAuthorBytes / sumRows
	fmt.Printf("issues %d (LGA), empty %d\n", len(rows), refCountZero(members))
	fmt.Printf("%-16s %10s %10s %10s %12s\n", "per issue", "p50", "p90", "max", "mean")
	for _, s := range []struct {
		name string
		v    []float64
	}{{"members", members}, {"version rows", rows}, {"response bytes", bodyBytes}} {
		st := mkStat(s.v)
		fmt.Printf("%-16s %10.0f %10.0f %10.0f %12.1f\n", s.name, st.P50, st.P90, st.Max, refMean(s.v))
	}
	fmt.Printf("distinct author lists / version rows: %.4f (sum over issues of distinct per issue / rows)\n", share)
	fmt.Printf("author bytes per row: %.1f\n", perRow)
	ok := refWithin(meanRows, refProdRows, refShapeBand) && share >= refDistinctLow && share <= refDistinctHigh && refWithin(perRow, refAuthorBytes, refShapeBand)
	fmt.Printf("shape check: mean rows %.0f vs %d (±%.0f%%), distinct share %.4f in [%.2f,%.2f], author bytes/row %.1f vs %d (±%.0f%%): %s\n",
		meanRows, refProdRows, refShapeBand*100, share, refDistinctLow, refDistinctHigh, perRow, refAuthorBytes, refShapeBand*100,
		map[bool]string{true: "PASS", false: "FAIL"}[ok])
	if !ok {
		return errors.New("the references answers do not have production's shape")
	}
	return nil
}

func runRefsFetch(args []string) error {
	fs := newCommandFlagSet("refs-fetch", "-out <file> [flags]", `Writes one TSV row per seeded issue: key, HTTP status, ETag, body SHA-256 and byte count.
Run after stack.sh reset, with Dispatch running. The stack and seed default to $LOADTEST_ROOT.`)
	var f refsFlags
	f.register(fs)
	out := fs.String("out", "", "output TSV: key, status, ETag, body sha256, bytes")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *out == "" {
		return errors.New("-out is required: the TSV of every issue's references answer")
	}
	ctx := context.Background()
	a, sf, err := f.resolveRefs(ctx)
	if err != nil {
		return err
	}
	return refsFetch(ctx, a, sf, *out)
}

func refsFetch(ctx context.Context, a *api, sf seedFile, out string) error {
	keys := make([]string, 0, len(sf.Issues))
	for _, is := range sf.Issues {
		keys = append(keys, is.Key)
	}
	sort.Strings(keys)
	var tsv strings.Builder
	nonEmpty, notOK, total := 0, 0, 0
	for _, key := range keys {
		res := a.call(ctx, "GET", "/api/v1/issues/"+key+"/references", who{}, nil)
		if res.err != nil {
			return fmt.Errorf("references of %s: %w", key, res.err)
		}
		sum := sha256.Sum256(res.body)
		fmt.Fprintf(&tsv, "%s\t%d\t%s\t%s\t%d\n", key, res.status, res.etag, hex.EncodeToString(sum[:]), len(res.body))
		total += len(res.body)
		switch {
		case res.status != http.StatusOK:
			notOK++
		case !bytes.HasPrefix(res.body, []byte(`{"members":[]`)):
			nonEmpty++
		}
	}
	if err := os.WriteFile(out, []byte(tsv.String()), 0o644); err != nil {
		return err
	}
	fmt.Printf("fetched %d issues, %d with members, %d not 200, %d bytes in all -> %s\n", len(keys), nonEmpty, notOK, total, out)
	return nil
}

func refMean(v []float64) float64 {
	t := 0.0
	for _, x := range v {
		t += x
	}
	return t / float64(len(v))
}

func refCountZero(v []float64) int {
	n := 0
	for _, x := range v {
		if x == 0 {
			n++
		}
	}
	return n
}

func refWithin(v, want, frac float64) bool { return v >= want*(1-frac) && v <= want*(1+frac) }

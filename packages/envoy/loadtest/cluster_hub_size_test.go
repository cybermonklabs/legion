package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	gotypes "go/types"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/gosource"
	"github.com/sjawhar/envoy/topology"
)

// copyHubSizeExceptions are the copy hub's sizes that do not follow production's rule (infra/gcp
// hubSizing), by production's input, each with its reason. maxFileStoreGb follows the rule
// (TestTheCopysHubFileStoreHoldsTheTopologysStreams), so it is no exception.
var copyHubSizeExceptions = map[string]string{
	"diskSizeGb": "the copy's claims hold the run's own writes, not production's retention, for which production's claim is ⌈maxFileStoreGb / 0.9⌉. " +
		"At multiple 1 the topology's measured loads write revision 84.73/s × 11,652 B, workflow_job 27.01/s × 10,615 B and workflow_run 3.10/s × 24,963 B, 1,351,454 B/s rounded up; " +
		"a run writes them at --background-multiple M over its pre-window phase T and at --rate-multiple R over the window's 30 s warm-up and its --duration W, " +
		"so cluster.sh sizes each claim ⌈1,351,454 × (R × (30 + W) + M × T) / 0.8⌉ bytes in whole GiB under the store watch's 80% stop line, " +
		"never below 20 GiB for NATS's own state, the KV buckets and the Raft logs; up alone makes the 114 GiB default (R = M = 10, T = W = 1 h: 91.0 GiB of writes); " +
		"tenfold sizes the claims from its own inputs, up refuses claims the namespace's quota cannot hold beside the Postgres claim, " +
		"and replay-mix refuses a run its copy's claims cannot hold. " +
		"With max_file_store above the claim the disk can fill before a stream's limit holds, so the store watch stops the run, naming the pod, its use and its claim, once a claim passes 80%",
}

// copyHubRunMultiple and copyHubRunSeconds are the run the default hub claim, the claim of up alone,
// holds: tenfold at --rate-multiple 10 and --background-multiple 10, over a pre-window phase of an
// hour, the window's 30 s warm-up and a window of an hour.
const (
	copyHubRunMultiple = 10
	copyHubRunSeconds  = 3600 + 30 + 3600
)

// copyHubStopShare is the store watch's stop line, the share of a claim past which it stops the run
// (cluster.sh's HUB_STORE_STOP_PCT).
var copyHubStopShare = big.NewRat(4, 5)

var (
	hubMaxFileStore = regexp.MustCompile(`(?m)^\s+"max_file_store": ([0-9]+)Gi,$`)
	hubReplicas     = regexp.MustCompile(`(?m)^kind: StatefulSet\n(?:.*\n)*?  replicas: ([0-9]+)$`)
)

// clusterShInt is cluster.sh's whole-number setting NAME, as its own line `NAME=N` sets it.
func clusterShInt(t *testing.T, script []byte, name string) int64 {
	t.Helper()
	m := regexp.MustCompile(`(?m)^` + name + `=([0-9]+)$`).FindSubmatch(script)
	if m == nil {
		t.Fatalf("cluster.sh sets no %s=N", name)
	}
	n, err := strconv.ParseInt(string(m[1]), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// copyHub is the copy hub as manifests/nats.yaml renders it, JetStream's max_file_store in GiB and
// its pods, and the default claim cluster.sh fills each pod's claim with (HUB_CLAIM_DEFAULT_GI),
// since the render leaves the claim to cluster.sh (__NATS_CLAIM__).
func copyHub(t *testing.T) (store, claim, pods int64) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("cluster", "manifests", "nats.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		re   *regexp.Regexp
		into *int64
		what string
	}{{hubMaxFileStore, &store, "a max_file_store in Gi"}, {hubReplicas, &pods, "a StatefulSet's replicas"}} {
		m := v.re.FindSubmatch(body)
		if m == nil {
			t.Fatalf("manifests/nats.yaml renders no %s", v.what)
		}
		if *v.into, err = strconv.ParseInt(string(m[1]), 10, 64); err != nil {
			t.Fatal(err)
		}
	}
	if !regexp.MustCompile(`(?m)^\s+storage: __NATS_CLAIM__$`).Match(body) {
		t.Fatal("manifests/nats.yaml renders no claim of __NATS_CLAIM__, which cluster.sh fills with each run's hub claim")
	}
	script, err := os.ReadFile(filepath.Join("cluster", "cluster.sh"))
	if err != nil {
		t.Fatal(err)
	}
	return store, clusterShInt(t, script, "HUB_CLAIM_DEFAULT_GI"), pods
}

// productionHubStoreRule is production's file store rule (infra/gcp clusteredHubStoreBytes): a
// stream of byte limit L takes L, the Raft log's headroom on L and the KV buckets' budget. It reads
// the headroom and the budget from infra/gcp, so a change of either there moves the copy's need.
func productionHubStoreRule(t *testing.T) (headroom, kv *big.Rat) {
	t.Helper()
	path := filepath.Join("..", "infra", "gcp", "clusteredhub.go")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	file, err := gosource.ParseFile(fset, path, src)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]*big.Rat{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if (name.Name == "clusteredHubRaftHeadroom" || name.Name == "clusteredHubKVBytes") && i < len(vs.Values) {
					values[name.Name] = ratOf(t, fset, src, vs.Values[i])
				}
			}
		}
	}
	headroom, kv = values["clusteredHubRaftHeadroom"], values["clusteredHubKVBytes"]
	if headroom == nil || kv == nil {
		t.Fatalf("%s declares no clusteredHubRaftHeadroom or no clusteredHubKVBytes, the two numbers of production's file store rule", path)
	}
	return headroom, kv
}

// ratOf is the big.Rat expr makes, big.NewRat(a, b) or new(big.Rat).SetInt64(n), each argument a
// constant expression.
func ratOf(t *testing.T, fset *token.FileSet, src []byte, expr ast.Expr) *big.Rat {
	t.Helper()
	if call, ok := expr.(*ast.CallExpr); ok {
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
			switch {
			case sel.Sel.Name == "NewRat" && len(call.Args) == 2:
				return big.NewRat(constantInt(t, fset, src, call.Args[0]), constantInt(t, fset, src, call.Args[1]))
			case sel.Sel.Name == "SetInt64" && len(call.Args) == 1:
				return new(big.Rat).SetInt64(constantInt(t, fset, src, call.Args[0]))
			}
		}
	}
	t.Fatalf("%s is neither big.NewRat nor SetInt64 of constants, which is all this test reads", fset.Position(expr.Pos()))
	return nil
}

// constantInt is the integer constant expression expr, as Go evaluates it.
func constantInt(t *testing.T, fset *token.FileSet, src []byte, expr ast.Expr) int64 {
	t.Helper()
	text := string(src[fset.Position(expr.Pos()).Offset:fset.Position(expr.End()).Offset])
	tv, err := gotypes.Eval(fset, nil, token.NoPos, text)
	if err != nil || tv.Value == nil || tv.Value.Kind() != constant.Int {
		t.Fatalf("%s, %q, is no integer constant: %v", fset.Position(expr.Pos()), text, err)
	}
	n, exact := constant.Int64Val(tv.Value)
	if !exact {
		t.Fatalf("%s, %q, is past an int64", fset.Position(expr.Pos()), text)
	}
	return n
}

// topologyFileLimits is L, the byte limits of the topology's rows on file storage summed: each
// stream's and each bucket's that has one. A bucket with none sits in the KV buckets' budget; a
// stream with none is refused, since no file store holds it to a limit.
func topologyFileLimits(t *testing.T) *big.Rat {
	t.Helper()
	total := new(big.Rat)
	for _, s := range topology.Declared() {
		c := s.Config()
		if c.Storage != natsgo.FileStorage {
			continue
		}
		switch {
		case c.MaxBytes > 0:
			total.Add(total, new(big.Rat).SetInt64(c.MaxBytes))
		case s.Stream != nil:
			t.Errorf("the topology's stream %s has no byte limit, so no file store holds it to production's rule", s.Name())
		}
	}
	return total
}

var gibibyte = big.NewRat(1<<30, 1)

// ceilGi is bytes in whole GiB, rounded up.
func ceilGi(bytes *big.Rat) int64 {
	q := new(big.Rat).Quo(bytes, gibibyte)
	n := new(big.Int).Quo(q.Num(), q.Denom())
	if new(big.Rat).SetInt(n).Cmp(q) < 0 {
		n.Add(n, big.NewInt(1))
	}
	return n.Int64()
}

// TestTheCopysHubFileStoreHoldsTheTopologysStreams: the copy hub's max_file_store is at least what
// production's rule gives the topology's streams on file storage at their byte limits, the streams
// the copy's listener and Dispatch make: S = L + the Raft log's headroom on L + the KV buckets'
// budget. JetStream reserves each stream's limit on every replica against max_file_store, so a
// store below S refuses a stream's placement for want of storage, which production's does not.
func TestTheCopysHubFileStoreHoldsTheTopologysStreams(t *testing.T) {
	t.Parallel()
	headroom, kv := productionHubStoreRule(t)
	limits := topologyFileLimits(t)
	need := new(big.Rat).Mul(limits, new(big.Rat).Add(big.NewRat(1, 1), headroom))
	need.Add(need, kv)
	needGi := ceilGi(need)
	store, _, _ := copyHub(t)
	if store < needGi {
		t.Errorf("manifests/nats.yaml's max_file_store is %dGi, %dGi short of the %dGi production's rule gives the topology's streams on file storage: "+
			"%s GiB of byte limits, the Raft log's %s of them and the KV buckets' %s GiB; set config.jetstream.fileStore.maxSize in cluster/nats-values.yaml and render it again (render-nats.sh)",
			store, needGi-store, needGi, new(big.Rat).Quo(limits, gibibyte).FloatString(2), headroom.FloatString(2), new(big.Rat).Quo(kv, gibibyte).FloatString(2))
	}
}

// TestTheCopysHubClaimsHoldARunAtTenTimes: cluster.sh sizes each run's hub claims, a named exception
// (copyHubSizeExceptions), from the topology's measured loads at multiple 1 (HUB_WRITE_BYTES_PER_SECOND,
// each load's rate times its size, rounded up) and the window's warm-up (HUB_WARMUP_SECONDS, the
// -warmup replay-mix gives loadgen run); its default claim, up alone's, holds the run of
// copyHubRunMultiple over copyHubRunSeconds under the store watch's stop line; and that default is
// not production's ⌈max_file_store / 0.9⌉, or the exception names nothing.
func TestTheCopysHubClaimsHoldARunAtTenTimes(t *testing.T) {
	t.Parallel()
	perSecond := new(big.Rat)
	for _, s := range topology.Declared() {
		if s.Limit == nil {
			continue
		}
		for _, l := range s.Limit.Loads {
			rate, rateOK := new(big.Rat).SetString(l.Rate.Value)
			size, sizeOK := new(big.Rat).SetString(l.Size.Value)
			if !rateOK || !sizeOK {
				t.Fatalf("%s's load %s has a rate %q or a size %q that is no number", s.Name(), l.Kind, l.Rate.Value, l.Size.Value)
			}
			perSecond.Add(perSecond, rate.Mul(rate, size))
		}
	}
	script, err := os.ReadFile(filepath.Join("cluster", "cluster.sh"))
	if err != nil {
		t.Fatal(err)
	}
	ceilPerSecond := new(big.Int).Quo(perSecond.Num(), perSecond.Denom())
	if new(big.Rat).SetInt(ceilPerSecond).Cmp(perSecond) < 0 {
		ceilPerSecond.Add(ceilPerSecond, big.NewInt(1))
	}
	if got := clusterShInt(t, script, "HUB_WRITE_BYTES_PER_SECOND"); got != ceilPerSecond.Int64() {
		t.Errorf("cluster.sh's HUB_WRITE_BYTES_PER_SECOND is %d, not the topology's measured loads at multiple 1, %s B/s rounded up, %d", got, perSecond.FloatString(2), ceilPerSecond)
	}
	if warm := clusterShInt(t, script, "HUB_WARMUP_SECONDS"); !strings.Contains(string(script), `warmup=${OPT[warmup]:-${HUB_WARMUP_SECONDS}s}`) ||
		!strings.Contains(string(script), `-warmup "$warmup" ${warmup_end[@]+"${warmup_end[@]}"} -grace 20s`) {
		t.Errorf("cluster.sh's HUB_WARMUP_SECONDS is %d, and replay-mix's loadgen run does not take it as -warmup where --warmup is not given", warm)
	}
	writes := new(big.Rat).Mul(perSecond, big.NewRat(copyHubRunMultiple*copyHubRunSeconds, 1))
	needGi := ceilGi(new(big.Rat).Quo(writes, copyHubStopShare))
	store, claim, _ := copyHub(t)
	if claim < needGi {
		t.Errorf("cluster.sh's default hub claim is %dGi, %dGi short of the %dGi a run writes at %d times (%s B/s at multiple 1 over %d s, %s GiB) under the store watch's %s stop line: raise HUB_CLAIM_DEFAULT_GI",
			claim, needGi-claim, needGi, copyHubRunMultiple, perSecond.FloatString(0), copyHubRunSeconds, new(big.Rat).Quo(writes, gibibyte).FloatString(2), copyHubStopShare.FloatString(2))
	}
	if _, ok := copyHubSizeExceptions["diskSizeGb"]; !ok {
		t.Error("copyHubSizeExceptions names no diskSizeGb, the hub claim the copy sizes apart from production's rule")
	}
	if production := (store*10 + 8) / 9; claim == production {
		t.Errorf("the default hub claim is production's %dGi, ⌈max_file_store / 0.9⌉, so copyHubSizeExceptions names a size the copy does not set apart", production)
	}
}

// TestTheStoreWatchReadsEachHubPodAtTheClaimsStopLine: cluster.sh's store watch reads each pod of
// the hub manifests/nats.yaml renders, the pods the judge's hub_store lines name, and stops the run
// past the stop line the claims are sized under.
func TestTheStoreWatchReadsEachHubPodAtTheClaimsStopLine(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile(filepath.Join("cluster", "cluster.sh"))
	if err != nil {
		t.Fatal(err)
	}
	_, _, pods := copyHub(t)
	want := make([]string, pods)
	for i := range want {
		want[i] = fmt.Sprintf("nats-%d", i)
	}
	if got := regexp.MustCompile(`(?m)^HUB_PODS=\((.*)\)$`).FindSubmatch(script); got == nil || string(got[1]) != strings.Join(want, " ") {
		t.Errorf("cluster.sh's HUB_PODS is %q, not the %d pods of manifests/nats.yaml's StatefulSet, %v", got, pods, want)
	}
	if !slices.Equal(hubStorePods, want) {
		t.Errorf("the judge's hub_store lines name %v, not the %d pods of manifests/nats.yaml's StatefulSet, %v", hubStorePods, pods, want)
	}
	pct := new(big.Rat).Mul(copyHubStopShare, big.NewRat(100, 1))
	if got := regexp.MustCompile(`(?m)^HUB_STORE_STOP_PCT=([0-9]+)$`).FindSubmatch(script); got == nil || string(got[1]) != pct.RatString() {
		t.Errorf("cluster.sh's HUB_STORE_STOP_PCT is %q, not the %s%% stop line the hub claims are sized under", got, pct.RatString())
	}
}

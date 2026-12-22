// Package buildjob renders one Kubernetes Job for a model's exhaustive or inductive stage.
package buildjob

import (
	"fmt"
	"maps"
	"math"
	"math/big"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

const Image = "docker.io/library/debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e"

// Instructions tells how to run stage, which needs a Java runtime, of model at depth.
func Instructions(model, depth, stage string) string {
	checker := "TLC"
	if stage == "inductive" {
		checker = "Apalache"
	}
	return stage + " runs " + checker + " on a Java runtime, with MODELS_JAVA=1, only in CI or in a build Job: " +
		"go -C tools run ./models/cmd/models job " + model + " --depth " + depth + " --stage " + stage + " --image " + Image +
		` | kubectl -n <the build namespace> create -f - (see "Build Jobs" in tests/models/README.md for placement options)`
}

// Options are a Job's settings. Stage is exhaustive or inductive.
type Options struct {
	Depth, Stage, Image, Commit, RuntimeClass string
	NodeSelector, Labels                      map[string]string
}

func script(stage string) string {
	return `apt-get update
apt-get install -y --no-install-recommends python3 python3-yaml git curl ca-certificates patch jq
git init -q repo
cd repo
git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$1"
git checkout -q --detach FETCH_HEAD
GITHUB_ENV=/scratch/go.env GITHUB_PATH=/scratch/go.path RUNNER_TEMP=/scratch bash .github/scripts/go-install-archive.sh tools/go.mod
set -a; . /scratch/go.env; set +a
export PATH="$(cat /scratch/go.path):$PATH" GOWORK=off
go -C tools build -o /scratch/models ./models/cmd/models
exec /scratch/models run "$2" --depth "$3" --stage ` + stage + ` --jobs 1`
}

type object = map[string]any

// Manifest returns a batch/v1 Job whose deadline gives the run worst, the end of its checks at
// their bounds, and 1,800 s of setup. The caller has validated the model and depth.
func Manifest(model manifest.Model, worst time.Duration, o Options) map[string]any {
	deadline := 1800 + int64((worst+time.Second-1)/time.Second)
	// Exhaustive checks run TLC beside a persistent transpile server even with --jobs 1.
	// Keep the existing allowance for startup and for the largest configured JVM, and
	// raise the exhaustive Job to the fit rule's serial peak plus 1 GiB when needed.
	d := model.Depths[o.Depth]
	cpu, heap := "1", new(big.Int)
	if o.Stage == "exhaustive" {
		cpu, heap = d.Exhaustive.Workers.String(), heapMiB(d.Exhaustive.Heap)
	}
	if d.Inductive != nil && heapMiB(d.Inductive.Heap).Cmp(heap) > 0 {
		heap = heapMiB(d.Inductive.Heap)
	}
	memory := heap.Add(heap, big.NewInt(2049))
	if o.Stage == "exhaustive" {
		fit := manifest.FitAt(model, o.Depth, "", manifest.HostedRunner, 1)
		fitMiB, _ := big.NewFloat(math.Ceil((fit.HeapGiB + 1) * 1024)).Int(nil)
		if fitMiB != nil && fitMiB.Cmp(memory) > 0 {
			memory = fitMiB
		}
	}
	resources := map[string]string{"cpu": cpu, "memory": memory.String() + "Mi"}
	container := object{
		"name": "models", "image": o.Image, "workingDir": "/scratch",
		"env":          []object{{"name": "MODELS_JAVA", "value": "1"}, {"name": "TMPDIR", "value": "/scratch"}},
		"volumeMounts": []object{{"name": "scratch", "mountPath": "/scratch"}},
		"resources":    object{"requests": resources, "limits": resources},
		"command":      []string{"sh", "-ec", script(o.Stage), "models"},
		"args":         []string{o.Commit, model.ID, o.Depth},
	}
	pod := object{
		"activeDeadlineSeconds": deadline, "restartPolicy": "Never", "automountServiceAccountToken": false,
		"terminationGracePeriodSeconds": 30, "containers": []object{container},
		"volumes": []object{{"name": "scratch", "emptyDir": object{}}},
	}
	if len(o.NodeSelector) != 0 {
		pod["nodeSelector"] = o.NodeSelector
	}
	if o.RuntimeClass != "" {
		pod["runtimeClassName"] = o.RuntimeClass
	}
	labels := map[string]string{"app.kubernetes.io/name": "formal-model"}
	maps.Copy(labels, o.Labels)
	return object{
		"apiVersion": "batch/v1", "kind": "Job", "metadata": object{"generateName": "model-" + model.ID[:min(len(model.ID), 45)] + "-"},
		"spec": object{"backoffLimit": 0, "activeDeadlineSeconds": deadline, "ttlSecondsAfterFinished": 86400,
			"template": object{"metadata": object{"labels": labels}, "spec": pod}},
	}
}

func heapMiB(heap string) *big.Int {
	last := len(heap) - 1
	mib, _ := new(big.Int).SetString(heap[:last], 10)
	switch strings.ToLower(heap[last:]) {
	case "g":
		mib.Lsh(mib, 10)
	case "k":
		mib.Rsh(mib, 10)
	}
	return mib
}

// ParsePlacement accepts repeatable KEY=VALUE flags, with the last value for each key winning.
func ParsePlacement(entries []string) (map[string]string, error) {
	values := make(map[string]string, len(entries))
	for _, entry := range entries {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			return nil, fmt.Errorf("expected KEY=VALUE, got %q", entry)
		}
		values[key] = value
	}
	return values, nil
}

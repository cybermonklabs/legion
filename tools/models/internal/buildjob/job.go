// Package buildjob renders one Kubernetes Job for a model's exhaustive stage.
package buildjob

import (
	"fmt"
	"maps"
	"math/big"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

const Image = "docker.io/library/debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e"

// Instructions is the Build Jobs recipe of tests/models/README.md on one line. It renders the
// manifest to a file before kubectl starts, because a pipe would start kubectl even when job
// refuses its labels.
func Instructions(model, depth string) string {
	return "exhaustive runs TLC on a Java runtime only in CI or in a build Job: " +
		`( manifest=$(mktemp "${TMPDIR:-/tmp}/model-job.XXXXXX") && trap 'rm -f -- "$manifest"' EXIT && ` +
		"go -C tools run ./models/cmd/models job " + model + " --depth " + depth + " --stage exhaustive --image " + Image +
		" --label 'owner=<owner>' --label 'project=<project>'" +
		` > "$manifest" && kubectl -n '<the build namespace>' create -f "$manifest" )` +
		` (see "Build Jobs" in tests/models/README.md for placement options)`
}

type Options struct {
	Depth, Image, Commit, RuntimeClass string
	NodeSelector, Labels               map[string]string
}

const script = `apt-get update
apt-get install -y --no-install-recommends python3 python3-yaml git curl ca-certificates patch jq
git init -q repo
cd repo
git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$1"
git checkout -q --detach FETCH_HEAD
GITHUB_ENV=/scratch/go.env GITHUB_PATH=/scratch/go.path RUNNER_TEMP=/scratch bash .github/scripts/go-install-archive.sh tools/go.mod
set -a; . /scratch/go.env; set +a
export PATH="$(cat /scratch/go.path):$PATH" GOWORK=off
go -C tools build -o /scratch/models ./models/cmd/models
exec /scratch/models run "$2" --depth "$3" --stage exhaustive --jobs 1`

type object = map[string]any

// Manifest returns a batch/v1 Job with o.Labels on its metadata and pod template.
// The caller has validated the model, depth, owner and project.
func Manifest(model manifest.Model, budget *big.Int, o Options) map[string]any {
	seconds, remainder := new(big.Int), new(big.Int)
	seconds.QuoRem(budget, big.NewInt(int64(time.Second)), remainder)
	deadline := 1800 + seconds.Int64()
	if remainder.Sign() != 0 {
		deadline++
	}
	bounds := model.Depths[o.Depth].Exhaustive
	resources := map[string]string{"cpu": bounds.Workers.String(), "memory": memory(bounds.Heap)}
	container := object{
		"name": "models", "image": o.Image, "workingDir": "/scratch",
		"env":          []object{{"name": "MODELS_JAVA", "value": "1"}, {"name": "TMPDIR", "value": "/scratch"}},
		"volumeMounts": []object{{"name": "scratch", "mountPath": "/scratch"}},
		"resources":    object{"requests": resources, "limits": resources},
		"command":      []string{"sh", "-ec", script, "models"},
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
		"apiVersion": "batch/v1", "kind": "Job", "metadata": object{"generateName": "model-" + model.ID[:min(len(model.ID), 45)] + "-", "labels": labels},
		"spec": object{"backoffLimit": 0, "activeDeadlineSeconds": deadline, "ttlSecondsAfterFinished": 86400,
			"template": object{"metadata": object{"labels": labels}, "spec": pod}},
	}
}

func memory(heap string) string {
	last := len(heap) - 1
	mib, _ := new(big.Int).SetString(heap[:last], 10)
	switch strings.ToLower(heap[last:]) {
	case "g":
		mib.Lsh(mib, 10)
	case "k":
		mib.Rsh(mib, 10)
	}
	return mib.Add(mib, big.NewInt(2049)).String() + "Mi"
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

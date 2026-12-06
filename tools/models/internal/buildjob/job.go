// Package buildjob renders the Kubernetes Jobs of a model's exhaustive stage: one Job for the
// stage, or a List of one Job for each of its rows.
package buildjob

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"math/big"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
)

const Image = "docker.io/library/debian:bookworm-slim@sha256:e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e"

func Instructions(model, depth string) string {
	return "exhaustive runs TLC on a Java runtime only in CI or in a build Job: " +
		"go -C tools run ./models/cmd/models job " + model + " --depth " + depth + " --stage exhaustive --image " + Image +
		` | kubectl -n <the build namespace> create -f - (see "Build Jobs" in tests/models/README.md for placement options)`
}

type Options struct {
	Depth, Image, Commit, RuntimeClass string
	ServiceAccount, EphemeralStorage   string
	NodeSelector, Labels               map[string]string
	// CheckpointBucket is the bucket each row keeps its outcome and checkpoints in, under
	// CheckpointPrefix, mounted with CheckpointMountOptions besides the row's own directory.
	CheckpointBucket, CheckpointPrefix string
	CheckpointMountOptions             []string
	// RecordStart prefixes row bootstrap with durable invocation evidence in the mounted store.
	// Only scheduled Jobs enable it; manual Job scripts keep their existing defaults.
	RecordStart bool
}

// setup installs the packages, fetches the commit ($1), installs its Go and builds the command.
const setup = `apt-get update
apt-get install -y --no-install-recommends python3 python3-yaml git curl ca-certificates patch jq
git init -q repo
cd repo
git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$1"
git checkout -q --detach FETCH_HEAD
GITHUB_ENV=/scratch/go.env GITHUB_PATH=/scratch/go.path RUNNER_TEMP=/scratch bash .github/scripts/go-install-archive.sh tools/go.mod
set -a; . /scratch/go.env; set +a
export PATH="$(cat /scratch/go.path):$PATH" GOWORK=off
go -C tools build -o /scratch/models ./models/cmd/models`

const script = setup + `
exec /scratch/models run "$2" --depth "$3" --stage exhaustive --jobs 1`

// rowScript runs the row its arguments after the commit select.
const rowScript = setup + `
shift
exec /scratch/models run "$@"`

// continuingScript runs a row that continues, telling the run when its Job ends: seconds after the
// script began, which is the Job's deadline less startAllowance.
func continuingScript(seconds int64) string {
	return "started=$(date +%s)\n" + rowScript + ` --deadline "$((started + ` + strconv.FormatInt(seconds, 10) + `))"`
}

// startAllowance is the time a Job may take to start its container, which its deadline counts and
// its script cannot see.
const startAllowance = 600 * time.Second

// CheckpointDir is where a Job mounts its row's outcome and checkpoints.
const CheckpointDir = "/checkpoints"

type object = map[string]any

// deadline is the setup allowance and a bound, rounded up to a whole second.
func deadline(bound *big.Int) int64 {
	seconds, remainder := new(big.Int), new(big.Int)
	seconds.QuoRem(bound, big.NewInt(int64(time.Second)), remainder)
	d := int64(manifest.JobSetup/time.Second) + seconds.Int64()
	if remainder.Sign() != 0 {
		d++
	}
	return d
}

// Manifest returns a batch/v1 Job that runs the model's exhaustive stage. The caller has validated
// the model and depth.
func Manifest(model manifest.Model, budget *big.Int, o Options) map[string]any {
	bounds := model.Depths[o.Depth].Exhaustive
	return job(model, o, bounds.Heap, deadline(budget), script, []string{o.Commit, model.ID, o.Depth}, nil)
}

// List returns a v1 List of one batch/v1 Job for each of rows, each of which runs that row alone
// (run --row), within the setup allowance and the row's own bound, at the row's heap. With a
// checkpoint bucket, every row mounts its directory under the prefix, model and commit. A row
// whose bound passes a Job's limit runs to that limit and continues its TLC checks from their
// checkpoints there: the same List printed again, or the row's Job, continues it.
func List(model manifest.Model, rows []manifest.Row, o Options) (map[string]any, error) {
	if o.RecordStart && o.CheckpointBucket == "" {
		return nil, fmt.Errorf("recording invocation starts requires a checkpoint bucket")
	}
	items := make([]any, 0, len(rows))
	limit := int64(manifest.JobLimit / time.Second)
	for _, r := range rows {
		args := []string{o.Commit, model.ID, "--depth", o.Depth, "--row", r.Name}
		for _, stage := range r.Stages() {
			args = append(args, "--stage", stage)
		}
		args = append(args, "--jobs", "1")
		d, run := deadline(r.Bound), rowScript
		var store *checkpoints
		if d > limit {
			if !r.Continues {
				return nil, fmt.Errorf("row %s needs a Job of %ds, past the %ds limit, and cannot continue", r.Name, d, limit)
			}
			if o.CheckpointBucket == "" {
				return nil, fmt.Errorf("row %s needs %ds, past a Job's %ds, so it continues from TLC's checkpoints in the build bucket: name the bucket with --checkpoint-bucket", r.Name, d, limit)
			}
			d, run = limit, continuingScript(limit-int64(startAllowance/time.Second))
		}
		if o.CheckpointBucket != "" {
			args = append(args, "--checkpoint-dir", CheckpointDir)
			store = &checkpoints{bucket: o.CheckpointBucket, dir: path.Join(o.CheckpointPrefix, model.ID, o.Commit, Slug(r.Name)), options: o.CheckpointMountOptions}
		}
		if o.RecordStart {
			run = startScript(model.ID, o.Depth, r.Name, o.Commit) + run
		}
		j := job(model, o, r.Heap, d, run, args, store)
		j["metadata"].(object)["annotations"] = map[string]string{"formal-model/row": r.Name, "formal-model/commit": o.Commit}
		j["metadata"].(object)["labels"] = map[string]string{
			"app.kubernetes.io/name": "formal-model", "formal-model/model": model.ID,
			"formal-model/commit": o.Commit[:min(len(o.Commit), 40)], "formal-model/row": Slug(r.Name),
		}
		template := j["spec"].(object)["template"].(object)["metadata"].(object)
		template["labels"].(map[string]string)["formal-model/row"] = Slug(r.Name)
		template["labels"].(map[string]string)["formal-model/model"] = model.ID
		template["labels"].(map[string]string)["formal-model/commit"] = o.Commit[:min(len(o.Commit), 40)]
		annotations := map[string]string{"formal-model/row": r.Name}
		if store != nil {
			// The GKE Cloud Storage FUSE driver mounts a pod's bucket through a sidecar that this
			// annotation asks for.
			annotations["gke-gcsfuse/volumes"] = "true"
		}
		template["annotations"] = annotations
		items = append(items, j)
	}
	return object{"apiVersion": "v1", "kind": "List", "items": items}, nil
}

// checkpoints is the bucket directory a row's Job mounts at CheckpointDir.
type checkpoints struct {
	bucket, dir string
	options     []string
}

func job(model manifest.Model, o Options, heap string, deadline int64, script string, args []string, store *checkpoints) object {
	bounds := model.Depths[o.Depth].Exhaustive
	resources := map[string]string{"cpu": bounds.Workers.String(), "memory": memory(heap)}
	if o.EphemeralStorage != "" {
		resources["ephemeral-storage"] = o.EphemeralStorage
	}
	mounts := []object{{"name": "scratch", "mountPath": "/scratch"}}
	volumes := []object{{"name": "scratch", "emptyDir": object{}}}
	if store != nil {
		mounts = append(mounts, object{"name": "checkpoints", "mountPath": CheckpointDir})
		volumes = append(volumes, object{"name": "checkpoints", "csi": object{"driver": "gcsfuse.csi.storage.gke.io",
			"volumeAttributes": object{"bucketName": store.bucket, "mountOptions": strings.Join(append([]string{"only-dir=" + store.dir}, store.options...), ",")}}})
	}
	container := object{
		"name": "models", "image": o.Image, "workingDir": "/scratch",
		"env":          []object{{"name": "MODELS_JAVA", "value": "1"}, {"name": "TMPDIR", "value": "/scratch"}},
		"volumeMounts": mounts,
		"resources":    object{"requests": resources, "limits": resources},
		"command":      []string{"sh", "-ec", script, "models"},
		"args":         args,
	}
	pod := object{
		"activeDeadlineSeconds": deadline, "restartPolicy": "Never", "automountServiceAccountToken": false,
		"terminationGracePeriodSeconds": 30, "containers": []object{container}, "volumes": volumes,
	}
	if len(o.NodeSelector) != 0 {
		pod["nodeSelector"] = o.NodeSelector
	}
	if o.RuntimeClass != "" {
		pod["runtimeClassName"] = o.RuntimeClass
	}
	if o.ServiceAccount != "" {
		pod["serviceAccountName"] = o.ServiceAccount
	}
	labels := map[string]string{"app.kubernetes.io/name": "formal-model"}
	maps.Copy(labels, o.Labels)
	return object{
		"apiVersion": "batch/v1", "kind": "Job", "metadata": object{"generateName": "model-" + model.ID[:min(len(model.ID), 45)] + "-"},
		"spec": object{"backoffLimit": 0, "activeDeadlineSeconds": deadline, "ttlSecondsAfterFinished": 86400,
			"template": object{"metadata": object{"labels": labels}, "spec": pod}},
	}
}

// Slug is a row's name as a label value and a bucket directory: its letters, digits, dots,
// hyphens and underscores, each other character a hyphen, cut to 50 characters, and 8 hex digits
// of its hash, so two rows never share one.
func Slug(row string) string {
	slug := []byte(row)
	for i, c := range slug {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			slug[i] = '-'
		}
	}
	sum := sha256.Sum256([]byte(row))
	hash := hex.EncodeToString(sum[:4])
	if name := strings.Trim(string(slug[:min(len(slug), 50)]), "-._"); name != "" {
		return name + "-" + hash
	}
	return hash
}

func memory(heap string) string {
	mib := manifest.HeapBytes(heap)
	mib.Rsh(mib, 20)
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

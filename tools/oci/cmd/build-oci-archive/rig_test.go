package main

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/tools/oci/internal/ocitest"
)

// Tests in this package are serial: each sets PATH, HOME, TMPDIR and leakedVariable (t.Setenv),
// changes the working directory, and points dockerPaths at a stand-in of its own.

const (
	// nativeBuildkitImage is the image the builder of testdata/buildx-inspect-amd64.txt runs, and
	// bazel/oci/defs.bzl's BUILDKIT_IMAGE.
	nativeBuildkitImage = "ghcr.io/cybermonklabs/legion/ci@sha256:cec9f139f45e93c5c69c60f8b07cfad9f43f4ef6b6a6cd917527fea5ff2e3dea"
	// syntheticImageID is what the stand-in docker answers as the BuildKit image's Id.
	syntheticImageID = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	// baseReference is the FROM reference of the rig's one base.
	baseReference = "ghcr.io/cybermonklabs/legion/ci@sha256:1846adf22496bd711036aae8be147e57bdebbaea2e5264e3e0b5af1db187d9a4"
	// leakedVariable is set in the program's own environment, which no command it runs may get.
	leakedVariable = "LEGION_TEST_PROGRAM_ENVIRONMENT"
)

// The directory the tests start in, which holds testdata, and the programs the stand-in runs, each
// read once before any test sets PATH or changes directory.
var (
	packageDir, _ = os.Getwd()
	hostTools     = func() map[string]string {
		tools := map[string]string{}
		for _, name := range []string{"cat", "sleep"} {
			tools[name], _ = exec.LookPath(name)
		}
		return tools
	}()
)

// contextFile is one file of the rig's context tar.
type contextFile struct {
	body string
	mode int64
}

// rig is one test's world: an execroot holding the context tar, the declared Dockerfile, a base's
// OCI layout, a named context and a build argument file; the config that names them; a stand-in
// docker; an empty output directory and an empty TMPDIR. A test sets the fields, and run writes
// each file from them.
type rig struct {
	t                        *testing.T
	dir, execroot, out, meta string
	cfg                      config
	// dockerfile is the declared Dockerfile; contextFiles the context tar's files, the Dockerfile at
	// cfg.Dockerfile among them unless a test takes it out.
	dockerfile   string
	contextFiles map[string]contextFile
	// baseIndex is the base layout's index.json.
	baseIndex string
	stamp     string
	// inspect is what the stand-in's docker buildx inspect prints, and network its docker inspect
	// of the builder's container.
	inspect, network string
	// imageAbsent makes docker image inspect fail; buildFails the build fail; buildSleeps the build
	// wait 30 seconds.
	imageAbsent, buildFails, buildSleeps bool
	// built is the archive the stand-in build writes, and builtSHA256 its hash once run wrote it.
	built       []ocitest.Entry
	builtSHA256 string
}

// outcome is what one run of the program did.
type outcome struct {
	code           int
	stdout, stderr string
	elapsed        time.Duration
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{
		t: t, dir: dir, execroot: filepath.Join(dir, "execroot"),
		out:  filepath.Join(dir, "out", "app.oci.tar"),
		meta: filepath.Join(dir, "out", "app.oci.json"),
		cfg: config{
			ContextTar:      "bazel-out/k8-fastbuild/bin/pkg/app_context.tar",
			Dockerfile:      "pkg/Dockerfile",
			DockerfileInput: "pkg/Dockerfile",
			Contexts: []namedContext{
				{Name: baseReference, Path: "bazel-out/k8-fastbuild/bin/pkg/app.contexts/base", Kind: kindOCILayout},
				{Name: "fetch-mise", Path: "bazel-out/k8-fastbuild/bin/pkg/app.contexts/fetch-mise", Kind: kindDir},
			},
			BuildArgs:       map[string]string{"APP_VERSION": "1.2.3"},
			BuildArgFiles:   map[string]string{"LEGION_CONTRACT_ORDER": "bazel-out/k8-fastbuild/bin/pkg/order.txt"},
			Platform:        "linux/amd64",
			SourceDateEpoch: "0",
			BuilderImage:    nativeBuildkitImage,
			DeadlineSeconds: 60,
		},
		dockerfile: "FROM " + baseReference + "\nCOPY --from=fetch-mise --chmod=0644 mise.tar.gz /\n",
		contextFiles: map[string]contextFile{
			"pkg/main.go": {"package main\n", 0o644},
			"pkg/run.sh":  {"#!/bin/sh\n", 0o755},
		},
		baseIndex: `{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.index.v1+json","digest":"sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3","size":1}]}`,
		stamp:     "v1:20261215000000_alpha\n",
		inspect:   capture(t, "buildx-inspect-amd64.txt", "'docker' 'buildx' 'inspect' '--bootstrap'"),
		network:   "none " + syntheticImageID,
		built:     ocitest.Entries(ocitest.NewImage("app", ocitest.LayerDigest("app"))),
	}
	for _, sub := range []string{"execroot", "out", "tmp", "stubs", "responses"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	saved := dockerPaths
	dockerPaths = []string{r.path("stubs", "docker")}
	t.Cleanup(func() { dockerPaths = saved })
	return r
}

func (r *rig) path(parts ...string) string {
	return filepath.Join(append([]string{r.dir}, parts...)...)
}

// inExecroot is the absolute path of an exec path of the rig's config.
func (r *rig) inExecroot(execPath string) string { return filepath.Join(r.execroot, execPath) }

// write writes every input of the rig's config into the execroot, the config itself beside it, the
// stand-in docker and the archive its build writes.
func (r *rig) write() string {
	r.t.Helper()
	if r.cfg.DockerfileInput != "" {
		writeFile(r.t, r.inExecroot(r.cfg.DockerfileInput), r.dockerfile, 0o644)
	}
	files := map[string]contextFile{}
	for name, file := range r.contextFiles {
		files[name] = file
	}
	if _, ok := files[r.cfg.Dockerfile]; !ok {
		files[r.cfg.Dockerfile] = contextFile{r.dockerfile, 0o644}
	}
	if r.cfg.ContextTar != "" {
		writeContextTar(r.t, r.inExecroot(r.cfg.ContextTar), files)
	}
	for _, named := range r.cfg.Contexts {
		dir := r.inExecroot(named.Path)
		if named.Kind == kindOCILayout {
			writeFile(r.t, filepath.Join(dir, "oci-layout"), `{"imageLayoutVersion":"1.0.0"}`, 0o555)
			writeFile(r.t, filepath.Join(dir, "index.json"), r.baseIndex, 0o555)
			continue
		}
		writeFile(r.t, filepath.Join(dir, "mise.tar.gz"), "synthetic mise\n", 0o555)
	}
	for _, file := range r.cfg.BuildArgFiles {
		writeFile(r.t, r.inExecroot(file), r.stamp, 0o555)
	}
	data, err := json.Marshal(r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	config := r.inExecroot("bazel-out/k8-fastbuild/bin/pkg/app.buildx.json")
	writeFile(r.t, config, string(data), 0o644)
	r.builtSHA256 = ocitest.Write(r.t, r.path("responses", "built.oci.tar"), r.built)
	r.writeStandIn()
	return config
}

// run writes the rig and runs the program with args from the execroot. The program's own PATH holds
// no program, and HOME and leakedVariable are set: the stand-in refuses an environment that is not
// the one the program makes.
func (r *rig) run(args ...string) outcome {
	r.t.Helper()
	r.t.Setenv("PATH", r.path("no-programs"))
	r.t.Setenv("HOME", r.path("home"))
	r.t.Setenv(leakedVariable, "the program's own environment")
	r.t.Setenv("TMPDIR", r.path("tmp"))
	r.t.Chdir(r.execroot)
	var stdout, stderr bytes.Buffer
	start := time.Now()
	code := execute(context.Background(), args, &stdout, &stderr)
	return outcome{code: code, stdout: stdout.String(), stderr: stderr.String(), elapsed: time.Since(start)}
}

// build writes the rig and runs the build subcommand with the rig's config and outputs.
func (r *rig) build() outcome {
	r.t.Helper()
	config := r.write()
	return r.run("build", "--config", config, "--out", r.out, "--metadata", r.meta)
}

// writeStandIn writes the docker client the program finds. It records each call, refuses an
// environment that is not the program's own, and answers the five commands a build runs from the
// rig's fields; any other command fails.
func (r *rig) writeStandIn() {
	r.t.Helper()
	cat, sleep := hostTools["cat"], hostTools["sleep"]
	if cat == "" || sleep == "" {
		r.t.Fatalf("the stand-in needs cat and sleep, and the test's PATH held %v", hostTools)
	}
	responses := r.path("responses")
	writeFile(r.t, filepath.Join(responses, "buildx-inspect"), r.inspect, 0o644)
	writeFile(r.t, filepath.Join(responses, "network"), r.network+"\n", 0o644)
	flag := func(name string, set bool) {
		file := filepath.Join(responses, name)
		if set {
			writeFile(r.t, file, "", 0o644)
		} else if err := os.RemoveAll(file); err != nil {
			r.t.Fatal(err)
		}
	}
	flag("image-absent", r.imageAbsent)
	flag("build-fails", r.buildFails)
	flag("build-sleeps", r.buildSleeps)
	q := shellWord
	writeFile(r.t, r.path("stubs", "docker"), "#!/bin/sh\n"+
		"printf '%s\\n' \"docker $*\" >> "+q(filepath.Join(responses, "calls"))+"\n"+
		"[ \"$PATH\" = "+q(r.path("stubs"))+" ] || exit 81\n"+
		"[ -n \"${HOME-}\" ] && [ \"${DOCKER_CONFIG-}\" = \"$HOME\" ] || exit 82\n"+
		"case $HOME in "+q(r.path("tmp", "build-oci-archive-"))+"*) ;; *) exit 83 ;; esac\n"+
		"[ \"${BUILDX_METADATA_PROVENANCE-}\" = disabled ] || exit 84\n"+
		"[ -z \"${DOCKER_HOST+set}\" ] && [ -z \"${"+leakedVariable+"+set}\" ] || exit 85\n"+
		"case \"$1 $2\" in\n"+
		"  'image inspect') [ -e "+q(filepath.Join(responses, "image-absent"))+" ] && exit 1; echo "+syntheticImageID+"; exit 0 ;;\n"+
		"  'buildx create'|'buildx rm') exit 0 ;;\n"+
		"  'buildx inspect') exec "+q(cat)+" "+q(filepath.Join(responses, "buildx-inspect"))+" ;;\n"+
		"  'inspect --format') exec "+q(cat)+" "+q(filepath.Join(responses, "network"))+" ;;\n"+
		"  'buildx build')\n"+
		"    [ -e "+q(filepath.Join(responses, "build-fails"))+" ] && { echo 'synthetic build failure' >&2; exit 1; }\n"+
		"    [ -e "+q(filepath.Join(responses, "build-sleeps"))+" ] && "+q(sleep)+" 30\n"+
		"    for arg do\n"+
		"      case $arg in type=oci,dest=*) dest=${arg#type=oci,dest=}; dest=${dest%,rewrite-timestamp=true} ;; esac\n"+
		"    done\n"+
		"    exec "+q(cat)+" "+q(filepath.Join(responses, "built.oci.tar"))+" > \"$dest\" ;;\n"+
		"esac\n"+
		"exit 89\n", 0o755)
}

// calls are the command lines the stand-in took, in order.
func (r *rig) calls() []string {
	data, err := os.ReadFile(r.path("responses", "calls"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// call is the one call that starts with prefix, "" for none.
func (r *rig) call(prefix string) string {
	r.t.Helper()
	var found []string
	for _, call := range r.calls() {
		if strings.HasPrefix(call, prefix) {
			found = append(found, call)
		}
	}
	if len(found) > 1 {
		r.t.Fatalf("the stand-in took %q %d times: %q", prefix, len(found), found)
	}
	if len(found) == 0 {
		return ""
	}
	return found[0]
}

// requireBuilt fails the test unless the run exited 0, and returns the metadata it wrote.
func (r *rig) requireBuilt(got outcome) map[string]string {
	r.t.Helper()
	if got.code != 0 {
		r.t.Fatalf("run = %d, stderr %q; want 0", got.code, got.stderr)
	}
	data, err := os.ReadFile(r.meta)
	if err != nil {
		r.t.Fatal(err)
	}
	var metadata map[string]string
	if err := json.Unmarshal(data, &metadata); err != nil {
		r.t.Fatalf("the metadata %q is no JSON object of strings: %v", data, err)
	}
	r.requireEmpty(r.path("tmp"))
	return metadata
}

// requireRefused fails the test unless the run exited 1 with a refusal that says want, and left
// nothing in the output directory or in TMPDIR: no archive, no metadata, no build directory and no
// docker home.
func (r *rig) requireRefused(got outcome, want string) {
	r.t.Helper()
	if got.code != 1 || !strings.Contains(got.stderr, want) {
		r.t.Fatalf("run = %d, stderr %q; want 1 with a refusal that says %q", got.code, got.stderr, want)
	}
	r.requireEmpty(filepath.Dir(r.out), r.path("tmp"))
}

func (r *rig) requireEmpty(dirs ...string) {
	r.t.Helper()
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			r.t.Fatalf("%s holds %v (%v); want nothing", dir, entries, err)
		}
	}
}

// writeContextTar writes files as oci_context does: each parent directory an entry of mode 0755,
// sorted by path, each file with its mode.
func writeContextTar(t *testing.T, file string, files map[string]contextFile) {
	t.Helper()
	type member struct {
		name string
		file contextFile
		dir  bool
	}
	var members []member
	dirs := map[string]bool{}
	for name, f := range files {
		members = append(members, member{name: name, file: f})
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			dirs[dir] = true
		}
	}
	for dir := range dirs {
		members = append(members, member{name: dir, dir: true})
	}
	slices.SortFunc(members, func(a, b member) int { return strings.Compare(a.name, b.name) })
	var buffer bytes.Buffer
	writer := tar.NewWriter(&buffer)
	for _, m := range members {
		header := &tar.Header{Name: m.name, Mode: m.file.mode, ModTime: time.Unix(0, 0), Format: tar.FormatPAX, Typeflag: tar.TypeReg, Size: int64(len(m.file.body))}
		if m.dir {
			header = &tar.Header{Name: m.name + "/", Mode: 0o755, ModTime: time.Unix(0, 0), Format: tar.FormatPAX, Typeflag: tar.TypeDir}
		}
		if err := writer.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if !m.dir {
			if _, err := writer.Write([]byte(m.file.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	writeFile(t, file, buffer.String(), 0o555)
}

// capture is a native capture's output: the file's bytes after its first line, which names the
// command that printed them.
func capture(t *testing.T, name, command string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(packageDir, "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	header, payload, ok := strings.Cut(string(data), "\n")
	if !ok || header != "# command: "+command {
		t.Fatalf("%s has no first line naming %s: %q", name, command, header)
	}
	return payload
}

func writeFile(t *testing.T, file, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(file); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func shellWord(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

// syntheticDigest is a sha256 digest no blob has, named by label.
func syntheticDigest(label string) string {
	return ocitest.Digest([]byte(fmt.Sprintf("synthetic %s", label)))
}

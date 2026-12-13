package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/oci/internal/ocitest"
)

// Tests in this package are serial: each sets PATH, HOME, TMPDIR and leakedVariable (t.Setenv), and
// the stand-ins they write have no concurrent fork in this process
// (docs/testing/a-file-a-test-runs.md).

const (
	builderUnderTest = "legion-oci"
	baseName         = "legion-base"
	// nativeBuildkitImage is the image the builder of testdata/buildx-inspect-amd64.txt runs.
	nativeBuildkitImage = "ghcr.io/cybermonklabs/legion/ci@sha256:cec9f139f45e93c5c69c60f8b07cfad9f43f4ef6b6a6cd917527fea5ff2e3dea"
	// syntheticCommit is a DISPATCH_BUILD of the commit form.
	syntheticCommit = "0123456789abcdef0123456789abcdef01234567"
	// leakedVariable is set in the program's own environment, which no command it runs may get.
	leakedVariable = "LEGION_TEST_PROGRAM_ENVIRONMENT"
)

// declaredInput separates a stable logical name from the file's location in the action.
type declaredInput struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// rig is one test's world: a checkout and the link an execroot holds to its .bazelrc,
// identity.json, builder.json and the inputs list, stand-in docker and runtimeids programs, an
// empty output directory and an empty TMPDIR. A test sets the fields, and run writes each file
// from them.
type rig struct {
	t        *testing.T
	dir      string
	checkout string
	marker   string
	cat      string
	out      string
	metadata string
	// identity is what identity.json holds, unless identityJSON is not nil.
	identity     map[string]string
	identityJSON []byte
	// builderConfig is what builder.json holds, unless builderConfigJSON is not nil.
	builderConfig     map[string]string
	builderConfigJSON []byte
	// measured is what the stand-in runtimeids prints, by LEGION_ID_<name>.
	measured map[string]string
	// inspect is what the stand-in docker buildx inspect prints, and server docker version's answer.
	inspect, server string
	// built is the archive the stand-in build writes, and builtSHA256 its hash once run wrote it.
	built       []ocitest.Entry
	builtSHA256 string
	buildArgs   []string
	inputs      []declaredInput
	inputsJSON  []byte
	// baseManifest is the manifest digest of the base the build must be handed, "" for none.
	baseManifest string
}

// outcome is what one run of the program did.
type outcome struct {
	code           int
	stdout, stderr string
}

func syntheticIdentity(name string) string {
	return fmt.Sprintf("v1:sha256:%x", sha256.Sum256([]byte("synthetic identity of "+name)))
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cat, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{
		t: t, dir: dir, checkout: filepath.Join(dir, "checkout"), cat: cat,
		marker:   filepath.Join(dir, "execroot", ".bazelrc"),
		out:      filepath.Join(dir, "out", "app.oci.tar"),
		metadata: filepath.Join(dir, "out", "app.metadata.json"),
		identity: map[string]string{
			"SOURCE_DATE_EPOCH":       "1765450000",
			"DISPATCH_BUILD":          syntheticCommit,
			"LEGION_ID_DOCKER_SERVER": syntheticIdentity("DOCKER_SERVER"),
			"LEGION_ID_BUILDX":        syntheticIdentity("BUILDX"),
			"LEGION_ID_BUILDKIT":      syntheticIdentity("BUILDKIT"),
		},
		builderConfig: map[string]string{
			"builder":       builderUnderTest,
			"docker":        filepath.Join(dir, "stubs", "docker"),
			"docker_config": filepath.Join(dir, "docker-config"),
			"docker_host":   "unix:///run/synthetic/docker.sock",
		},
		measured:  map[string]string{},
		inspect:   capture(t, "buildx-inspect-amd64.txt", "'docker' 'buildx' 'inspect' '--bootstrap'"),
		server:    nativeServerVersion(t),
		built:     ocitest.Entries(ocitest.NewImage("app", ocitest.LayerDigest("app"))),
		buildArgs: []string{"APP_VERSION=1.2.3"},
		inputs: []declaredInput{
			{"packages/app/Dockerfile", "packages/app/Dockerfile"},
			{"packages/app/main.go", "packages/app/main.go"},
			{"packages/app/data/notes.txt", "packages/app/data/notes.txt"},
			{"generated/identity.json", "identity.json"},
			{"external/library.txt", filepath.Join(dir, "external", "library.txt")},
			{"tools/compiler", "../external/compiler"},
			{"tools/runtimeids", "../stubs/runtimeids"},
		},
	}
	for _, name := range runtimeNames {
		r.measured["LEGION_ID_"+name] = r.identity["LEGION_ID_"+name]
	}
	writeFile(t, filepath.Join(r.checkout, ".bazelrc"), "# synthetic pins\n", 0o644)
	writeFile(t, filepath.Join(r.checkout, "packages/app/Dockerfile"), "ARG BASE=scratch\nFROM ${BASE}\nCOPY main.go /\n", 0o644)
	writeFile(t, filepath.Join(r.checkout, "packages/app/main.go"), "package main\n", 0o644)
	writeFile(t, filepath.Join(r.checkout, "packages/app/data/notes.txt"), "synthetic input\n", 0o644)
	writeFile(t, r.path("external", "library.txt"), "synthetic external input\n", 0o644)
	writeFile(t, r.path("external", "compiler"), "#!/bin/sh\nexit 0\n", 0o755)
	for _, sub := range []string{"execroot", "out", "tmp", "stubs", "responses"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(r.checkout, ".bazelrc"), r.marker); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(r.checkout, "packages"), r.path("execroot", "packages")); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rig) path(parts ...string) string {
	return filepath.Join(append([]string{r.dir}, parts...)...)
}

// args is the whole command line of the rig's build, then extra.
func (r *rig) args(extra ...string) []string {
	args := []string{
		"--checkout-marker", r.marker,
		"--dockerfile", "packages/app/Dockerfile",
		"--context", "packages/app",
		"--identity", r.path("execroot", "identity.json"),
		"--runtimeids", r.path("stubs", "runtimeids"),
		"--builder-config", r.path("execroot", "builder.json"),
		"--inputs", r.path("execroot", "inputs.json"),
		"--out", r.out,
		"--metadata", r.metadata,
	}
	for _, arg := range r.buildArgs {
		args = append(args, "--build-arg", arg)
	}
	return append(args, extra...)
}

// run writes identity.json, builder.json, the inputs list, the stand-ins and the archive the build
// writes from the rig's fields, and runs the program with args. The program's own PATH holds no
// program, and HOME and leakedVariable are set: the stand-ins refuse an environment that is not
// builder.json's alone.
func (r *rig) run(args []string) outcome {
	r.t.Helper()
	identityJSON := r.identityJSON
	if identityJSON == nil {
		identityJSON = r.identityJSONOf()
	}
	writeFile(r.t, r.path("execroot", "identity.json"), string(identityJSON), 0o644)
	builderConfigJSON := r.builderConfigJSON
	if builderConfigJSON == nil {
		var err error
		builderConfigJSON, err = json.Marshal(r.builderConfig)
		if err != nil {
			r.t.Fatal(err)
		}
	}
	writeFile(r.t, r.path("execroot", "builder.json"), string(builderConfigJSON), 0o644)
	inputsJSON := r.inputsJSON
	if inputsJSON == nil {
		var err error
		inputsJSON, err = json.Marshal(r.inputs)
		if err != nil {
			r.t.Fatal(err)
		}
	}
	writeFile(r.t, r.path("execroot", "inputs.json"), string(inputsJSON), 0o644)
	r.builtSHA256 = ocitest.Write(r.t, r.path("responses", "built.oci.tar"), r.built)
	r.writeStandIns()
	r.t.Setenv("PATH", r.path("no-programs"))
	r.t.Setenv("HOME", r.path("home"))
	r.t.Setenv(leakedVariable, "the program's own environment")
	r.t.Setenv("TMPDIR", r.path("tmp"))
	workingDirectory, err := os.Getwd()
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Chdir(r.path("execroot"))
	defer r.t.Chdir(workingDirectory)
	var stdout, stderr bytes.Buffer
	code := execute(context.Background(), args, &stdout, &stderr)
	return outcome{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

// identityJSONOf is identity.json as the repository rule writes it from r.identity.
func (r *rig) identityJSONOf() []byte {
	r.t.Helper()
	data, err := json.Marshal(r.identity)
	if err != nil {
		r.t.Fatal(err)
	}
	return data
}

// writeStandIns writes docker and runtimeids. Each answers only the exact command line the
// program must run in the environment builder.json makes, records each call it takes, and fails
// any other call.
func (r *rig) writeStandIns() {
	var measured strings.Builder
	for _, name := range []string{"BUILDKIT", "BUILDX", "DOCKER_SERVER"} {
		fmt.Fprintf(&measured, "LEGION_ID_%s=%s\n", name, r.measured["LEGION_ID_"+name])
	}
	writeFile(r.t, r.path("responses", "measured"), measured.String(), 0o644)
	writeFile(r.t, r.path("responses", "buildx-inspect"), r.inspect, 0o644)
	writeFile(r.t, r.path("responses", "buildx-version"), capture(r.t, "buildx-version-amd64.txt", "'docker' 'buildx' 'version'"), 0o644)
	calls := shellWord(r.path("responses", "calls"))
	cat := shellWord(r.cat)
	writeFile(r.t, r.path("stubs", "runtimeids"), "#!/bin/sh\n"+
		"printf '%s\\n' \"runtimeids $*\" >> "+calls+"\n"+
		r.environmentChecks()+
		"[ \"${BUILDX_BUILDER-}\" = "+shellWord(builderUnderTest)+" ] || exit 88\n"+
		argChecks("DOCKER_SERVER", "BUILDX", "BUILDKIT")+" || exit 89\n"+
		"exec "+cat+" "+shellWord(r.path("responses", "measured"))+"\n", 0o755)
	writeFile(r.t, r.path("stubs", "docker"), "#!/bin/sh\n"+
		"printf '%s\\n' \"docker $*\" >> "+calls+"\n"+
		r.environmentChecks()+
		"if "+argChecks("buildx", "inspect", builderUnderTest)+"; then exec "+cat+" "+shellWord(r.path("responses", "buildx-inspect"))+"; fi\n"+
		"if "+argChecks("buildx", "version")+"; then exec "+cat+" "+shellWord(r.path("responses", "buildx-version"))+"; fi\n"+
		"if "+argChecks("version", "--format", "{{.Server.Version}}")+"; then printf '%s\\n' "+shellWord(r.server)+"; exit 0; fi\n"+
		"if "+argChecks(r.wantBuild()...)+"; then\n"+
		"  [ \"${BUILDX_METADATA_PROVENANCE-}\" = disabled ] || exit 87\n"+
		"  [ \"$(pwd -P)\" = "+shellWord(r.checkout)+" ] || exit 86\n"+
		"  for arg do\n"+
		"    case $arg in\n"+
		"      type=oci,dest=*) dest=${arg#type=oci,dest=}; dest=${dest%,rewrite-timestamp=true} ;;\n"+
		// BuildKit reads the base's layout while it builds, so the layout is whole by then.
		"      "+baseName+"=oci-layout://*) layout=${arg#"+baseName+"=oci-layout://}; [ -f \"${layout%@*}/index.json\" ] || exit 85 ;;\n"+
		"    esac\n"+
		"  done\n"+
		"  : > "+shellWord(r.path("responses", "built"))+"\n"+
		"  exec "+cat+" "+shellWord(r.path("responses", "built.oci.tar"))+" > \"$dest\"\n"+
		"fi\n"+
		"exit 89\n", 0o755)
}

// environmentChecks is shell that exits 81 unless the stand-in's environment is the one
// builder.json makes: PATH the docker client's directory, DOCKER_CONFIG and DOCKER_HOST as
// builder.json names them, the second unset where it names none, and neither HOME nor
// leakedVariable, which the program's own environment holds.
func (r *rig) environmentChecks() string {
	checks := "[ \"$PATH\" = " + shellWord(filepath.Dir(r.builderConfig["docker"])) + " ] || exit 81\n" +
		"[ \"${DOCKER_CONFIG-}\" = " + shellWord(r.builderConfig["docker_config"]) + " ] || exit 81\n" +
		"[ -z \"${HOME+set}\" ] && [ -z \"${" + leakedVariable + "+set}\" ] || exit 81\n"
	if host, ok := r.builderConfig["docker_host"]; ok {
		return checks + "[ \"${DOCKER_HOST-}\" = " + shellWord(host) + " ] || exit 81\n"
	}
	return checks + "[ -z \"${DOCKER_HOST+set}\" ] || exit 81\n"
}

// wantBuild is the build command line the stand-in docker takes: the plan's, with a * where a
// temporary directory's name goes.
func (r *rig) wantBuild() []string {
	args := []string{
		"buildx", "build", "--builder", builderUnderTest, "--file", "packages/app/Dockerfile",
		"--provenance=false", "--sbom=false",
		"--build-arg", "SOURCE_DATE_EPOCH=" + r.identity["SOURCE_DATE_EPOCH"],
		"--build-arg", "DISPATCH_BUILD=" + r.identity["DISPATCH_BUILD"],
	}
	for _, arg := range r.buildArgs {
		args = append(args, "--build-arg", arg)
	}
	if r.baseManifest != "" {
		args = append(args, "--build-arg", "BASE="+baseName,
			"--build-context", baseName+"=oci-layout://"+r.path("tmp", "build-oci-archive-base-")+"*@"+r.baseManifest)
	}
	return append(args, "--output", "type=oci,dest="+filepath.Join(filepath.Dir(r.out), ".build-oci-archive-")+"*/archive.tar,rewrite-timestamp=true", "packages/app")
}

// calls are the command lines the stand-ins took, in order.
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

// didBuild says whether the stand-in build ran to its write.
func (r *rig) didBuild() bool {
	_, err := os.Stat(r.path("responses", "built"))
	return err == nil
}

// requireBuilt fails the test unless the run exited 0, and returns the metadata it wrote.
func (r *rig) requireBuilt(got outcome) map[string]string {
	r.t.Helper()
	if got.code != 0 {
		r.t.Fatalf("run = %d, stderr %q; want 0", got.code, got.stderr)
	}
	data, err := os.ReadFile(r.metadata)
	if err != nil {
		r.t.Fatal(err)
	}
	var metadata map[string]string
	if err := json.Unmarshal(data, &metadata); err != nil {
		r.t.Fatalf("the metadata %q is no JSON object of strings: %v", data, err)
	}
	return metadata
}

// requireRefused fails the test unless the run exited 1 with a refusal that says want, and left
// nothing in the output directory or in TMPDIR: no archive, no metadata, no build directory and no
// extracted base.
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

// buildBase runs the program once as the base's own action, into base/, and sets the rig to build
// an image on it whose layers begin with the base's.
func (r *rig) buildBase() ocitest.Image {
	r.t.Helper()
	base := ocitest.NewImage("base", ocitest.LayerDigest("base"))
	out, metadata := r.out, r.metadata
	r.out, r.metadata = r.path("base", "base.oci.tar"), r.path("base", "base.metadata.json")
	if err := os.Mkdir(r.path("base"), 0o755); err != nil {
		r.t.Fatal(err)
	}
	r.built = ocitest.Entries(base)
	r.requireBuilt(r.run(r.args()))
	r.out, r.metadata = out, metadata
	r.baseManifest = base.ManifestDigest
	r.built = ocitest.Entries(ocitest.NewImage("app", ocitest.LayerDigest("base"), ocitest.LayerDigest("app")))
	return base
}

// baseArgs is the command line of a build on the base buildBase built.
func (r *rig) baseArgs() []string {
	return r.args("--base-archive", r.path("base", "base.oci.tar"), "--base-metadata", r.path("base", "base.metadata.json"), "--base-name", baseName)
}

// capture is a native capture's output: the file's bytes after its first line, which names the
// command that printed them.
func capture(t *testing.T, name, command string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	header, payload, ok := strings.Cut(string(data), "\n")
	if !ok || header != "# command: "+command {
		t.Fatalf("%s has no first line naming %s: %q", name, command, header)
	}
	return payload
}

// nativeServerVersion is what docker version --format '{{.Server.Version}}' prints on the runner
// of testdata/docker-version-amd64.txt: its .Server.Version, read from the JSON it printed.
func nativeServerVersion(t *testing.T) string {
	t.Helper()
	var version struct {
		Server struct {
			Version string
		}
	}
	if err := json.Unmarshal([]byte(capture(t, "docker-version-amd64.txt", "'docker' 'version' '--format' '{{json .}}'")), &version); err != nil || version.Server.Version == "" {
		t.Fatalf("the native docker version capture has no server version: %v", err)
	}
	return version.Server.Version
}

func writeFile(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

func shellWord(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

// argChecks is shell that holds a stand-in's arguments to want, one for one, where a * in a wanted
// argument stands for any text: the name the program gives a temporary directory.
func argChecks(want ...string) string {
	checks := []string{fmt.Sprintf(`[ "$#" = %d ]`, len(want))}
	for i, arg := range want {
		parts := strings.Split(arg, "*")
		for j := range parts {
			parts[j] = shellWord(parts[j])
		}
		checks = append(checks, fmt.Sprintf(`case "${%d}" in %s) ;; *) false ;; esac`, i+1, strings.Join(parts, "*")))
	}
	return strings.Join(checks, " && ")
}

// withoutFlag is args with the flag name and its value taken out.
func withoutFlag(args []string, name string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--"+name {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// withFlag is args with the value of the flag name replaced.
func withFlag(args []string, name, value string) []string {
	out := slices.Clone(args)
	for i := range out[:len(out)-1] {
		if out[i] == "--"+name {
			out[i+1] = value
		}
	}
	return out
}

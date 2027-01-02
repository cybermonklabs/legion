package window

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

func buildDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func secondBuildPlans(t *testing.T) (closed, open, minimum Plan) {
	t.Helper()
	records := map[string]string{"9e6ca93": "member: no\nbase: no\n", "abc1234": "member: yes\nbase: no\n"}
	plan := func(cut string, r Records) Plan {
		p, err := headOf([]string{requires("v2.15.4"), forkAt(cut)}, nil, records).at(cut, "2.15.4").head(t).Plan(r)
		if err != nil {
			t.Fatalf("plan: %v", err)
		}
		return p
	}
	return plan(firstCut, Records{Asks: shippedFix(nil)}), plan(laterCut, Records{Asks: shippedFix(nil)}),
		plan(laterCut, Records{Asks: shippedFix(map[string]string{"2.15": "2.15.5"}), Hub: natsversion.HubRule{Minimum: "2.15.5"}})
}

// A target of build (2) runs on the build directory hooked_test_binaries made with -build
// without-fix, which it takes only where the directory's plan is the plan of the head's files:
// outside the window it holds that plan and no build, and the target asks no trial; inside it,
// the build without the fix, with its build value and source digest. So a directory that says the
// window is closed cannot hide an open one, as a head whose record opens the window with its
// second build made impossible would, and a head that sets the minimum and drops the second
// build asks no trial of it.
func TestATargetOfBuildTwoTakesOnlyTheBuildOfTheHeadsPlan(t *testing.T) {
	t.Parallel()
	closed, open, minimum := secondBuildPlans(t)
	h := Head{Root: fixture{files: map[string]string{HookedDir + "/v2.15.4/loadlastseq-fix.patch": "the member's patch\n"}}.write(t)}
	built := func(p Plan, build string) map[string]string {
		return map[string]string{"plan": p.String(), "manifest": "lastseqfault.test\tx\tinternal/lastseqfault\n", "build": build + "\n", "source-digest": strings.Repeat("a", 64) + "\n", "nats-version": p.WithoutFixModule.Version + "\n", "patch-sha256": memberHash() + "\n"}
	}
	for _, row := range []struct {
		name  string
		plan  Plan
		dir   map[string]string
		fails string
	}{
		{"outside the window, the directory of the closed plan alone", closed, map[string]string{"plan": closed.String()}, ""},
		{"once the minimum is set, the directory of the plan it closes", minimum, map[string]string{"plan": minimum.String()}, ""},
		{"inside the window, the build without the fix of the open plan", open, built(open, BuildWithoutFix), ""},

		{"inside the window, a directory that holds no build: the record opens the window, and the second build was made impossible", open, map[string]string{"plan": closed.String()},
			"the head's files decide another plan than the build directory's"},
		{"inside the window, a directory of the open plan that holds no build", open, map[string]string{"plan": open.String()}, "holds no build"},
		{"inside the window, the build of the fixed cut", open, built(open, BuildLinked), `its build value is "linked"`},
		{"inside the window, a build with no source digest", open, func() map[string]string {
			d := built(open, BuildWithoutFix)
			delete(d, "source-digest")
			return d
		}(), "no source digest"},
		{"outside the window, a directory that holds a build", closed, built(closed, BuildWithoutFix), "holds a build"},
		{"once the minimum is set, the build of the plan before it", minimum, built(open, BuildWithoutFix), "the head's files decide another plan than the build directory's"},
		{"a directory with no plan", closed, map[string]string{}, "holds no plan"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := h.CheckWithoutFixBuild(row.plan, buildDir(t, row.dir))
			switch {
			case row.fails == "" && err != nil:
				t.Errorf("the build is refused: %v", err)
			case row.fails != "" && (err == nil || !strings.Contains(err.Error(), row.fails)):
				t.Errorf("the check answered %v, want a refusal naming %q", err, row.fails)
			}
		})
	}
}

func memberHash() string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte("the member's patch\n")))
}

// Each kind of build (2) records its own identity, and none of another kind's: the cut's version
// and the hash of the patch it reversed, or the stock release's version and module sum, with the
// reverted commits where its line has no release before its first fixed one. The patch's hash and
// the commits are those of the head's own files.
func TestBuildTwoRecordsTheIdentityItsKindNeeds(t *testing.T) {
	t.Parallel()
	h := Head{Root: fixture{files: map[string]string{
		HookedDir + "/v2.15.4/loadlastseq-fix.patch": "the member's patch\n",
		HookedDir + "/v2.16.0/revert.commits":        strings.Repeat("a", 40) + "\n" + strings.Repeat("b", 40) + "\n",
	}}.write(t)}
	plan := func(release string) Plan {
		p, err := headOf([]string{requires("v" + release)}, nil, nil).head(t).Plan(Records{Asks: shippedFix(map[string]string{"2.15": "2.15.5", "2.16": "2.16.0"})})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	_, reversed, _ := secondBuildPlans(t)
	last, reverted := plan("2.15.7"), plan("2.16.0")
	digest, commits := strings.Repeat("a", 64), strings.Repeat("a", 40)+","+strings.Repeat("b", 40)
	reversedFiles := map[string]string{"nats-version": laterCut, "patch-sha256": memberHash()}
	lastFiles := map[string]string{"nats-version": "v2.15.4", "module-sum": "h1:c3Vt"}
	revertedFiles := map[string]string{"nats-version": "v2.16.0", "module-sum": "h1:c3Vt", "reverted": commits}
	but := func(files map[string]string, name, text string) map[string]string {
		files = maps.Clone(files)
		files[name] = text
		return files
	}
	for _, row := range []struct {
		name  string
		plan  Plan
		files map[string]string
		want  Identity
		fails string
	}{
		{"the linked cut with the member reversed", reversed, reversedFiles, Identity{NATSVersion: laterCut, NATSCommit: "abc1234", PatchSHA256: memberHash(), SourceDigest: digest}, ""},
		{"the release before the first fixed one", last, lastFiles, Identity{NATSVersion: "v2.15.4", ModuleSum: "h1:c3Vt", SourceDigest: digest}, ""},
		{"the first fixed release with its commits reverted", reverted, revertedFiles, Identity{NATSVersion: "v2.16.0", ModuleSum: "h1:c3Vt", Reverted: commits, SourceDigest: digest}, ""},

		{"a cut that records no patch", reversed, but(reversedFiles, "patch-sha256", ""), Identity{}, `its sha256 of the member's patch is ""`},
		{"a cut that reversed another patch than the head's", reversed, but(reversedFiles, "patch-sha256", strings.Repeat("b", 64)), Identity{}, "its sha256 of the member's patch is"},
		{"a cut that records a module sum, a release's identity", reversed, but(reversedFiles, "module-sum", "h1:c3Vt"), Identity{}, "its module sum is"},
		{"a release that records no module sum", last, but(lastFiles, "module-sum", ""), Identity{}, `records "" as the module sum`},
		{"a release that records a patch, a cut's identity", last, but(lastFiles, "patch-sha256", memberHash()), Identity{}, "its sha256 of the member's patch is"},
		{"a release of another version than the plan's", last, but(lastFiles, "nats-version", "v2.15.5"), Identity{}, `its nats-server version is "v2.15.5"`},
		{"a reverted release that records no commit", reverted, but(revertedFiles, "reverted", ""), Identity{}, `its reverted commits is ""`},
		{"a reverted release that reverted other commits than the head's", reverted, but(revertedFiles, "reverted", strings.Repeat("c", 40)), Identity{}, "its reverted commits is"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{"plan": row.plan.String(), "manifest": "a build\n", "build": BuildWithoutFix, "source-digest": digest}
			maps.Copy(files, row.files)
			got, err := h.CheckWithoutFixBuild(row.plan, buildDir(t, files))
			switch {
			case row.fails == "" && (err != nil || got != row.want):
				t.Errorf("the build's identity is %+v, %v; want %+v", got, err, row.want)
			case row.fails != "" && (err == nil || !strings.Contains(err.Error(), row.fails)):
				t.Errorf("the check answered %v, want a refusal naming %q", err, row.fails)
			}
		})
	}
}

func reportLine(fault, placement, variant, build, digest string, harm bool, expected, control string) string {
	h := "false"
	if harm {
		h = "true"
	}
	var parts []string
	path := fault + "/"
	if placement != "" {
		path += placement + "/"
	}
	parts = append(parts, `"test":"TestLastSeqFaultTheCase/`+path+variant+`"`)
	parts = append(parts, `"nats_version":"`+laterCut+`"`, `"nats_commit":"abc1234"`, `"patch_sha256":"`+memberHash()+`"`)
	parts = append(parts, `"row":"A4"`, `"fault":"`+fault+`"`, `"placement":"`+placement+`"`, `"variant":"`+variant+`"`, `"nats_server":"2.15.4"`)
	if build != "" {
		parts = append(parts, `"build":"`+build+`"`)
	}
	if digest != "" {
		parts = append(parts, `"source_digest":"`+digest+`"`)
	}
	if control != "" {
		parts = append(parts, `"control_expects":`+control)
	}
	parts = append(parts, `"harm":`+h, `"expected":"`+expected+`"`)
	return "{" + strings.Join(parts, ",") + "}\n"
}

// Each target of build (2) checks its own report once its trials ran: every selected trial, by its
// actual test name, ran once, and no other did; each ran on build (2), told by its build value and
// identity and by the source tree its server was built from, which must be the one build (2)'s
// directory records, the build its case's planted controls ran on; and each planted control shows
// harm, but one that states its plant shows none. Each row is a planted report.
func TestATargetOfBuildTwoChecksItsReport(t *testing.T) {
	t.Parallel()
	controls, other := strings.Repeat("c", 64), strings.Repeat("d", 64)
	build := Identity{NATSVersion: laterCut, NATSCommit: "abc1234", PatchSHA256: memberHash(), SourceDigest: controls}
	const envoyTrial, controlTrial = "TestLastSeqFaultTheCase/leader-copy/before-reads/envoy", "TestLastSeqFaultTheCase/transient/planted-no-gate"
	const expectsHarm, expectsNone = `{"shows":"harm","harms":["two_holders","lost"]}`, `{"shows":"none-on-every-build"}`
	for _, row := range []struct {
		name, selection, report string
		fails                   []string
	}{
		{"a trial of Envoy's code on build (2), from the controls' source tree", envoyTrial,
			reportLine("leader-copy", "before-reads", "envoy", BuildWithoutFix, controls, true, "harm: lost", ""), nil},
		{"a control that shows the harm it states", controlTrial,
			reportLine("transient", "", "planted-no-gate", BuildWithoutFix, controls, true, "harm: two_holders, lost", expectsHarm), nil},
		{"a control that states its plant shows none, and shows none", controlTrial,
			reportLine("transient", "", "planted-no-gate", BuildWithoutFix, controls, false, "control outcome: none, on every build: the second claim writes nothing", expectsNone), nil},
		{"a control that expects none keeps its verdict whatever its expectation's words say", controlTrial,
			reportLine("transient", "", "planted-no-gate", BuildWithoutFix, controls, false, "harm: two_holders, lost", expectsNone), nil},
		{"a fault-wide selection's fixed set", "TestLastSeqFaultTheCase/transient",
			reportLine("transient", "", "envoy", BuildWithoutFix, controls, false, "no harm", "") +
				reportLine("transient", "", "planted-no-gate", BuildWithoutFix, controls, false, "none", expectsNone) +
				reportLine("transient", "", "faulted-read", BuildWithoutFix, controls, false, "no harm", ""), nil},
		{"a fault-wide selection whose control never ran", "TestLastSeqFaultTheCase/transient",
			reportLine("transient", "", "envoy", BuildWithoutFix, controls, false, "no harm", "") +
				reportLine("transient", "", "faulted-read", BuildWithoutFix, controls, false, "no harm", ""),
			[]string{"no trial of " + controlTrial + " ran"}},
		{"a trial of another case with the selected fault placement and variant", envoyTrial,
			strings.ReplaceAll(reportLine("leader-copy", "before-reads", "envoy", BuildWithoutFix, controls, false, "no harm", ""), "TestLastSeqFaultTheCase/", "TestLastSeqFaultTheOtherCase/"),
			[]string{"the report holds TestLastSeqFaultTheOtherCase/leader-copy/before-reads/envoy", "no trial of " + envoyTrial + " ran"}},
		{"the same trial twice", envoyTrial,
			strings.Repeat(reportLine("leader-copy", "before-reads", "envoy", BuildWithoutFix, controls, false, "no harm", ""), 2),
			[]string{"the report holds 2 lines of " + envoyTrial}},
		{"a trial whose actual name is missing", envoyTrial,
			strings.ReplaceAll(reportLine("leader-copy", "before-reads", "envoy", BuildWithoutFix, controls, false, "no harm", ""), `"test":"`+envoyTrial+`"`, `"test":""`),
			[]string{"a trial whose line names no test", "no trial of " + envoyTrial + " ran"}},

		{"the other-build plant: a trial whose server was built from another source tree", envoyTrial,
			reportLine("leader-copy", "before-reads", "envoy", BuildWithoutFix, other, true, "harm: lost", ""),
			[]string{"ran on a server built from the source tree " + other + ", and its case's planted controls ran on build (2)'s, " + controls}},
		{"the fixed-cut own-code plant: a trial of Envoy's code on the fixed cut, which announces the same release", envoyTrial,
			reportLine("leader-copy", "before-reads", "envoy", BuildLinked, controls, false, "no harm", ""),
			[]string{`ran on the build "linked"`}},
		{"a trial with no build value", envoyTrial,
			reportLine("leader-copy", "before-reads", "envoy", "", controls, true, "harm: lost", ""),
			[]string{`ran on the build ""`}},
		{"the never-ran plant: the selected trial has no line", envoyTrial,
			reportLine("leader-copy", "after-reads", "envoy", BuildWithoutFix, controls, true, "harm: lost", ""),
			[]string{"no trial of " + envoyTrial + " ran", "TestLastSeqFaultTheCase/leader-copy/after-reads/envoy, which the target does not select"}},
		{"an empty report", envoyTrial, "",
			[]string{"no trial ran: the report holds no line"}},
		{"a control that shows no harm where it states one", controlTrial,
			reportLine("transient", "", "planted-no-gate", BuildWithoutFix, controls, false, "harm: two_holders, lost", expectsHarm),
			[]string{"the planted control " + controlTrial + " shows no harm on build (2), and expects harm: two_holders, lost"}},
		{"a control that expects harm fails with no harm whatever its expectation's words say", controlTrial,
			reportLine("transient", "", "planted-no-gate", BuildWithoutFix, controls, false, "control outcome: none: worded otherwise", expectsHarm),
			[]string{"the planted control " + controlTrial + " shows no harm on build (2), and expects harm: two_holders, lost"}},
		{"a control whose line records no expectation", controlTrial,
			reportLine("transient", "", "planted-no-gate", BuildWithoutFix, controls, true, "harm: two_holders, lost", ""),
			[]string{"the planted control " + controlTrial + " records no expectation"}},
		{"a control that records a fixed build's free expectation", controlTrial,
			reportLine("transient", "", "planted-no-gate", BuildWithoutFix, controls, true, "harm or none", `{"shows":"harm-or-none"}`),
			[]string{`records the expectation "harm-or-none"`}},
		{"a control that records an empty expectation", controlTrial,
			reportLine("transient", "", "planted-no-gate", BuildWithoutFix, controls, true, "harm", `{}`),
			[]string{`records the expectation ""`}},
		{"a control that expects harm and names no kind", controlTrial,
			reportLine("transient", "", "planted-no-gate", BuildWithoutFix, controls, true, "harm", `{"shows":"harm"}`),
			[]string{`records the expectation "harm"`}},
		{"a control that expects none and shows harm", controlTrial,
			reportLine("transient", "", "planted-no-gate", BuildWithoutFix, controls, true, "none", expectsNone),
			[]string{"shows harm on build (2), and expects none"}},
		{"a trial with no patch identity", envoyTrial,
			strings.ReplaceAll(reportLine("leader-copy", "before-reads", "envoy", BuildWithoutFix, controls, true, "harm", ""), `"patch_sha256":"`+memberHash()+`"`, `"patch_sha256":""`),
			[]string{"sha256 of the member's patch"}},
		{"a trial of another cut", envoyTrial,
			strings.ReplaceAll(reportLine("leader-copy", "before-reads", "envoy", BuildWithoutFix, controls, true, "harm", ""), `"nats_commit":"abc1234"`, `"nats_commit":"def5678"`),
			[]string{"nats-server commit"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			trials := []string{row.selection}
			if row.selection == "TestLastSeqFaultTheCase/transient" {
				trials = []string{row.selection + "/envoy", row.selection + "/planted-no-gate", row.selection + "/faulted-read"}
			}
			found, err := CheckReport([]byte(row.report), trials, build)
			if err != nil {
				t.Fatalf("read the report: %v", err)
			}
			text := strings.Join(found, "\n")
			if len(row.fails) == 0 && len(found) > 0 {
				t.Fatalf("the check fails the report:\n%s", text)
			}
			if len(row.fails) > 0 && len(found) == 0 {
				t.Fatalf("the check passes the report, which must fail naming %q", row.fails)
			}
			for _, want := range row.fails {
				if !strings.Contains(text, want) {
					t.Errorf("the check's findings do not name %q:\n%s", want, text)
				}
			}
		})
	}
	if _, err := CheckReport([]byte("{not json\n"), []string{envoyTrial}, build); err == nil {
		t.Errorf("a report line that is no JSON is read")
	}
}

// The second build's inputs are every file that decides the window and the build (2) a target
// runs, read from the checkout, and every file its test binaries were built from, which the build
// directory's listing names; the input self-check fails a target whose runfiles lack any. The
// planted runfiles each lack the files of one control of the check: the window's record, the
// value that reopens the window, the wrapper, the trials' sources, which a target that declares
// only the window's and the second build's files lacks, and the module files a target that
// declares Envoy's go.mod alone lacks.
func TestTheSecondBuildsInputsAreItsTargetsRunfiles(t *testing.T) {
	t.Parallel()
	f := headOf([]string{requires("v2.15.4"), forkAt(firstCut)}, []string{requires("v2.15.4")}, map[string]string{"9e6ca93": "member: no\nbase: no\n"}).at(firstCut, "2.15.4")
	for _, path := range []string{
		"packages/envoy/internal/testnats/testdata/hooked/zz_measure.go",
		"packages/envoy/internal/testnats/testdata/hooked/v2.15.4/server.patch",
		"packages/envoy/internal/testnats/testdata/hooked/v2.15.4/zz_measure_write.go",
		"packages/envoy/internal/lastseqfault/asks/asks.go",
		"packages/envoy/internal/lastseqfault/asks/asks_test.go",
		"packages/envoy/internal/lastseqfault/cuts/cuts.go",
		"packages/envoy/internal/lastseqfault/window/window.go",
		"packages/envoy/internal/lastseqfault/window/window_test.go",
		"packages/envoy/internal/lastseqfault/window/cmd/plan/main.go",
		"packages/envoy/natsversion/hubbuild.go",
		"packages/envoy/natsversion/natsversion.go",
		"packages/envoy/scripts/lastseqfault.bzl",
		"packages/envoy/scripts/forced-order.sh",
		"packages/envoy/scripts/hooked_binaries.bzl",
		"packages/envoy/scripts/hooked-binaries.sh",
		"packages/envoy/scripts/lastseqfault-without-fix.sh",
	} {
		f.files[path] = path + "\n"
	}
	root := f.write(t)
	h, err := ReadHead(root, f.constGo)
	if err != nil {
		t.Fatalf("read the head: %v", err)
	}
	listing := []string{"packages/envoy/internal/bus/bus.go", "packages/envoy/go.mod"}
	inputs, err := h.SecondBuildInputs(listing)
	if err != nil {
		t.Fatalf("the second build's inputs: %v", err)
	}
	want := []string{
		"go.work",
		"packages/daemon/go.mod",
		"packages/envoy/go.mod",
		"packages/envoy/internal/bus/bus.go",
		"packages/envoy/internal/lastseqfault/asks/asks.go",
		"packages/envoy/internal/lastseqfault/cuts/cuts.go",
		"packages/envoy/internal/lastseqfault/window/cmd/plan/main.go",
		"packages/envoy/internal/lastseqfault/window/window.go",
		"packages/envoy/internal/testnats/testdata/hooked/cuts/9e6ca93",
		"packages/envoy/internal/testnats/testdata/hooked/v2.15.4/server.patch",
		"packages/envoy/internal/testnats/testdata/hooked/v2.15.4/zz_measure_write.go",
		"packages/envoy/internal/testnats/testdata/hooked/zz_measure.go",
		"packages/envoy/natsversion/hubbuild.go",
		"packages/envoy/natsversion/natsversion.go",
		"packages/envoy/scripts/forced-order.sh",
		"packages/envoy/scripts/hooked-binaries.sh",
		"packages/envoy/scripts/hooked_binaries.bzl",
		"packages/envoy/scripts/lastseqfault-without-fix.sh",
		"packages/envoy/scripts/lastseqfault.bzl",
		"tools/go.mod",
	}
	if !slices.Equal(inputs, want) {
		t.Errorf("the second build's inputs are\n%s\nwant\n%s", strings.Join(inputs, "\n"), strings.Join(want, "\n"))
	}

	runfiles := func(t *testing.T, lacking ...string) string {
		dir := t.TempDir()
		for _, path := range want {
			if slices.Contains(lacking, path) {
				continue
			}
			full := filepath.Join(dir, filepath.FromSlash(path))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	for _, row := range []struct {
		name    string
		lacking []string
	}{
		{"runfiles that hold every input", nil},
		{"a target without the window's record", []string{"packages/envoy/internal/testnats/testdata/hooked/cuts/9e6ca93"}},
		{"a target without the shipped-fix records, which open the window", []string{"packages/envoy/internal/lastseqfault/asks/asks.go"}},
		{"a target without the minimum and general value, which reopen and end the window", []string{"packages/envoy/natsversion/hubbuild.go"}},
		{"a target without the wrapper", []string{"packages/envoy/scripts/forced-order.sh", "packages/envoy/scripts/lastseqfault-without-fix.sh"}},
		{"a target that declares only the window's and the second build's files", []string{"packages/envoy/internal/bus/bus.go"}},
		{"a target that declares Envoy's go.mod alone, without go.work", []string{"go.work"}},
		{"a target that declares Envoy's go.mod alone, without the daemon's", []string{"packages/daemon/go.mod", "tools/go.mod"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if missing := MissingInputs(runfiles(t, row.lacking...), inputs); !slices.Equal(missing, row.lacking) {
				t.Errorf("the self-check finds %v missing, want %v", missing, row.lacking)
			}
		})
	}
}

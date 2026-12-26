package rigdocker

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The checker must be able to fail: each bypass shape below is one finding, and the allowed forms
// are none.
const fixtureServices = `docker_daemon() { timeout 1 docker version; }
choose_rig_backend() { if docker_daemon 1; then rig_backend=docker; else rig_backend=host; fi; }
rig_docker() { timeout 1 docker "$@" || { until_true_stop="docker $1 did not end within 1 s"; printf 'rig_docker: %s\n' "$until_true_stop" >&2; }; }
svc_docker=docker
`

const (
	fixtureRoot      = `"$(realpath -e -- "$(dirname -- "${BASH_SOURCE[0]}")/../..")"/`
	skillFixtureRoot = `"$(realpath -e -- "$(dirname -- "${BASH_SOURCE[0]}")/../../../..")"/`
)

const fixtureRig = `# shellcheck source-path=SCRIPTDIR source=lib/rig-services.sh
. ` + fixtureRoot + `scripts/e2e/lib/rig-services.sh
# shellcheck source-path=SCRIPTDIR source=lib/extra.sh
. ` + fixtureRoot + `scripts/e2e/lib/extra.sh
rig_docker ps
command -v docker >/dev/null
[ "$rig_backend" = docker ]
docker ps
timeout 5 docker ps
until_true 5 "the bypass" docker ps
d=docker
"$d" info
sh -c "docker ps"
env A=1 docker ps
printf '%s\n' x | xargs docker rm
bash <<'SH'
docker ps
SH
fail "docker could not start the container"
probe() { "$d" ps; }
cross() { "$svc_docker" volume ls; }
trap 'docker rm -f x' EXIT
\docker ps
"${DOCKER:-docker}" ps
echo 'docker ps' | bash
timeout 5 "$d" ps
stop="docker $1 did not end"
report() { printf '%s\n' "$stop"; note "$d"; }
dc="docker compose"
$dc up
runit() { "$@"; }
runit "$d" ps
dw=$(command -v docker)
"$dw" ps
runit printf '%s\n' "$stop"
`

func sortedLocations(fs []finding) []string {
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		out = append(out, fmt.Sprintf("%s:%d", f.file, f.line))
	}
	slices.Sort(out)
	return out
}

func TestTheCheckerReportsEachBypassShape(t *testing.T) {
	v := judgeRigs(map[string]string{
		rigServices:                  fixtureServices,
		"scripts/e2e/fixture-rig.sh": fixtureRig,
		"scripts/e2e/lib/extra.sh":   "extra() { docker images; }\n",
	})
	want := []string{
		"scripts/e2e/fixture-rig.sh:10",
		"scripts/e2e/fixture-rig.sh:12",
		"scripts/e2e/fixture-rig.sh:13",
		"scripts/e2e/fixture-rig.sh:14",
		"scripts/e2e/fixture-rig.sh:15",
		"scripts/e2e/fixture-rig.sh:17",
		"scripts/e2e/fixture-rig.sh:20",
		"scripts/e2e/fixture-rig.sh:21",
		"scripts/e2e/fixture-rig.sh:22",
		"scripts/e2e/fixture-rig.sh:23",
		"scripts/e2e/fixture-rig.sh:24",
		"scripts/e2e/fixture-rig.sh:25",
		"scripts/e2e/fixture-rig.sh:26",
		"scripts/e2e/fixture-rig.sh:30",
		"scripts/e2e/fixture-rig.sh:32",
		"scripts/e2e/fixture-rig.sh:34",
		"scripts/e2e/fixture-rig.sh:35",
		"scripts/e2e/fixture-rig.sh:8",
		"scripts/e2e/fixture-rig.sh:9",
		"scripts/e2e/lib/extra.sh:1",
	}
	if got := sortedLocations(v.violations); !slices.Equal(got, want) || !slices.Equal(v.rigs, []string{"scripts/e2e/fixture-rig.sh"}) {
		t.Errorf("rigs %v, findings:\n%s\nwant:\n%s", v.rigs, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestTheCheckerDistinguishesDockerFromTheSkillRigTimeout(t *testing.T) {
	v := judgeRigs(map[string]string{
		skillRig: "docker_call 1 '' docker version\ndocker ps\nbounded_call 1 docker version\n",
	}, skillRig)
	want := []string{skillRig + ":2", skillRig + ":3"}
	if got := sortedLocations(v.violations); !slices.Equal(got, want) {
		t.Errorf("findings %v, want %v", v.violations, want)
	}
}

func TestTheCheckerReadsDockerWordsInAnAdapterPythonCall(t *testing.T) {
	const adapter = "scripts/e2e/lib/docker-call.sh"
	v := judgeRigs(map[string]string{
		rigServices: fixtureServices,
		"scripts/e2e/fixture-rig.sh": `. ` + fixtureRoot + `scripts/e2e/lib/rig-services.sh
. ` + fixtureRoot + `scripts/e2e/lib/docker-call.sh
rig_docker ps
`,
		adapter: `docker_call() { python3 "$docker_call_program" 1 /tmp '' docker; }` + "\n",
	})
	want := []string{adapter + ":1"}
	if got := sortedLocations(v.violations); !slices.Equal(got, want) {
		t.Errorf("findings %v, want %v", v.violations, want)
	}
}

// fixturePrelude is the rig each row below continues: the rigs' own launchers, with the shapes of
// their bodies, and a docker variable.
const fixturePrelude = `. ` + fixtureRoot + `scripts/e2e/lib/rig-services.sh
start_process() { local name=$1; shift; "$@" & }
start_with_settings() { local _name=$1; shift; start_process "$_name" exec_with_env "$@"; }
_held_exec() { local name=$2; shift 5; start_process "$name" python3 held-port.py -- "$@"; }
start_held() { _held_exec start_held "$1" "$3" --port-file "$1.port" "${@:4}"; }
start_kept() { _held_exec start_kept "$1" "$3" --from "$2.socket" "${@:4}"; }
bounded_call() { local seconds=$1; shift; timeout -s KILL "$seconds" "$@"; }
d=docker
`

type fixtureRow struct {
	name  string
	rig   string            // lines after fixturePrelude
	files map[string]string // other files of the tree, by path
	want  []string          // "rig:N", N counted from the row's first line; or another file's location
}

func judgeRows(t *testing.T, rows []fixtureRow) {
	preludeLines := uint(strings.Count(fixturePrelude, "\n"))
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			files := map[string]string{rigServices: fixtureServices, "scripts/e2e/fixture-rig.sh": fixturePrelude + r.rig}
			maps.Copy(files, r.files)
			got := []string{}
			for _, f := range judgeRigs(files).violations {
				if f.file == "scripts/e2e/fixture-rig.sh" {
					got = append(got, fmt.Sprintf("rig:%d", f.line-preludeLines))
				} else {
					got = append(got, fmt.Sprintf("%s:%d", f.file, f.line))
				}
			}
			slices.Sort(got)
			want := slices.Sorted(slices.Values(r.want))
			if !slices.Equal(got, want) {
				t.Errorf("findings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// Every command but the choke point, a lookup and the few that never run their arguments is taken
// to run them, so a docker program among its words is a finding however the command runs it. A
// function that gives a never-runs name a body that runs more, and hash -p with docker as its own
// word, are findings too.
func TestTheCheckerTakesEveryOtherCommandToRunItsArguments(t *testing.T) {
	judgeRows(t, []fixtureRow{
		{name: "start_with_settings", rig: "start_with_settings x A=1 -- \"$d\" ps\n", want: []string{"rig:1"}},
		{name: "start_held", rig: "start_held x port fd -- \"$d\" ps\n", want: []string{"rig:1"}},
		{name: "start_kept", rig: "start_kept x keeper fd -- \"$d\" ps\n", want: []string{"rig:1"}},
		{name: "held_exec", rig: "_held_exec start_held x fd --port-file x.port -- \"$d\" ps\n", want: []string{"rig:1"}},
		{name: "bounded_call_outside_the_skill_rig", rig: "bounded_call 5 \"$d\" ps\n", want: []string{"rig:1"}},
		{name: "with_broker_env", rig: "with_broker_env \"$d\" ps\n", want: []string{"rig:1"}},
		{name: "wrapper_of_timeout", rig: "w() { timeout 5 \"$@\"; }\nw \"$d\" ps\n", want: []string{"rig:2"}},
		{name: "wrapper_of_a_slice", rig: "v() { start_process x \"${@:2}\"; }\nv y \"$d\" ps\n", want: []string{"rig:2"}},
		{name: "global_flags_in_a_variable", rig: "dh=\"docker -H unix:///run/x.sock\"\n$dh ps\n", want: []string{"rig:2"}},
		{name: "compose_flags_in_a_variable", rig: "dcf=\"docker compose -f x.yml\"\n$dcf up\n", want: []string{"rig:2"}},
		{name: "for_loop", rig: "for x in jq docker; do \"$x\" ps; done\n", want: []string{"rig:1"}},
		{name: "read_from_a_here_string", rig: "read -r rd <<<docker\n\"$rd\" ps\n", want: []string{"rig:2"}},
		{name: "printf_v", rig: "printf -v pv %s docker\n\"$pv\" ps\n", want: []string{"rig:2"}},
		{name: "copied_variable", rig: "b=$d\n\"$b\" ps\n", want: []string{"rig:2"}},
		{name: "assignment_in_eval", rig: "eval 'e=docker'\n\"$e\" ps\n", want: []string{"rig:2"}},
		{name: "array_behind_a_wrapper", rig: "cmd=(timeout 5 docker ps)\n\"${cmd[@]}\"\n", want: []string{"rig:2"}},
		{name: "assign_default", rig: ": \"${dd:=docker}\"\n\"$dd\" ps\n", want: []string{"rig:1", "rig:2"}},
		{name: "inline_command_v", rig: "\"$(command -v docker)\" ps\n", want: []string{"rig:1"}},
		{name: "here_string_to_a_shell", rig: "bash <<<'docker ps'\n", want: []string{"rig:1"}},
		{name: "block_piped_to_a_shell", rig: "{ echo 'docker ps'; } | bash\n", want: []string{"rig:1"}},
		{name: "process_substitution_to_a_shell", rig: "bash <(printf '%s\\n' 'docker ps')\n", want: []string{"rig:1"}},
		{name: "heredoc_printed_into_bash_c", rig: "bash -c \"$(cat <<'SH'\ndocker ps\nSH\n)\"\n", want: []string{"rig:1"}},
		{name: "bash_lc", rig: "bash -lc 'cd /tmp && docker ps'\n", want: []string{"rig:1"}},
		{name: "command_line_for_tmux", rig: "tmux new-session -d \"cd /tmp; docker ps\"\n", want: []string{"rig:1"}},
		{name: "alias", rig: "shopt -s expand_aliases\nalias dk='docker -H unix:///run/x.sock'\ndk ps\n", want: []string{"rig:2"}},
		{name: "script_the_rig_runs", rig: "bash " + fixtureRoot + "scripts/e2e/lib/child.sh\n", files: map[string]string{"scripts/e2e/lib/child.sh": "docker ps\n"},
			want: []string{"scripts/e2e/lib/child.sh:1"}},
		{name: "script_run_from_outside_the_trees", rig: "bash " + fixtureRoot + "packages/other/run.sh\n", want: []string{"packages/other/run.sh:0"}},
		{name: "exported_variable_reaches_another_rig", rig: "export DK=docker\n", files: map[string]string{"scripts/e2e/other-rig.sh": ". " + fixtureRoot + "scripts/e2e/lib/rig-services.sh\n\"$DK\" ps\n"},
			want: []string{"scripts/e2e/other-rig.sh:2"}},
		{name: "note_defined_to_run_its_arguments", rig: "note() { \"$@\"; }\nnote \"$d\" ps\n", want: []string{"rig:1"}},
		{name: "fail_defined_to_eval_its_arguments", rig: "fail() { printf 'FAIL: %s\\n' \"$*\" >&2; eval \"$*\"; exit 1; }\nfail \"$d ps\"\n",
			want: []string{"rig:1"}},
		{name: "hash_p", rig: "hash -p \"$(command -v docker)\" dk\ndk ps\n", want: []string{"rig:1"}},
	})
}

// A docker program a command only prints, tests, looks up or holds is text, a note or fail a rig
// defines as printing stays a message, and a variable of one rig's shell does not reach another rig
// that sources the same library.
func TestTheCheckerKeepsTextQuiet(t *testing.T) {
	judgeRows(t, []fixtureRow{
		{name: "until_true_stop", rig: "note \"$until_true_stop\"\nprintf 'rig_docker: %s\\n' \"$until_true_stop\" >&2\n[ -z \"$until_true_stop\" ]\n"},
		{name: "rig_backend", rig: "printf '%s' \"$rig_backend\"\n"},
		{name: "printed_assignment", rig: "shown=\"docker -H unix:///run/x.sock\"\necho \"$shown\"\nprintf '%s\\n' \"$shown\"\n"},
		{name: "messages_defined_as_printing", rig: "note() { printf '   %s\\n' \"$*\"; }\nfail() { note \"FAIL: $*\" >&2; exit 1; }\nnote \"$d\" ps\nfail \"$d did not answer\"\n"},
		{name: "lookups", rig: "command -v docker >/dev/null\ncommand -V docker\ntype -P docker\nwhich docker\nhash docker\n"},
		{name: "variable_of_another_rig", rig: "for tool in jq docker; do command -v \"$tool\" >/dev/null; done\n",
			files: map[string]string{"scripts/e2e/other-rig.sh": ". " + fixtureRoot + "scripts/e2e/lib/rig-services.sh\nview_tool \"$tool\"\n"}},
	})
}

func TestTheCheckerFailsClosedOnARigFileItCannotReadOrName(t *testing.T) {
	const broken = "scripts/e2e/broken.sh"
	files := map[string]string{
		rigServices: fixtureServices,
		"scripts/e2e/fixture-rig.sh": `. ` + fixtureRoot + `scripts/e2e/lib/rig-services.sh
. ` + fixtureRoot + `scripts/e2e/lib/missing.sh
. "$somewhere"
. ` + fixtureRoot + `packages/other/lib.sh
`,
		broken: ". " + fixtureRoot + "scripts/e2e/lib/rig-services.sh\nif then\n",
	}
	v := judgeRigs(files)
	want := []string{
		"packages/other/lib.sh:0",
		"scripts/e2e/broken.sh:0",
		"scripts/e2e/fixture-rig.sh:3",
		"scripts/e2e/lib/missing.sh:0",
	}
	if got := sortedLocations(v.violations); !slices.Equal(got, want) {
		t.Errorf("findings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !slices.ContainsFunc(v.violations, func(f finding) bool {
		return f.file == broken && strings.Contains(f.why, "shell parser")
	}) {
		t.Errorf("no parse error for the automatically discovered malformed rig: %v", v.violations)
	}
	files[broken] = "if then\n"
	if v := judgeRigs(files); slices.ContainsFunc(v.violations, func(f finding) bool { return f.file == broken }) {
		t.Errorf("reported the unrelated malformed shell file as a rig: %v", v.violations)
	}
}

func TestTheCheckerRequiresTheNamedChildScript(t *testing.T) {
	const child = "packages/pi-legion/scripts/skill-scenarios/review-fixture/child.sh"
	const invocation = `bash -- ` + skillFixtureRoot + child
	const afterDash = `bash - ` + skillFixtureRoot + child
	const rootChild = `bash ` + skillFixtureRoot + child
	const fromScript = `"$(realpath -e -- "$(dirname -- "${BASH_SOURCE[0]}")")"/`
	const hereChild = "scripts/e2e/lib/rig.sh"
	scriptDir := path.Dir(skillRig)
	for _, tc := range []struct {
		name      string
		rig       string
		body      string
		alternate string
		want      []string
	}{
		{name: "missing", rig: invocation, want: []string{child + ":0"}},
		{name: "missing sh with flags", rig: `sh -e -- ` + fromScript + `review-fixture/child.sh`, want: []string{child + ":0"}},
		{name: "missing after bash plus option", rig: `bash +e ` + skillFixtureRoot + child, want: []string{child + ":0"}},
		{name: "missing after bash single dash", rig: afterDash, want: []string{child + ":0"}},
		{
			name: "missing after bash single dash with readable alternate", rig: afterDash,
			alternate: path.Join(scriptDir, child), want: []string{child + ":0"},
		},
		{name: "harmless after bash single dash", rig: afterDash, body: "exit 0\n"},
		{
			name: "missing root child with readable alternate", rig: invocation,
			alternate: path.Join(scriptDir, child), want: []string{child + ":0"},
		},
		{
			name: "missing script-directory child with readable alternate", rig: `bash ` + fromScript + hereChild,
			alternate: hereChild, want: []string{path.Join(scriptDir, hereChild) + ":0"},
		},
		{
			name:      "missing computed dirname child with readable alternate",
			rig:       `bash "$(dirname -- "${BASH_SOURCE[0]}")/` + hereChild + `"`,
			alternate: hereChild, want: []string{skillRig + ":1"},
		},
		{
			name:      "unquoted dirname script child with readable alternate",
			rig:       `bash "$(dirname ${BASH_SOURCE[0]})/` + hereChild + `"`,
			alternate: hereChild, want: []string{skillRig + ":1"},
		},
		{name: "missing absolute checkout child", rig: rootChild, want: []string{child + ":0"}},
		{
			name: "missing absolute checkout child with readable alternate", rig: rootChild,
			alternate: path.Join(scriptDir, child), want: []string{child + ":0"},
		},
		{name: "harmless absolute checkout child", rig: rootChild, body: "exit 0\n"},
		{name: "raw Docker in absolute checkout child", rig: rootChild, body: "docker ps\n", want: []string{child + ":1"}},
		{
			name: "raw Docker in absolute checkout child with readable alternate", rig: rootChild,
			body: "docker ps\n", alternate: path.Join(scriptDir, child), want: []string{child + ":1"},
		},
		{
			name: "harmless absolute checkout child with readable alternate", rig: rootChild,
			body: "exit 0\n", alternate: path.Join(scriptDir, child),
		},
		{
			name: "raw Docker in a literal script subdirectory",
			rig:  `bash ` + fromScript + `review-fixture/child.sh`,
			body: "docker ps\n", want: []string{child + ":1"},
		},
		{name: "raw Docker", rig: invocation, body: "docker ps\n", want: []string{child + ":1"}},
		{name: "harmless", rig: invocation, body: "exit 0\n"},
		{name: "shell string argument", rig: `bash -c ':' "$root/` + child + `"`},
		{name: "unmarked runtime path", rig: `bash "$scratch/review-fixture/child.sh"`, want: []string{skillRig + ":1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{skillRig: tc.rig}
			if tc.body != "" {
				files[child] = tc.body
			}
			if tc.alternate != "" {
				files[tc.alternate] = "exit 0\n"
			}
			v := judgeRigs(files, skillRig)
			if got := sortedLocations(v.violations); !slices.Equal(got, tc.want) {
				t.Errorf("judged %v, findings %v, want %v", v.judged, got, tc.want)
			}
			if tc.alternate != "" && slices.Contains(v.judged, tc.alternate) {
				t.Errorf("judged the alternate %s, which the shell does not open", tc.alternate)
			}
		})
	}
}

func TestTheCheckerRefusesUnanchoredChildSites(t *testing.T) {
	const child = "scripts/e2e/lib/review-child.sh"
	const sibling = "packages/pi-legion/scripts/skill-scenarios/review-child.sh"
	for _, tc := range []struct {
		name, script string
		line         uint
	}{
		{"bash_plus_option", `bash +e "$root/` + child + `"`, 1},
		{"hiding_script_directory_copy", `bash "$root/` + child + `"`, 1},
		{"hiding_checkout_copy", `bash "$here/` + child + `"`, 1},
		{"bash_single_dash", `bash - "$root/` + child + `"`, 1},
		{"dirname_of_current_script", `bash "$(dirname -- "$0")/review-child.sh"`, 1},
		{"dirname_of_readme", `bash "$(dirname -- README.md)/` + child + `"`, 1},
		{"unquoted_current_script_expansion", `bash "$(dirname ${BASH_SOURCE[0]})/review-child.sh"`, 1},
		{"parent_through_symlink", `bash "$(dirname -- hop/../README.md)/` + child + `"`, 1},
		{"preceding_cd", "cd -- packages/pi-legion/scripts/skill-scenarios || exit\nbash ./" + child, 2},
		{"cd_via_function", "go_there() { cd -- packages/pi-legion/scripts/skill-scenarios; }\ngo_there || exit\nbash ./" + child, 3},
		{"quote_moved_outside_suffix", `bash "$(dirname -- "$0")"/review-child.sh`, 1},
		{"environment_operand_without_suffix", `bash "$CHILD"`, 1},
		{"unanchored_source", `source "$here/review-child.sh"`, 1},
		{"unanchored_dot", `. "$here/review-child.sh"`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{
				skillRig: tc.script + "\n",
				child:    "exit 0\n", sibling: "exit 0\n",
				path.Join(path.Dir(skillRig), child): "exit 0\n",
			}
			switch tc.name {
			case "hiding_script_directory_copy":
				delete(files, child)
			case "hiding_checkout_copy":
				delete(files, path.Join(path.Dir(skillRig), child))
			}
			if tc.name == "cd_via_function" {
				files[path.Join(path.Dir(skillRig), child)] = "docker ps\n"
			}
			v := judgeRigs(files, skillRig)
			if len(v.violations) != 1 || v.violations[0].file != skillRig || v.violations[0].line != tc.line ||
				!strings.Contains(v.violations[0].why, "literal") || !strings.Contains(v.violations[0].why, "rigdocker: external") {
				t.Errorf("findings %v; want a literal-path refusal with marker guidance at %s:%d", v.violations, skillRig, tc.line)
			}
			if !slices.Equal(v.judged, []string{skillRig}) {
				t.Errorf("judged %v; want only the caller", v.judged)
			}
		})
	}
}

func TestTheCheckerFailsOnARootItCannotRead(t *testing.T) {
	v := judgeRigs(map[string]string{
		rigServices:                  fixtureServices,
		"scripts/e2e/fixture-rig.sh": ". " + fixtureRoot + "scripts/e2e/lib/rig-services.sh\n",
	}, skillRig)
	want := []string{skillRig + ":0"}
	if got := sortedLocations(v.violations); !slices.Equal(got, want) || slices.Contains(v.judged, skillRig) {
		t.Errorf("judged %v, findings:\n%s\nwant:\n%s", v.judged, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// An entry rig that moved out of the judged trees, or no longer sources rig-services.sh, is UNKNOWN
// even though the lib file that still sources it keeps the count of rigs up.
func TestTheCheckerNamesAnEntryRigItDidNotJudge(t *testing.T) {
	const sourcesServices = ". " + fixtureRoot + "scripts/e2e/lib/rig-services.sh\nrig_docker ps\n"
	files := map[string]string{
		rigServices:                          fixtureServices,
		"scripts/e2e/lib/tmux-deployment.sh": ". " + `"$(realpath -e -- "$(dirname -- "${BASH_SOURCE[0]}")")"/rig-services.sh` + "\n",
	}
	for _, e := range entryRigs {
		files[e] = sourcesServices
	}
	if got := unknown(judgeRigs(files), entryRigs); len(got) != 0 {
		t.Errorf("with every entry rig: %v; want none", got)
	}
	delete(files, "scripts/e2e/single-node-acceptance.sh")
	files["scripts/single-node-acceptance.sh"] = sourcesServices
	const moved = "scripts/e2e/single-node-acceptance.sh"
	if got := unknown(judgeRigs(files), entryRigs); len(got) != 1 || !strings.HasPrefix(got[0], moved+" ") {
		t.Errorf("with single-node-acceptance.sh moved: %v; want only a finding naming %s", got, moved)
	}
}

func TestTheCheckerFindsNoRigWhereNothingSourcesRigServices(t *testing.T) {
	v := judgeRigs(map[string]string{"scripts/e2e/lonely.sh": "docker ps\n"})
	if len(v.rigs) != 0 || v.dockerWords != 0 {
		t.Errorf("rigs %v, docker words %d; want none", v.rigs, v.dockerWords)
	}
}

func TestExternalSitesAreCountedAndNamed(t *testing.T) {
	const mark = "# rigdocker: external chosen-child - The caller selects the label's helper.\n"
	const call = `bash "$label/helper.sh"` + "\n"
	expected := map[string]externalCall{"chosen-child": {skillRig, commandDigest(strings.TrimSuffix(call, "\n"))}}
	scan := func(script string) verdict {
		return judgeRigs(map[string]string{skillRig: script}, skillRig)
	}
	added := scan(mark + call + "# rigdocker: external extra-child - The second label supplies its own helper.\n" + call)
	if diff := externalChanges(added.external, expected); len(diff) != 2 || !strings.Contains(diff[1], skillRig+":4") {
		t.Errorf("new site not named: %v", diff)
	}
	removed := scan(call)
	if diff := externalChanges(removed.external, expected); len(diff) != 2 || !strings.Contains(diff[1], "chosen-child") || len(removed.violations) != 1 {
		t.Errorf("removed site not named and refused: %v, %v", diff, removed.violations)
	}
	valid := scan(mark + call)
	if diff := externalChanges(valid.external, expected); len(diff) != 0 || len(valid.violations) != 0 {
		t.Errorf("valid external call refused: %v, %v", diff, valid.violations)
	}
	local := scan(mark + `bash "$(dirname -- "${BASH_SOURCE[0]}")/review-local-child.sh"` + "\n")
	if diff := externalChanges(local.external, expected); len(diff) != 1 || !strings.Contains(diff[0], skillRig+":2") {
		t.Errorf("marked command changed to a checkout child but was not named for review: %v", diff)
	}
	const other = "scripts/e2e/other-rig.sh"
	moved := judgeRigs(map[string]string{other: mark + call}, other)
	if diff := externalChanges(moved.external, expected); len(diff) != 1 || !strings.Contains(diff[0], other+":2") {
		t.Errorf("marked command moved to another caller but was not named for review: %v", diff)
	}
	for _, script := range []string{
		"# rigdocker: external chosen-child - unresolvable\n" + call,
		mark + "bash ./scripts/e2e/child.sh\n",
		mark + "\n" + call,
	} {
		got := scan(script)
		if len(got.external) != 0 || len(got.violations) == 0 {
			t.Errorf("accepted invalid marker in %q: %+v", script, got)
		}
	}
}

func TestTheCheckerRejectsSymlinkedDirectoriesInLiteralPaths(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "scripts/e2e/real"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(root, "scripts/e2e/alias")); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		skillRig:                     "bash " + skillFixtureRoot + "scripts/e2e/alias/child.sh\nbash " + skillFixtureRoot + "scripts/e2e/real/child.sh\n",
		"scripts/e2e/alias/child.sh": "docker ps\n",
		"scripts/e2e/real/child.sh":  "docker ps\n",
	}
	got := judgeRigsAt(root, files, skillRig)
	want := []string{skillRig + ":1", "scripts/e2e/real/child.sh:1"}
	if !slices.Equal(sortedLocations(got.violations), want) || slices.Contains(got.judged, "scripts/e2e/alias/child.sh") {
		t.Errorf("findings %v, judged %v; want refusal at the caller and a Docker finding in the real file", got.violations, got.judged)
	}
}

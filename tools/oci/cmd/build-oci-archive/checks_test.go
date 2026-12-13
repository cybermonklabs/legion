package main

import (
	"slices"
	"strings"
	"testing"
)

// A command line the program cannot run exits 2 before any command runs: a flag left out or
// given empty, a base flag without its other two, a build argument the program gives itself or
// one given twice, and a Dockerfile outside the checkout.
func TestACommandLineMissingOrMisgivingAValueIsAUsageError(t *testing.T) {
	base := func(r *rig) []string {
		return []string{"--base-archive", r.path("base", "base.oci.tar"), "--base-metadata", r.path("base", "base.metadata.json"), "--base-name", baseName}
	}
	cases := map[string]func(r *rig) []string{
		"base_archive_alone": func(r *rig) []string { return r.args(base(r)[:2]...) },
		"base_without_name":  func(r *rig) []string { return r.args(base(r)[:4]...) },
		"empty_base_name":    func(r *rig) []string { return withFlag(r.args(base(r)...), "base-name", "") },
		"epoch_as_build_arg": func(r *rig) []string { return r.args("--build-arg", "SOURCE_DATE_EPOCH=0") },
		"build_marker_as_build_arg": func(r *rig) []string {
			return r.args("--build-arg", "DISPATCH_BUILD="+syntheticCommit)
		},
		"base_as_build_arg_beside_a_base": func(r *rig) []string {
			return r.args(append([]string{"--build-arg", "BASE=registry.example/base"}, base(r)...)...)
		},
		"build_arg_twice":                 func(r *rig) []string { return r.args("--build-arg", "APP_VERSION=2") },
		"build_arg_without_value":         func(r *rig) []string { return r.args("--build-arg", "APP_VERSION") },
		"dockerfile_outside_the_checkout": func(r *rig) []string { return withFlag(r.args(), "dockerfile", "../Dockerfile") },
		"positional_argument":             func(r *rig) []string { return r.args("packages/app") },
	}
	for _, name := range []string{"checkout-marker", "dockerfile", "context", "identity", "runtimeids", "builder-config", "inputs", "out", "metadata"} {
		cases["no_"+name] = func(r *rig) []string { return withoutFlag(r.args(), name) }
		cases["empty_"+name] = func(r *rig) []string { return withFlag(r.args(), name, "") }
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			got := r.run(args(r))
			if got.code != 2 || !strings.Contains(got.stderr, "usage: build-oci-archive") {
				t.Fatalf("run = %d, stderr %q; want 2 with the usage", got.code, got.stderr)
			}
			if calls := r.calls(); calls != nil {
				t.Fatalf("a usage error ran %q", calls)
			}
			r.requireEmpty(r.path("out"), r.path("tmp"))
		})
	}
}

// The inputs file must be one JSON array of objects with exactly the string fields name and path.
func TestAnInputsListWithMalformedJSONIsRefusedBeforeAnyCommandRuns(t *testing.T) {
	for _, test := range []struct {
		name, input, refusal string
	}{
		{"empty", "", "no JSON array"},
		{"checkout_lines", "packages/app/main.go\n", "no JSON array"},
		{"object", `{"name":"source","path":"packages/app/main.go"}`, "no JSON array"},
		{"null", `null`, "name no file"},
		{"null_entry", `[null]`, "no JSON object"},
		{"string_entry", `["packages/app/main.go"]`, "no JSON object"},
		{"number_name", `[{"name":1,"path":"packages/app/main.go"}]`, "name that is no string"},
		{"number_path", `[{"name":"source","path":1}]`, "path that is no string"},
		{"missing_name", `[{"path":"packages/app/main.go"}]`, "must hold only name and path"},
		{"missing_path", `[{"name":"source"}]`, "must hold only name and path"},
		{"unknown_field", `[{"name":"source","path":"packages/app/main.go","other":"ignored"}]`, "must hold only name and path"},
		{"duplicate_field", `[{"name":"source","path":"packages/app/main.go","path":"packages/app/Dockerfile"}]`, "holds path twice"},
		{"trailing_value", `[{"name":"source","path":"packages/app/main.go"}] []`, "no JSON array"},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRig(t)
			r.inputsJSON = []byte(test.input)
			r.requireRefused(r.run(r.args()), test.refusal)
			if calls := r.calls(); calls != nil {
				t.Fatalf("a malformed inputs list ran %q", calls)
			}
		})
	}
}

// Each identity.json value that is empty or not of its form is refused by its key, before any
// command runs, and so is an identity.json that is not exactly the five string keys.
func TestIdentityJSONRefusesAnEmptyOrMalformedValueByItsKey(t *testing.T) {
	identity := strings.Repeat("0123456789abcdef", 4)
	type value struct{ name, key, value string }
	values := []value{
		{"empty", "SOURCE_DATE_EPOCH", ""},
		{"negative", "SOURCE_DATE_EPOCH", "-1"},
		{"fraction", "SOURCE_DATE_EPOCH", "1765450000.5"},
		{"leading_space", "SOURCE_DATE_EPOCH", " 1765450000"},
		{"empty", "DISPATCH_BUILD", ""},
		{"short_commit", "DISPATCH_BUILD", syntheticCommit[:39]},
		{"upper_case_commit", "DISPATCH_BUILD", strings.ToUpper(syntheticCommit)},
		{"branch", "DISPATCH_BUILD", "feature-branch"},
		{"publishing_form_without_attempt", "DISPATCH_BUILD", syntheticCommit + ".12345678901"},
		{"publishing_form_with_a_word", "DISPATCH_BUILD", syntheticCommit + ".run.1"},
	}
	for _, name := range runtimeNames {
		key := "LEGION_ID_" + name
		values = append(values,
			value{"empty", key, ""},
			value{"no_version", key, "sha256:" + identity},
			value{"other_version", key, "v2:sha256:" + identity},
			value{"short_digest", key, "v1:sha256:" + identity[:63]},
			value{"upper_case_digest", key, "v1:sha256:" + strings.ToUpper(identity)},
		)
	}
	for _, test := range values {
		t.Run(test.key+"/"+test.name, func(t *testing.T) {
			r := newRig(t)
			r.identity[test.key] = test.value
			got := r.run(r.args())
			r.requireRefused(got, test.key)
			// A value too short to tell apart from text a path may hold is not looked for.
			if len(test.value) >= 8 && strings.Contains(got.stderr, test.value) {
				t.Fatalf("the refusal printed the value: %q", got.stderr)
			}
			if calls := r.calls(); calls != nil {
				t.Fatalf("a refused identity.json ran %q", calls)
			}
		})
	}
	for _, test := range []struct {
		name, key string
		edit      func(r *rig)
	}{
		{"missing_key", "LEGION_ID_BUILDX", func(r *rig) { delete(r.identity, "LEGION_ID_BUILDX") }},
		{"unknown_key", "LEGION_ID_COMPOSE", func(r *rig) { r.identity["LEGION_ID_COMPOSE"] = syntheticIdentity("COMPOSE") }},
		{"number", "SOURCE_DATE_EPOCH", func(r *rig) {
			r.identityJSON = []byte(strings.Replace(string(r.identityJSONOf()), `"SOURCE_DATE_EPOCH":"1765450000"`, `"SOURCE_DATE_EPOCH":1765450000`, 1))
		}},
		{"key_twice", "SOURCE_DATE_EPOCH", func(r *rig) {
			r.identityJSON = []byte(strings.Replace(string(r.identityJSONOf()), `{`, `{"SOURCE_DATE_EPOCH":"1765450001",`, 1))
		}},
		{"no_object", "no JSON object", func(r *rig) { r.identityJSON = []byte(`["SOURCE_DATE_EPOCH"]`) }},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRig(t)
			test.edit(r)
			got := r.run(r.args())
			r.requireRefused(got, test.key)
			if calls := r.calls(); calls != nil {
				t.Fatalf("a refused identity.json ran %q", calls)
			}
		})
	}
}

// The publishing form of DISPATCH_BUILD is a build marker as much as a commit is, and the metadata
// names whichever identity.json holds.
func TestIdentityJSONTakesEitherFormOfTheBuildMarker(t *testing.T) {
	for _, marker := range []string{syntheticCommit, syntheticCommit + ".12345678901.2"} {
		t.Run(marker, func(t *testing.T) {
			r := newRig(t)
			r.identity["DISPATCH_BUILD"] = marker
			if got := r.requireBuilt(r.run(r.args()))["DISPATCH_BUILD"]; got != marker {
				t.Fatalf("the metadata's DISPATCH_BUILD = %q; want %q", got, marker)
			}
		})
	}
}

// A builder whose measured identity differs from identity.json's is refused before the build,
// naming each identity that drifted and no other, and printing no identity's value.
func TestABuilderThatDriftedFromIdentityJSONIsRefusedByName(t *testing.T) {
	for _, drifted := range [][]string{{"LEGION_ID_BUILDX"}, {"LEGION_ID_DOCKER_SERVER", "LEGION_ID_BUILDKIT"}} {
		t.Run(strings.Join(drifted, "+"), func(t *testing.T) {
			r := newRig(t)
			for _, key := range drifted {
				r.measured[key] = syntheticIdentity("another " + key)
			}
			got := r.run(r.args())
			r.requireRefused(got, "runtimeids measures another")
			for _, name := range runtimeNames {
				key := "LEGION_ID_" + name
				if strings.Contains(got.stderr, key) != slices.Contains(drifted, key) {
					t.Fatalf("the refusal %q names %s wrongly; the drifted identities are %v", got.stderr, key, drifted)
				}
				if strings.Contains(got.stderr, r.identity[key]) || strings.Contains(got.stderr, r.measured[key]) {
					t.Fatalf("the refusal printed a value of %s: %q", key, got.stderr)
				}
			}
			if r.didBuild() {
				t.Fatal("a drifted builder built")
			}
		})
	}
}

// A builder.json the program cannot reach the builder by is refused by its key before any command
// runs: the empty docker and docker_config the repository rule writes for a Bazel command whose
// environment had no docker on PATH, or neither DOCKER_CONFIG nor HOME; a relative or unclean
// docker; a relative docker_config; an empty docker_host; a builder that is no builder name; a
// missing or unknown key; a builder.json that is no object of strings; and a missing builder.json.
func TestABuilderConfigThatReachesNoBuilderIsRefusedBeforeAnyCommandRuns(t *testing.T) {
	for _, test := range []struct {
		name, refusal string
		edit          func(r *rig) []string
	}{
		{"no_docker_on_the_path", "names no docker client", func(r *rig) []string {
			r.builderConfig["docker"] = ""
			return r.args()
		}},
		{"relative_docker", "no clean absolute path", func(r *rig) []string {
			r.builderConfig["docker"] = "stubs/docker"
			return r.args()
		}},
		{"unclean_docker", "no clean absolute path", func(r *rig) []string {
			r.builderConfig["docker"] = r.path("stubs") + "/../stubs/docker"
			return r.args()
		}},
		{"no_docker_config", "names no docker_config", func(r *rig) []string {
			r.builderConfig["docker_config"] = ""
			return r.args()
		}},
		{"relative_docker_config", "which is no absolute path", func(r *rig) []string {
			r.builderConfig["docker_config"] = ".docker"
			return r.args()
		}},
		{"empty_docker_host", "holds an empty docker_host", func(r *rig) []string {
			r.builderConfig["docker_host"] = ""
			return r.args()
		}},
		{"empty_builder", "names no buildx builder", func(r *rig) []string {
			r.builderConfig["builder"] = ""
			return r.args()
		}},
		{"builder_with_a_space", "names no buildx builder", func(r *rig) []string {
			r.builderConfig["builder"] = "legion oci"
			return r.args()
		}},
		{"missing_key", "has no docker_config", func(r *rig) []string {
			delete(r.builderConfig, "docker_config")
			return r.args()
		}},
		{"unknown_key", `holds the key "HOME"`, func(r *rig) []string {
			r.builderConfig["HOME"] = r.path("home")
			return r.args()
		}},
		{"no_object", "no JSON object", func(r *rig) []string {
			r.builderConfigJSON = []byte(`["legion-oci"]`)
			return r.args()
		}},
		{"missing_file", "no such file", func(r *rig) []string {
			return withFlag(r.args(), "builder-config", r.path("execroot", "gone.json"))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRig(t)
			args := test.edit(r)
			r.requireRefused(r.run(args), test.refusal)
			if calls := r.calls(); calls != nil {
				t.Fatalf("a refused builder.json ran %q", calls)
			}
		})
	}
}

// Each of the five commands a build runs (the measurement, the inspect, the two version reads and
// the build) runs the docker client and runtimeids by the paths builder.json and the command line
// give, in the environment builder.json makes and no other: the program's own PATH holds neither
// program, and the stand-ins refuse its HOME and every other variable of its own. DOCKER_HOST
// reaches them where builder.json names it, and is unset where it names none.
func TestEachCommandRunsInTheEnvironmentOfBuilderJSONAlone(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(r *rig)
	}{
		{"docker_host", func(r *rig) {}},
		{"no_docker_host", func(r *rig) { delete(r.builderConfig, "docker_host") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRig(t)
			test.edit(r)
			r.requireBuilt(r.run(r.args()))
			calls := r.calls()
			want := []string{
				"runtimeids DOCKER_SERVER BUILDX BUILDKIT",
				"docker buildx inspect " + builderUnderTest,
				"docker buildx version",
				"docker version --format {{.Server.Version}}",
				"docker buildx build --builder " + builderUnderTest + " ",
			}
			if len(calls) != len(want) {
				t.Fatalf("the calls = %q; want the %d commands %q", calls, len(want), want)
			}
			for i := range want {
				if !strings.HasPrefix(calls[i], want[i]) {
					t.Fatalf("call %d = %q; want %q", i+1, calls[i], want[i])
				}
			}
		})
	}
}

// BuildKit before v0.13.0, a pre-release of v0.13.0 among them, and a builder that reports no
// BuildKit version are refused before the build; v0.13.0 builds. Each inspect is the native
// capture with its version line changed (synthetic).
func TestABuilderBelowBuildKitV0130IsRefusedAndV0130Builds(t *testing.T) {
	const native = "BuildKit version:      v0.33.1"
	for _, test := range []struct {
		name, line, refusal string
	}{
		{"v0.12.5", "BuildKit version:      v0.12.5", "older than v0.13.0"},
		{"v0.12.0", "BuildKit version:      v0.12.0", "older than v0.13.0"},
		{"v0.13.0-rc1", "BuildKit version:      v0.13.0-rc1", "older than v0.13.0"},
		{"missing", "", "reports no BuildKit version"},
		{"v0.13.0", "BuildKit version:      v0.13.0", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRig(t)
			if !strings.Contains(r.inspect, native) {
				t.Fatalf("the native capture has no line %q", native)
			}
			r.inspect = strings.Replace(r.inspect, native, test.line, 1)
			got := r.run(r.args())
			if test.refusal != "" {
				r.requireRefused(got, test.refusal)
				if r.didBuild() {
					t.Fatal("an old BuildKit built")
				}
				return
			}
			if version := r.requireBuilt(got)["buildkit_version"]; version != "v0.13.0" {
				t.Fatalf("the metadata's buildkit_version = %q; want v0.13.0", version)
			}
		})
	}
}

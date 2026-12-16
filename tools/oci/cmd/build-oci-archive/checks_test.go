package main

import (
	"strings"
	"testing"
)

// A command line the program cannot run exits 2 before any command runs: no subcommand, another
// subcommand, a flag left out or given empty, a positional argument, and --out and --metadata
// naming one file.
func TestACommandLineMissingOrMisgivingAValueIsAUsageError(t *testing.T) {
	cases := map[string]func(r *rig, config string) []string{
		"no_subcommand":       func(r *rig, config string) []string { return nil },
		"unknown_subcommand":  func(r *rig, config string) []string { return []string{"load"} },
		"positional_argument": func(r *rig, config string) []string { return r.buildArgs(config, "packages/app") },
		"out_is_metadata": func(r *rig, config string) []string {
			return []string{"build", "--config", config, "--out", r.out, "--metadata", r.out}
		},
		"out_in_a_comma_directory": func(r *rig, config string) []string {
			return []string{"build", "--config", config, "--out", r.path("a,b", "x.tar"), "--metadata", r.meta}
		},
		"contexts_without_unpack_to": func(r *rig, config string) []string {
			return []string{"contexts", "--config", config, "--execroot", r.execroot}
		},
	}
	for _, name := range []string{"config", "out", "metadata"} {
		cases["no_"+name] = func(r *rig, config string) []string { return withoutFlag(r.buildArgs(config), name) }
		cases["empty_"+name] = func(r *rig, config string) []string { return withFlag(r.buildArgs(config), name, "") }
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			config := r.write()
			got := r.run(args(r, config)...)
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

// A config that is not the form oci_archive writes is refused before any command runs.
func TestAConfigOfAnotherFormIsRefusedBeforeAnyCommandRuns(t *testing.T) {
	for _, test := range []struct {
		name, refusal string
		edit          func(c *config)
	}{
		{"no_context_tar", "context_tar is empty", func(c *config) { c.ContextTar = "" }},
		{"dockerfile_outside", `dockerfile "../Dockerfile" is no clean path inside the context`, func(c *config) { c.Dockerfile = "../Dockerfile" }},
		{"unknown_kind", `is of kind "tar"`, func(c *config) { c.Contexts[1].Kind = "tar" }},
		{"named_twice", "is named twice", func(c *config) { c.Contexts = append(c.Contexts, c.Contexts[1]) }},
		{"arg_twice", "is given by build_args and by build_arg_files", func(c *config) { c.BuildArgs["LEGION_CONTRACT_ORDER"] = "x" }},
		{"bad_platform", `platform "amd64" is no`, func(c *config) { c.Platform = "amd64" }},
		{"bad_epoch", `source_date_epoch "-1" is no whole number`, func(c *config) { c.SourceDateEpoch = "-1" }},
		{"unpinned_builder", "is no image reference pinned by @sha256", func(c *config) { c.BuilderImage = "moby/buildkit:buildx-stable-1" }},
		{"no_deadline", "deadline_seconds 0 is not above 0", func(c *config) { c.DeadlineSeconds = 0 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRig(t)
			test.edit(&r.cfg)
			r.requireRefused(r.build(), test.refusal)
			if calls := r.calls(); calls != nil {
				t.Fatalf("a refused config ran %q", calls)
			}
		})
	}
	r := newRig(t)
	config := r.write()
	writeFile(t, config, `{"context_tar":"x","identity":"y"}`, 0o644)
	r.requireRefused(r.run(r.buildArgs(config)...), `unknown field "identity"`)
}

// BuildKit before v0.13.0, a pre-release of v0.13.0 among them, and a builder that reports no
// BuildKit version are refused before the build; v0.13.0 builds. So is a builder that reports
// another image than the one it was made with. Each inspect is the native capture with one line
// changed (synthetic).
func TestABuilderBelowBuildKitV0130IsRefusedAndV0130Builds(t *testing.T) {
	const native = "BuildKit version:      v0.33.1"
	for _, test := range []struct {
		name, from, to, refusal string
	}{
		{"v0.12.5", native, "BuildKit version:      v0.12.5", "older than v0.13.0"},
		{"v0.13.0-rc1", native, "BuildKit version:      v0.13.0-rc1", "older than v0.13.0"},
		{"missing", native, "", "reports no BuildKit version"},
		{"docker_driver", "Driver:        docker-container", "Driver:        docker", `runs the BuildKit image "", not`},
		{"another_image", "cec9f139f45e93c5c69c60f8b07cfad9f43f4ef6b6a6cd917527fea5ff2e3dea", strings.Repeat("e", 64), "runs the BuildKit image"},
		{"v0.13.0", native, "BuildKit version:      v0.13.0", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := newRig(t)
			if !strings.Contains(r.inspect, test.from) {
				t.Fatalf("the native capture has no %q", test.from)
			}
			r.inspect = strings.Replace(r.inspect, test.from, test.to, 1)
			got := r.build()
			if test.refusal == "" {
				r.requireBuilt(got)
				return
			}
			r.requireRefused(got, test.refusal)
			if r.call("docker buildx build ") != "" {
				t.Fatal("a refused builder built")
			}
			if r.call("docker buildx rm ") == "" {
				t.Fatal("a refused builder was not removed")
			}
		})
	}
}

// buildArgs is the build command line of the rig's config, then extra.
func (r *rig) buildArgs(config string, extra ...string) []string {
	return append([]string{"build", "--config", config, "--out", r.out, "--metadata", r.meta}, extra...)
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
	out := append([]string(nil), args...)
	for i := range out[:len(out)-1] {
		if out[i] == "--"+name {
			out[i+1] = value
		}
	}
	return out
}

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const nativeBuildkitImage = "ghcr.io/cybermonklabs/legion/ci@sha256:cec9f139f45e93c5c69c60f8b07cfad9f43f4ef6b6a6cd917527fea5ff2e3dea"

// These fixtures retain the original command and all native output bytes.
func producerCapture(t *testing.T, name, arch string) []byte {
	t.Helper()
	commands := map[string]string{
		"buildx-version":  "'docker' 'buildx' 'version'",
		"buildx-inspect":  "'docker' 'buildx' 'inspect' '--bootstrap'",
		"compose-version": "'docker' 'compose' 'version'",
		"locale-a":        "'locale' '-a'",
	}
	command, ok := commands[name]
	if !ok {
		t.Fatalf("unknown capture %q", name)
	}
	data, err := os.ReadFile(filepath.Join("testdata", name+"-"+arch+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	header, payload, ok := bytes.Cut(data, []byte("\n"))
	if !ok || string(header) != "# command: "+command {
		t.Fatalf("capture has no original command: %q", header)
	}
	return payload
}

func shellWord(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func replayArguments(args ...string) string {
	checks := []string{fmt.Sprintf(`[ "$#" = %d ]`, len(args))}
	for i, arg := range args {
		checks = append(checks, fmt.Sprintf(`[ "$%d" = %s ]`, i+1, shellWord(arg)))
	}
	return strings.Join(checks, " && ")
}

func producerFixture(t *testing.T, directory, arch string) map[string]string {
	t.Helper()
	cat, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}
	paths := make(map[string]string)
	for _, name := range []string{"buildx-version", "buildx-inspect", "compose-version", "locale-a"} {
		paths[name] = filepath.Join(directory, "responses", name)
		fixtureFile(t, paths[name], string(producerCapture(t, name, arch)), 0o644)
	}
	paths["info"] = filepath.Join(directory, "responses", "docker-info")
	paths["version"] = filepath.Join(directory, "responses", "docker-version")
	fixtureFile(t, paths["version"], string(dockerCapture(t, "version", arch)), 0o644)
	info, err := decodeObject(dockerCapture(t, "info", arch))
	if err != nil {
		t.Fatal(err)
	}
	// Synthetic relocation of the native plugin paths; all other info fields
	// are the capture's. Only these selected plugin bytes may be measured.
	plugins := info["ClientInfo"].(map[string]any)["Plugins"].([]any)
	for _, value := range plugins {
		plugin := value.(map[string]any)
		name := plugin["Name"].(string)
		path := filepath.Join(directory, "plugins", "docker-"+name)
		fixtureFile(t, path, "#!/bin/sh\n# synthetic "+name+" plugin bytes\nexit 0\n", 0o755)
		plugin["Path"] = path
		paths[strings.ToUpper(name)] = path
	}
	fixtureFile(t, paths["info"], string(jsonBytes(t, info)), 0o644)
	marker := filepath.Join(directory, ".docker-info-read")
	script := "#!/bin/sh\n"
	for _, call := range []struct {
		args     []string
		response string
	}{
		{[]string{"info", "--format", "{{json .}}"}, "info"},
		{[]string{"version", "--format", "{{json .}}"}, "version"},
		{[]string{"buildx", "version"}, "buildx-version"},
		{[]string{"compose", "version"}, "compose-version"},
		{[]string{"buildx", "inspect", "--bootstrap"}, "buildx-inspect"},
	} {
		script += "if " + replayArguments(call.args...) + "; then\n"
		if call.response == "info" {
			// A second info read fails, rather than replaying a plausible result.
			script += "[ ! -e " + shellWord(marker) + " ] || exit 81\n: > " + shellWord(marker) + "\n"
		}
		if call.response == "buildx-inspect" {
			// The job's selection must reach Docker, with no builder argument.
			script += "[ \"${BUILDX_BUILDER-}\" = selected-by-job ] || exit 82\n"
		}
		script += "exec " + shellWord(cat) + " " + shellWord(paths[call.response]) + "\nfi\n"
	}
	script += "exit 89\n"
	fixtureFile(t, filepath.Join(directory, "docker"), script, 0o755)
	fixtureFile(t, filepath.Join(directory, "locale"), "#!/bin/sh\n"+replayArguments("-a")+" || exit 89\nexec "+shellWord(cat)+" "+shellWord(paths["locale-a"])+"\n", 0o755)
	paths["BUILDKIT"] = paths["buildx-inspect"]
	paths["SKOPEO"] = filepath.Join(directory, "skopeo")
	fixtureFile(t, paths["SKOPEO"], "#!/bin/sh\n# synthetic skopeo program bytes\nexit 0\n", 0o755)
	paths["LOCALE"] = filepath.Join(directory, "locale-archive")
	fixtureFile(t, paths["LOCALE"], "synthetic locale archive bytes", 0o644)
	fixtureFile(t, filepath.Join(directory, "pulumi", "pulumi"), "#!/bin/sh\nexit 0\n", 0o755)
	paths["PULUMI"] = filepath.Join(directory, "pulumi", "pulumi-language-go")
	fixtureFile(t, paths["PULUMI"], "synthetic installed Pulumi dependency", 0o755)
	paths["PULUMI_DOCKER_PLUGIN"] = filepath.Join(directory, "pulumi-resource-docker-v4.9.0-linux.tar.gz")
	fixtureFile(t, paths["PULUMI_DOCKER_PLUGIN"], "synthetic provider tarball bytes", 0o644)
	return paths
}

func producerMeasurement(t *testing.T, directory string) *measurement {
	t.Helper()
	if err := os.Remove(filepath.Join(directory, ".docker-info-read")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	m := fixtureMeasurement(t, directory)
	m.env = append(m.env, "PATH="+directory+":"+filepath.Join(directory, "pulumi"),
		"BUILDX_BUILDER=selected-by-job", "ENVOY_INFRA_DOCKER_PLUGIN="+filepath.Join(directory, "pulumi-resource-docker-v4.9.0-linux.tar.gz"))
	return m
}

func replaceProducerFile(t *testing.T, path, before, after string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(before)) {
		t.Fatalf("fixture does not contain mutation target %q", before)
	}
	fixtureFile(t, path, strings.ReplaceAll(string(data), before, after), 0o644)
}

func TestIdentityFixtures(t *testing.T) {
	t.Run("docker", testDockerRecordNativeArchitecturesPreserveFullServer)
	t.Run("runtime", testRuntimeFixtures)
	t.Run("malformed-runtime", testRuntimeMalformedCaptures)
	t.Run("optional", testOptionalAbsenceIsTheJSONValueAbsent)
	t.Run("capabilities", testNamespaceAndKernelCapabilities)
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			for _, name := range []string{"buildx", "compose"} {
				path, err := dockerPluginPath(dockerCapture(t, "info", arch), name)
				if want := "/usr/libexec/docker/cli-plugins/docker-" + name; err != nil || path != want {
					t.Fatalf("native %s plugin path = %q, %v; want %q", name, path, err, want)
				}
				version, err := dockerPluginVersion(name, string(producerCapture(t, name+"-version", arch)))
				want := map[string]any{"version": "v2.38.2"}
				if name == "buildx" {
					want = map[string]any{"name": "github.com/docker/buildx", "version": "v0.39.1", "commit": "334b63fe2bb0f0e89a8fd067704a0d113f57ec25"}
				}
				if err != nil || !reflect.DeepEqual(version, want) {
					t.Fatalf("native %s version = %#v, %v; want %#v", name, version, err, want)
				}
			}
			value, err := buildkitRecord(string(producerCapture(t, "buildx-inspect", arch)))
			want := map[string]any{"driver": "docker-container", "buildkit_version": "v0.33.1", "image": nativeBuildkitImage}
			if err != nil || !reflect.DeepEqual(value, want) {
				t.Fatalf("native builder = %#v, %v; want %#v", value, err, want)
			}
		})
	}
}

func TestBuildkitIgnoresEphemeralFieldsAndBindsRuntime(t *testing.T) {
	capture := string(producerCapture(t, "buildx-inspect", "amd64"))
	before, err := buildkitRecord(capture)
	if err != nil {
		t.Fatal(err)
	}
	// Synthetic modifications of the native capture, one field at a time.
	for _, test := range []struct {
		name, old, replacement string
		changed                bool
	}{
		{"builder_and_node_names", "builder-ef8d7d50-6a69-4c72-bdb4-e6c62626ce76", "another-builder", false},
		{"last_activity", "2026-12-11 15:18:43 +0000 UTC", "2027-01-01 00:00:00 +0000 UTC", false},
		{"hostname_label", "e4b1f8f6d0b0", "another-hostname", false},
		{"endpoint", "unix:///var/run/docker.sock", "unix:///another/docker.sock", false},
		{"status", "running", "inactive", false},
		{"gc_policy", "488.3MiB", "800MiB", false},
		{"worker_label", "overlayfs", "native", false},
		{"image_digest", "sha256:c", "sha256:d", true},
		{"buildkit_version", "v0.33.1", "v0.33.2", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if !strings.Contains(capture, test.old) {
				t.Fatal("missing native mutation target")
			}
			after, err := buildkitRecord(strings.ReplaceAll(capture, test.old, test.replacement))
			if err != nil || (identityOf(t, before) != identityOf(t, after)) != test.changed {
				t.Fatalf("builder mutation changed identity incorrectly: %v", err)
			}
		})
	}
}

func TestBuildkitDockerDriverHasNoImage(t *testing.T) {
	// Synthetic docker-driver variant of the native docker-container capture.
	capture := string(producerCapture(t, "buildx-inspect", "arm64"))
	capture = strings.ReplaceAll(capture, "Driver:        docker-container", "Driver:        docker")
	lines := strings.Split(capture, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "Driver Options:") {
			lines[i] = ""
		}
	}
	value, err := buildkitRecord(strings.Join(lines, "\n"))
	want := map[string]any{"driver": "docker", "buildkit_version": "v0.33.1"}
	if err != nil || !reflect.DeepEqual(value, want) {
		t.Fatalf("embedded BuildKit = %#v, %v; want %#v", value, err, want)
	}
}

func TestBuildkitRefusesIncompleteOrUnpinnedInspect(t *testing.T) {
	capture := string(producerCapture(t, "buildx-inspect", "amd64"))
	// These are synthetic invalid variants of the native inspect capture.
	for _, test := range []struct{ name, old, replacement string }{
		{"no_driver", "Driver:", "Missing driver:"},
		{"no_version", "BuildKit version:", "Missing version:"},
		{"bad_version", "v0.33.1", "not-a-version"},
		{"tag_only", nativeBuildkitImage, "ghcr.io/cybermonklabs/legion/ci:buildkit"},
		{"no_image", "image=", "other="},
		{"short_digest", nativeBuildkitImage, "example.invalid/buildkit@sha256:abcd"},
		{"invalid_digest", "sha256:c", "sha256:z"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := buildkitRecord(strings.ReplaceAll(capture, test.old, test.replacement)); err == nil {
				t.Fatal("accepted incomplete or unpinned builder")
			}
		})
	}
}

func TestDockerMeasurementsShareOneInfoReadAndSelectedBuilder(t *testing.T) {
	dir := t.TempDir()
	paths := producerFixture(t, dir, "arm64")
	m := producerMeasurement(t, dir)
	for _, name := range []string{"BUILDX", "COMPOSE", "DOCKER_SERVER", "BUILDKIT"} {
		value, err := m.measure(context.Background(), name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if name == "BUILDX" || name == "COMPOSE" {
			data, err := os.ReadFile(paths[name])
			if err != nil {
				t.Fatal(err)
			}
			record := value.(map[string]any)
			file := record["program"].(map[string]any)["file"].(map[string]any)
			if file["sha256"] != fmt.Sprintf("%x", sha256.Sum256(data)) || file["mode"] != int(0o755) {
				t.Fatalf("%s did not bind the selected plugin: %#v", name, file)
			}
		}
	}
	// A new invocation must not reuse the previous invocation's info payload.
	fixtureFile(t, paths["info"], `{"ClientInfo":{"Plugins":[]}}`, 0o644)
	if _, err := producerMeasurement(t, dir).measure(context.Background(), "BUILDX"); err == nil {
		t.Fatal("Docker info cache escaped its invocation")
	}
}

func TestDockerPluginsRefuseMissingOrMalformedInputs(t *testing.T) {
	for _, name := range []string{"BUILDX", "COMPOSE"} {
		for _, fault := range []string{"docker_missing", "plugin_missing", "path_missing", "program_missing", "bad_version", "bad_info", "info_failed", "version_failed"} {
			t.Run(name+"/"+fault, func(t *testing.T) {
				dir := t.TempDir()
				paths := producerFixture(t, dir, "amd64")
				plugin := strings.ToLower(name)
				switch fault {
				case "docker_missing":
					if err := os.Remove(filepath.Join(dir, "docker")); err != nil {
						t.Fatal(err)
					}
				case "plugin_missing", "path_missing":
					data, err := os.ReadFile(paths["info"])
					if err != nil {
						t.Fatal(err)
					}
					info, err := decodeObject(data)
					if err != nil {
						t.Fatal(err)
					}
					for _, value := range info["ClientInfo"].(map[string]any)["Plugins"].([]any) {
						entry := value.(map[string]any)
						if entry["Name"] == plugin {
							if fault == "plugin_missing" {
								entry["Name"] = "unrelated"
							} else {
								delete(entry, "Path")
							}
						}
					}
					fixtureFile(t, paths["info"], string(jsonBytes(t, info)), 0o644)
				case "program_missing":
					if err := os.Remove(paths[name]); err != nil {
						t.Fatal(err)
					}
				case "bad_version":
					fixtureFile(t, paths[plugin+"-version"], "unrecognized version output\n", 0o644)
				case "bad_info":
					fixtureFile(t, paths["info"], "not JSON", 0o644)
				case "info_failed", "version_failed":
					path := paths["info"]
					if fault == "version_failed" {
						path = paths[plugin+"-version"]
					}
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := producerMeasurement(t, dir).measure(context.Background(), name); err == nil {
					t.Fatalf("%s became an absent or successful identity", fault)
				}
			})
		}
	}
}

func TestDockerPluginVersionsChangeOnlyTheirIdentity(t *testing.T) {
	for _, name := range []string{"BUILDX", "COMPOSE"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			paths := producerFixture(t, dir, "amd64")
			measure := func() map[string]string {
				m := producerMeasurement(t, dir)
				values := make(map[string]string)
				for _, id := range []string{"BUILDX", "COMPOSE", "BUILDKIT", "DOCKER_SERVER"} {
					value, err := m.measure(context.Background(), id)
					if err != nil {
						t.Fatal(err)
					}
					values[id] = identityOf(t, value)
				}
				return values
			}
			before := measure()
			path := paths[strings.ToLower(name)+"-version"]
			old, next := "v0.39.1", "v0.39.2"
			if name == "COMPOSE" {
				old, next = "v2.38.2", "v2.38.3"
			}
			replaceProducerFile(t, path, old, next)
			for id, after := range measure() {
				if (before[id] != after) != (id == name) {
					t.Fatalf("changing %s's version changed %s incorrectly", name, id)
				}
			}
		})
	}
}

func TestExecuteAcceptsProducerNamesAndBuffersFailures(t *testing.T) {
	// The stand-ins find cat on the test's own PATH, before this test narrows it.
	dir := t.TempDir()
	paths := producerFixture(t, dir, "amd64")
	fixtureFile(t, paths["compose-version"], "not Compose output", 0o644)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("ENVOY_INFRA_DOCKER_PLUGIN", "")
	absent := identityOf(t, "absent")
	assertCommand(t, []string{"SKOPEO", "PULUMI_DOCKER_PLUGIN", "LOCALE", "PULUMI", "LOCALE"}, 0,
		"LEGION_ID_LOCALE="+absent+"\nLEGION_ID_PULUMI="+absent+"\nLEGION_ID_PULUMI_DOCKER_PLUGIN="+absent+"\nLEGION_ID_SKOPEO="+absent+"\n", "")
	for _, test := range []struct{ name, reason string }{
		{"BUILDX", "buildx"}, {"COMPOSE", "compose"}, {"BUILDKIT", "BuildKit"},
	} {
		assertCommand(t, []string{test.name}, 1, "", "runtimeids: "+test.name+": Docker is required to measure "+test.reason+"\n")
	}
	t.Setenv("PATH", dir)
	assertCommand(t, []string{"BUILDX", "COMPOSE"}, 1, "", "runtimeids: COMPOSE: unrecognized docker compose version output\n")
}

func TestLocaleNativeArchitecturesBindArchiveAndPrintedOrder(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			dir := t.TempDir()
			paths := producerFixture(t, dir, arch)
			measure := func() map[string]any {
				value, err := producerMeasurement(t, dir).measure(context.Background(), "LOCALE")
				if err != nil {
					t.Fatal(err)
				}
				return value.(map[string]any)
			}
			before := measure()
			want := []any{"C", "C.utf8", "POSIX", "en_US.utf8"}
			if !reflect.DeepEqual(before["locales"], want) {
				t.Fatalf("native locales = %#v; want %#v", before["locales"], want)
			}
			archive := before["archive"].(map[string]any)
			if archive["sha256"] != fmt.Sprintf("%x", sha256.Sum256([]byte("synthetic locale archive bytes"))) || archive["mode"] != int(0o644) {
				t.Fatalf("wrong locale archive record: %#v", archive)
			}
			appendFileByte(t, paths["LOCALE"])
			afterArchive := measure()
			if identityOf(t, before) == identityOf(t, afterArchive) {
				t.Fatal("archive bytes did not change LOCALE")
			}
			// Synthetic reorder of the native locale list, with no set change.
			replaceProducerFile(t, paths["locale-a"], "C\nC.utf8\n", "C.utf8\nC\n")
			if identityOf(t, afterArchive) == identityOf(t, measure()) {
				t.Fatal("locale output order did not change LOCALE")
			}
			fixtureFile(t, paths["locale-a"], string(producerCapture(t, "locale-a", arch))+"fr_FR.utf8\n", 0o644)
			if identityOf(t, afterArchive) == identityOf(t, measure()) {
				t.Fatal("additional available locale did not change LOCALE")
			}
		})
	}
}

func TestLocaleHandlesMissingArchiveAndRefusesReadFailures(t *testing.T) {
	for _, fault := range []string{"absent_archive", "unreadable_archive", "failed_locale"} {
		t.Run(fault, func(t *testing.T) {
			dir := t.TempDir()
			paths := producerFixture(t, dir, "amd64")
			if fault == "failed_locale" {
				fixtureFile(t, filepath.Join(dir, "locale"), "#!/bin/sh\n"+replayArguments("-a")+" || exit 89\nexit 1\n", 0o755)
			} else {
				if err := os.Remove(paths["LOCALE"]); err != nil {
					t.Fatal(err)
				}
				if fault == "unreadable_archive" {
					// A directory is unreadable as archive bytes even as root.
					if err := os.Mkdir(paths["LOCALE"], 0o755); err != nil {
						t.Fatal(err)
					}
				}
			}
			value, err := producerMeasurement(t, dir).measure(context.Background(), "LOCALE")
			if fault == "absent_archive" {
				if err != nil || value.(map[string]any)["archive"] != "absent" {
					t.Fatalf("missing archive = %#v, %v", value, err)
				}
			} else if err == nil {
				t.Fatalf("%s became a successful identity", fault)
			}
		})
	}
}

func TestPulumiTreeIgnoresPrefixAndFollowsSelectedExecutable(t *testing.T) {
	measure := func(directory string, symlink bool) map[string]any {
		root := filepath.Join(directory, "pulumi")
		fixtureFile(t, filepath.Join(root, "pulumi"), "#!/bin/sh\nexit 0\n", 0o755)
		fixtureFile(t, filepath.Join(root, "pulumi-language-go"), "installed runtime bytes", 0o755)
		m := fixtureMeasurement(t, directory)
		if symlink {
			link := filepath.Join(directory, "bin", "pulumi")
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(root, "pulumi"), link); err != nil {
				t.Fatal(err)
			}
			m.env = append(m.env, "PATH="+filepath.Dir(link))
		} else {
			m.env = append(m.env, "PATH="+root)
		}
		value, err := m.measure(context.Background(), "PULUMI")
		if err != nil {
			t.Fatal(err)
		}
		return value.(map[string]any)
	}
	one := measure(t.TempDir(), false)
	two := measure(t.TempDir(), true)
	if one["entry"] != "pulumi" || identityOf(t, one) != identityOf(t, two) {
		t.Fatal("Pulumi entry selection or temporary prefix changed its identity")
	}
}

func TestPulumiRefusesUnboundedInstallation(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		t.Run(fmt.Sprintf("symlink_%v", symlink), func(t *testing.T) {
			dir := t.TempDir()
			outside := filepath.Join(dir, "bin", "pulumi")
			fixtureFile(t, outside, "#!/bin/sh\nexit 0\n", 0o755)
			selected := filepath.Dir(outside)
			if symlink {
				selected = filepath.Join(dir, "pulumi")
				if err := os.Mkdir(selected, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Join(selected, "pulumi")); err != nil {
					t.Fatal(err)
				}
			}
			m := fixtureMeasurement(t, dir)
			m.env = append(m.env, "PATH="+selected)
			if _, err := m.measure(context.Background(), "PULUMI"); err == nil || !strings.Contains(err.Error(), "boundary") {
				t.Fatalf("unbounded installation was not refused with its boundary: %v", err)
			}
		})
	}
}

func TestPulumiDockerPluginBindsBytesAndBaseNameNotDirectory(t *testing.T) {
	measure := func(path string) map[string]any {
		m := fixtureMeasurement(t, filepath.Dir(path))
		m.env = append(m.env, "ENVOY_INFRA_DOCKER_PLUGIN="+path)
		value, err := m.measure(context.Background(), "PULUMI_DOCKER_PLUGIN")
		if err != nil {
			t.Fatal(err)
		}
		return value.(map[string]any)
	}
	base := "pulumi-resource-docker-v4.9.0-linux.tar.gz"
	one := filepath.Join(t.TempDir(), base)
	two := filepath.Join(t.TempDir(), base)
	fixtureFile(t, one, "provider bytes", 0o644)
	fixtureFile(t, two, "provider bytes", 0o600)
	before := measure(one)
	want := map[string]any{"sha256": fmt.Sprintf("%x", sha256.Sum256([]byte("provider bytes"))), "name": base}
	if !reflect.DeepEqual(before, want) || identityOf(t, before) != identityOf(t, measure(two)) {
		t.Fatal("provider record lost bytes or name, or bound its directory or mode")
	}
	appendFileByte(t, two)
	if identityOf(t, before) == identityOf(t, measure(two)) {
		t.Fatal("tarball bytes did not change PULUMI_DOCKER_PLUGIN")
	}
	renamed := filepath.Join(filepath.Dir(one), "pulumi-resource-docker-v4.10.0-linux.tar.gz")
	fixtureFile(t, renamed, "provider bytes", 0o644)
	if identityOf(t, before) == identityOf(t, measure(renamed)) {
		t.Fatal("tarball base name did not change PULUMI_DOCKER_PLUGIN")
	}
	m := fixtureMeasurement(t, filepath.Dir(one))
	m.env = append(m.env, "ENVOY_INFRA_DOCKER_PLUGIN="+base)
	value, err := m.measure(context.Background(), "PULUMI_DOCKER_PLUGIN")
	if err != nil || identityOf(t, value) != identityOf(t, before) {
		t.Fatalf("relative provider path did not resolve against cwd: %v", err)
	}
}

func TestPulumiDockerPluginAbsentOnlyWhenUnsetOrEmpty(t *testing.T) {
	dir := t.TempDir()
	for _, value := range []string{"", filepath.Join(dir, "missing"), dir} {
		m := fixtureMeasurement(t, dir)
		m.env = append(m.env, "ENVOY_INFRA_DOCKER_PLUGIN="+value)
		record, err := m.measure(context.Background(), "PULUMI_DOCKER_PLUGIN")
		if value == "" {
			if err != nil || record != "absent" {
				t.Fatalf("empty provider setting = %#v, %v", record, err)
			}
		} else if err == nil {
			t.Fatalf("set but missing or unreadable provider %q became successful", value)
		}
	}
	if value, err := fixtureMeasurement(t, dir).measure(context.Background(), "PULUMI_DOCKER_PLUGIN"); err != nil || value != "absent" {
		t.Fatalf("unset provider = %#v, %v", value, err)
	}
}

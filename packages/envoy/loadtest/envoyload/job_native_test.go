package envoyload

import (
	"cmp"
	"encoding/base64"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// nativeTestRunFiles are a committed run file of each arm.
var nativeTestRunFiles = []string{"runs/native/scan/load-p4-s20903.yaml", "runs/native/router/load-p4-s20903.yaml"}

// nativeTestImage stands for the production NATS image, pinned by a digest.
var nativeTestImage = "registry.example/nats@sha256:" + strings.Repeat("cd", 32)

// nativeTestBenchmarkCommit stands for the benchmark commit, which the harness commit merges.
var nativeTestBenchmarkCommit = strings.Repeat("be", 20)

// nativeTestOptions are the render's options for the committed run file name, with the synthetic
// profiles file of testdata, a benchmark commit, an image and a version.
func nativeTestOptions(t *testing.T, name string) JobRenderOptions {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := os.ReadFile("testdata/profiles-native-synthetic.yaml")
	if err != nil {
		t.Fatal(err)
	}
	opts := jobTestOptions(string(data))
	opts.RunFile = "loadtest/envoyload/" + name
	opts.ProfilesFile, opts.Profiles = "profiles-native-synthetic.yaml", profiles
	opts.NATSImage, opts.NATSVersion, opts.BenchmarkCommit = nativeTestImage, "2.15.3", nativeTestBenchmarkCommit
	return opts
}

// A native run renders only from its external inputs: the measured profiles file, the benchmark
// commit and the production NATS image with its version. Without any of them the render of each
// arm's run file refuses, naming every input it lacks, and writes no Job.
func TestANativeRenderRefusesEachMissingInputByName(t *testing.T) {
	t.Parallel()
	for _, name := range nativeTestRunFiles {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, name)
			opts.ProfilesFile, opts.Profiles, opts.NATSImage, opts.NATSVersion, opts.BenchmarkCommit = "", nil, "", "", ""
			_, err := RenderJobManifest(opts)
			if err == nil {
				t.Fatal("the render wrote a Job with no measured profiles, no benchmark commit and no NATS image")
			}
			for _, input := range []string{"-profiles", "-benchmark-commit", "-nats-image", "-nats-version"} {
				if !strings.Contains(err.Error(), input) {
					t.Errorf("the refusal names no %s: %v", input, err)
				}
			}
			for _, missing := range []struct {
				input string
				drop  func(*JobRenderOptions)
			}{
				{"-profiles", func(o *JobRenderOptions) { o.ProfilesFile, o.Profiles = "", nil }},
				{"-benchmark-commit", func(o *JobRenderOptions) { o.BenchmarkCommit = "" }},
				{"-nats-image", func(o *JobRenderOptions) { o.NATSImage = "" }},
				{"-nats-version", func(o *JobRenderOptions) { o.NATSVersion = "" }},
			} {
				opts := nativeTestOptions(t, name)
				missing.drop(&opts)
				if _, err := RenderJobManifest(opts); err == nil || !strings.Contains(err.Error(), missing.input) {
					t.Errorf("without %s the render answers %v, want a refusal naming it", missing.input, err)
				}
			}
		})
	}
}

// syntheticEntry is the synthetic profiles file's form of one sourced input of value.
func syntheticEntry(value string) string {
	return `{value: "` + value + `", source: "synthetic", capture: "testdata/profiles-native-synthetic.yaml"}`
}

// The render refuses a measured profiles file that lacks a native input, an axis or a term of a
// reserved stream's soft limit, or that declares fewer fan-out writers on a stream than the run's
// layout and partitions start there, naming it, and takes a measured zero, an evidenced zero term
// or an exact writer count as the value it is.
func TestANativeRenderNamesEachMeasuredInputItsProfilesLack(t *testing.T) {
	t.Parallel()
	scan, router := nativeTestRunFiles[0], nativeTestRunFiles[1]
	const mailboxes, notifications = "native_inputs.reserved_streams.ENVOY_MAILBOXES", "native_inputs.reserved_streams.ENVOY_NOTIFICATIONS"
	reservation := "- {owner: synthetic-reservation-owner, value: \"10000\", source: \"synthetic\", capture: \"testdata/profiles-native-synthetic.yaml\"}"
	type edit struct{ old, replacement string }
	edited := func(t *testing.T, file string, edits ...edit) JobRenderOptions {
		t.Helper()
		opts := nativeTestOptions(t, cmp.Or(file, scan))
		profiles := string(opts.Profiles)
		for _, e := range edits {
			next := strings.Replace(profiles, e.old, e.replacement, 1)
			if next == profiles {
				t.Fatalf("the synthetic profiles file holds no %q", e.old)
			}
			profiles = next
		}
		opts.Profiles = []byte(profiles)
		return opts
	}
	for _, c := range []struct {
		name  string
		file  string
		edits []edit
		want  string
	}{
		{"no absent population", "", []edit{{"      absent_contexts: {value: 40, source: \"synthetic\", capture: \"testdata/profiles-native-synthetic.yaml\"}\n", ""}}, "absent_contexts is missing"},
		{"an absent population of no value", "", []edit{{"absent_contexts: {value: 40,", "absent_contexts: {value: null,"}}, "absent_contexts"},
		{"no context cap", "", []edit{{"      context_cap: " + syntheticEntry("4") + "\n", ""}}, "native_inputs.context_cap is missing"},
		{"no reading age", "", []edit{{"      reading_age: " + syntheticEntry("2s") + "\n", ""}}, "native_inputs.reading_age is missing"},
		{"no clock-rate error", "", []edit{{"      clock_rate_error: " + syntheticEntry("0.0001") + "\n", ""}}, "native_inputs.clock_rate_error is missing"},
		{"a negative clock-rate error", "", []edit{{"clock_rate_error: {value: \"0.0001\"", "clock_rate_error: {value: \"-0.0001\""}}, "native_inputs.clock_rate_error \"-0.0001\""},
		{"a clock-rate error of one", "", []edit{{"clock_rate_error: {value: \"0.0001\"", "clock_rate_error: {value: \"1\""}}, "native_inputs.clock_rate_error"},
		{"a clock-rate error above one", "", []edit{{"clock_rate_error: {value: \"0.0001\"", "clock_rate_error: {value: \"1.1\""}}, "native_inputs.clock_rate_error"},
		{"no reserved notification stream", "", []edit{{"        ENVOY_NOTIFICATIONS:\n", "        ENVOY_OTHER:\n"}}, notifications + " is missing"},
		{"a writer inventory of no source", "", []edit{{"          inventory_source: \"synthetic declared inventory, including provisioned role-service cells\"\n", ""}}, mailboxes + ".inventory_source is missing"},
		{"no fan-out writer", "", []edit{{"            - class: fanout\n", "            - class: other_writer\n"}}, mailboxes + ".writers holds no class fanout"},
		{"no fan-out B_w on the notification stream", "", []edit{{"writer_bytes: {value: \"2000000\",", "writer_bytes: {value: null,"}}, notifications + ".writers[0].writer_bytes is missing"},
		{"no D term", "", []edit{{"          d:\n            - {owner: synthetic-replacement-owner, value: \"20000\", source: \"synthetic\", capture: \"testdata/profiles-native-synthetic.yaml\"}\n", ""}}, mailboxes + ".d is missing"},
		{"a zero term with no evidence", "", []edit{{reservation, strings.Replace(reservation, `"10000"`, `"0"`, 1)}}, mailboxes + ".c[0] is 0 with no evidence"},
		{"a soft limit its terms do not give", "", []edit{{"soft_limit: {value: \"967770000\"", "soft_limit: {value: \"967770001\""}}, mailboxes + ".soft_limit"},
		// Four partitions start four mailbox writers on the scanning arm; S follows the understated
		// count, so only the count is refused.
		{"an understated scan mailbox writer count", scan, []edit{
			{"cells: {value: \"32\"", "cells: {value: \"3\""},
			{"soft_limit: {value: \"967770000\"", "soft_limit: {value: \"996770000\""},
		}, mailboxes + ".writers[fanout].cells"},
		// Four partitions and the router start five notification writers on the read-once arm.
		{"an understated router notification writer count", router, []edit{
			{"cells: {value: \"33\"", "cells: {value: \"4\""},
			{"soft_limit: {value: \"933770000\"", "soft_limit: {value: \"991770000\""},
		}, notifications + ".writers[fanout].cells"},
		{"an assumed live population", "", []edit{{"live_sessions: {value: 300, source: \"synthetic\", capture: \"testdata/profiles-native-synthetic.yaml\"}", "live_sessions: {value: 300, assumed: \"a guess\"}"}}, "live_sessions is assumed"},
		{"a provisional version", "", []edit{{"provisional: false", "provisional: true"}}, "provisional"},
		{"no family histogram", "", []edit{{"          team: [{recipients: 2, share: 0.6}, {recipients: 10, share: 0.4}]\n", ""}}, "recipients_per_message_by_family[team] is missing"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := RenderJobManifest(edited(t, c.file, c.edits...)); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("the render answers %v, want a refusal naming %q", err, c.want)
			}
		})
	}
	for _, c := range []struct {
		name  string
		file  string
		edits []edit
	}{
		{"a valid fractional clock-rate error", "", []edit{{"clock_rate_error: {value: \"0.0001\"", "clock_rate_error: {value: \"0.25\""}}},
		{"a measured zero absent population", "", []edit{{"absent_contexts: {value: 40,", "absent_contexts: {value: 0,"}}},
		{"an evidenced zero term", "", []edit{
			{reservation, strings.Replace(reservation, `"10000", source: "synthetic", capture: "testdata/profiles-native-synthetic.yaml"}`, `"0", source: "synthetic", capture: "testdata/profiles-native-synthetic.yaml", evidence: "synthetic: the run provisions no reservation"}`, 1)},
			{"soft_limit: {value: \"967770000\"", "soft_limit: {value: \"967780000\""},
		}},
		{"exact router writer counts", router, []edit{
			{"cells: {value: \"32\"", "cells: {value: \"4\""},
			{"soft_limit: {value: \"967770000\"", "soft_limit: {value: \"995770000\""},
			{"cells: {value: \"33\"", "cells: {value: \"5\""},
			{"soft_limit: {value: \"933770000\"", "soft_limit: {value: \"989770000\""},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := RenderJobManifest(edited(t, c.file, c.edits...)); err != nil {
				t.Fatalf("the render refused it: %v", err)
			}
		})
	}
}

// With its inputs, the render of each arm's run file writes a Job that stages the measured
// profiles file whole with its SHA-256, the benchmark commit as the fanoutproto build's, the image
// and version as the nats-server build's, and has each node run that nats-server at the deciding
// run's recorded NATS limits. Each replica of the measured count runs in a container of its own
// after the NATS containers, at the deciding run's recorded replica limits, requests equal to
// limits, under the supervisor that starts its program on the driver's request.
func TestANativeRenderStagesItsMeasuredInputs(t *testing.T) {
	t.Parallel()
	for _, name := range nativeTestRunFiles {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := nativeTestOptions(t, name)
			job := renderJobForTest(t, opts)
			staged, err := base64.StdEncoding.DecodeString(driverEnv(t, job)["RUN_FILE_B64"].(string))
			if err != nil {
				t.Fatal(err)
			}
			rf, err := ParseRunFile(staged)
			if err != nil {
				t.Fatal(err)
			}
			if m := rf.MeasuredProfiles; m == nil || m.Content != string(opts.Profiles) || m.SHA256 != sha256Hex(opts.Profiles) || m.Source != opts.ProfilesFile {
				t.Errorf("the staged run file's measured_profiles is %+v, want the -profiles file whole", m)
			}
			rf.Harness.Commit = testHarnessCommit
			eff, err := ValidateRunFile(rf, nil)
			if err != nil {
				t.Fatalf("the staged run file does not validate: %v", err)
			}
			if eff.Native == nil || eff.Native.NATSVersion != "2.15.3" {
				t.Fatalf("the native run is %+v", eff.Native)
			}
			want := NativeSettings{ContextCap: 4, Replicas: 3, MailboxesHardLimit: 1000000000, NotificationsHardLimit: 1000000000,
				MailboxesSoftLimit: 967770000, NotificationsSoftLimit: 933770000, ReadingAge: 2 * time.Second, ClockRateError: 0.0001,
				MailboxesWriterBytes: 1000000, NotificationsWriterBytes: 2000000, MailboxesFanoutWriters: 32, NotificationsFanoutWriters: 33}
			if eff.Native.Settings != want {
				t.Errorf("the native settings are %+v, want %+v", eff.Native.Settings, want)
			}
			for _, b := range eff.Builds {
				if b.Program == programNATSServer && b.Digest != nativeTestImage {
					t.Errorf("the nats-server build is %+v, want the image %s", b, nativeTestImage)
				}
				if b.Program == programFanout && b.Commit != nativeTestBenchmarkCommit {
					t.Errorf("the fanoutproto build is %+v, want the benchmark commit %s", b, nativeTestBenchmarkCommit)
				}
			}
			if eff.Run.NATS.Memory != "32Gi" || eff.NATSMemory != 32<<30 {
				t.Errorf("the native run's NATS memory is %s (%d bytes), want the deciding run's 32Gi", eff.Run.NATS.Memory, eff.NATSMemory)
			}
			containers := yamlAt(t, job, "spec", "template", "spec", "containers").([]any)
			replicas := []string{"fanoutproto-0", "fanoutproto-1", "fanoutproto-2"}
			var names []string
			for _, c := range containers {
				names = append(names, c.(map[string]any)["name"].(string))
			}
			if want := slices.Concat([]string{"driver"}, jobServers, replicas); !slices.Equal(names, want) {
				t.Errorf("the native Job's containers are %v, want %v", names, want)
			}
			natsResources := map[string]any{"cpu": "5", "memory": "32Gi", "ephemeral-storage": "4Gi"}
			for i := range jobServers {
				container := containers[i+1].(map[string]any)
				args := yamlAt(t, container, "args", 0).(string)
				if !strings.Contains(args, "-nats-bin "+jobNATSBin) {
					t.Errorf("node %d runs no nats-server of the image: %s", i, args)
				}
				for _, kind := range []string{"requests", "limits"} {
					if got := yamlAt(t, container, "resources", kind); !reflect.DeepEqual(got, natsResources) {
						t.Errorf("node %d's %s are %v, want %v", i, kind, got, natsResources)
					}
				}
				if env := containerEnv(container); env["GOMEMLIMIT"] != "26214MiB" {
					t.Errorf("node %d runs with GOMEMLIMIT %v, want the hub's rule for 32Gi, 26214MiB", i, env["GOMEMLIMIT"])
				}
			}
			annotations := yamlAt(t, job, "spec", "template", "metadata", "annotations").(map[string]any)
			replicaResources := map[string]any{"cpu": "2", "memory": "8Gi"}
			for i, name := range replicas {
				container := containers[1+len(jobServers)+i].(map[string]any)
				for _, kind := range []string{"requests", "limits"} {
					if got := yamlAt(t, container, "resources", kind); !reflect.DeepEqual(got, replicaResources) {
						t.Errorf("%s's %s are %v, want %v", name, kind, got, replicaResources)
					}
				}
				if mounts := container["volumeMounts"]; !reflect.DeepEqual(mounts, []any{map[string]any{"name": "work", "mountPath": "/work"}}) {
					t.Errorf("%s mounts %v, want the work volume at /work alone", name, mounts)
				}
				if limit, ok := containerEnv(container)["GOMEMLIMIT"]; ok {
					t.Errorf("%s sets GOMEMLIMIT %v, which the recorded input names for no replica", name, limit)
				}
				args := yamlAt(t, container, "args", 0).(string)
				for _, part := range []string{"until [ -e /work/bin/ready ]", "envoy-replica -name " + name, "-program /work/builds/fanoutproto",
					"-control-dir /work/control/" + name, "-stop-file /work/control/stop", "-log /work/out/" + name + ".log"} {
					if !strings.Contains(args, part) {
						t.Errorf("%s's command holds no %q: %s", name, part, args)
					}
				}
				if size, ok := annotations["size.example.com/"+name].(string); !ok || size == "" {
					t.Errorf("no size annotation for %s", name)
				}
			}
		})
	}
}

// containerEnv is a container's env by name.
func containerEnv(container map[string]any) map[string]any {
	env := map[string]any{}
	for _, e := range container["env"].([]any) {
		env[e.(map[string]any)["name"].(string)] = e.(map[string]any)["value"]
	}
	return env
}

// A native run's NATS containers run at the deciding run's recorded limits alone: a run file that
// sets another nats.memory is refused, naming them, and one that writes the same memory renders.
func TestANativeRunRefusesAnotherNATSMemory(t *testing.T) {
	t.Parallel()
	for _, nats := range []string{"nats: {memory: 10Gi}\n", "nats: {memory: 64Gi, sized_from: {run: h-v-traffic-261214-070539-3732, cgroup_peak_bytes: 10737418240}}\n"} {
		opts := nativeTestOptions(t, nativeTestRunFiles[0])
		opts.RunFileData = append([]byte(nats), opts.RunFileData...)
		if _, err := RenderJobManifest(opts); err == nil || !strings.Contains(err.Error(), "32Gi") {
			t.Errorf("a native run file that writes %q renders: %v, want a refusal naming 32Gi", nats, err)
		}
	}
	for _, nats := range []string{"nats: {memory: 32Gi}\n", "nats: {memory: 32768Mi}\n"} {
		opts := nativeTestOptions(t, nativeTestRunFiles[0])
		opts.RunFileData = append([]byte(nats), opts.RunFileData...)
		if _, err := RenderJobManifest(opts); err != nil {
			t.Errorf("a native run file that writes %q is refused: %v", nats, err)
		}
	}
}

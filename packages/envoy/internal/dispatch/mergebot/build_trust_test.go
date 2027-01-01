package mergebot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestMergeBotBuildServiceTrust(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		run    func(t *testing.T, r *buildRig) BuildRead
		passes bool
		want   string
	}{
		{name: "own_job", passes: true, run: func(t *testing.T, r *buildRig) BuildRead {
			read := r.partsRun(nil)
			for _, job := range append(r.jobsOf(BuildRolePlan), r.jobsOf(BuildRolePart)...) {
				r.requireWorkerWitness(job)
			}
			return read
		}},
		{name: "other_job", want: "the manifest names worker Job", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {manifest: func(m *buildManifest) { m.JobUID = "uid-worker-of-another-job" }}})
		}},
		{name: "replacement_pod", want: "Dispatch recorded no end of pod first-pod", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {pods: []runPod{{name: "first-pod"}, {publishes: true}}, claim: "first-pod"}})
		}},
		{name: "pod_owner_mismatch", want: "whose owner uid-another-job is not the worker copy", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {pods: []runPod{{publishes: true, owner: "uid-another-job"}}}})
		}},
		{name: "pod_unwitnessed", want: "which Dispatch did not see on the worker", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {pods: []runPod{{publishes: true, hidden: true}}}})
		}},
		{name: "arm_part_succeeded_pod", passes: true, run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{r.armPart(): {}})
		}},
		{name: "arm_part_other_pod", want: "the manifest names pod", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{r.armPart(): {manifest: func(m *buildManifest) {
				m.Pod, m.PodUID = "another-pod", "uid-another-pod"
			}}})
		}},
		{name: "arm_part_replacement_pod", passes: true, run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{r.armPart(): {pods: []runPod{{fails: true}, {publishes: true}}}})
		}},
		{name: "arm_part_end_not_recorded", want: "Dispatch recorded no end of a pod of the arm64 part", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{r.armPart(): {pods: []runPod{{publishes: true, endHidden: true}}}})
		}},
		{name: "other_worker_copy", want: "Dispatch saw no copy of the Job on worker dispatch", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {workerToken: "token-of-another-job"}})
		}},
		{name: "foreign_publication_matching_fields", want: "is not the termination message's", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {foreign: func(m buildManifest) []byte {
				data := mustJSON(m)
				return append(data[:len(data)-1], []byte(`,"by":"another writer"}`)...)
			}}})
		}},
		{name: "digest_from_other_container", want: "gives no manifest digest", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {otherContainer: true, message: func(string) string { return "LEGION_REMOTE_TEST_EXIT=0\n" }}})
		}},
		{name: "termination_message_missing", want: "gives no manifest digest", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {message: func(string) string { return "" }}})
		}},
		{name: "previous_attempt_manifest", want: "stored no manifest", run: func(t *testing.T, r *buildRig) BuildRead {
			r.read()
			previous := r.jobsOf(BuildRolePlan)[0]
			r.runPlan(r.planObjects())
			r.push.N++
			r.read()
			current := r.jobsOf(BuildRolePlan)[0]
			if current == previous {
				t.Fatalf("the retry uses the previous output prefix %q", current)
			}
			_, command := BuildPlanCheckoutForTest(t, r.tester, r.jobName(current))
			if !strings.Contains(command, "MB_JOB='"+current+"'") || strings.Contains(command, "MB_JOB='"+previous+"'") {
				t.Fatalf("the submitted command does not set the output path for %q", current)
			}
			r.run(current, jobRun{afterPublish: func(r *buildRig, job string, _ buildManifest) {
				r.bkt.mu.Lock()
				delete(r.bkt.objects, r.tester.Settings.object(job, BuildManifestObject))
				r.bkt.mu.Unlock()
			}})
			r.runInventory(jobRun{})
			return r.read()
		}},
		{name: "same_name_replacement", want: "uid-replacement", run: func(t *testing.T, r *buildRig) BuildRead {
			parts := r.toParts(jobRun{})
			r.mgr.edit(r.jobName(parts[0]), func(j *fakeBuildJob) { j.job.UID = "uid-replacement" })
			r.run(parts[0], jobRun{objects: r.partObjects(1, 0, nil)})
			return r.read()
		}},
		{name: "replacement_after_restart", want: "uid-replacement", run: func(t *testing.T, r *buildRig) BuildRead {
			parts := r.toParts(jobRun{})
			r.run(parts[0], jobRun{objects: r.partObjects(1, 0, nil)})
			r.restart(nil)
			r.mgr.edit(r.jobName(parts[1]), func(j *fakeBuildJob) { j.job.UID = "uid-replacement" })
			return r.read()
		}},
		{name: "arm_part_at_its_service_prefix", passes: true, run: func(t *testing.T, r *buildRig) BuildRead {
			arm := r.armPart()
			parts := r.toParts(jobRun{})
			for i, part := range parts {
				_, command := BuildPlanCheckoutForTest(t, r.tester, r.jobName(part))
				if !strings.Contains(command, "MB_PARTS='2'") {
					t.Fatalf("part %d command does not use the plan's two native parts", i+1)
				}
				r.completeServiceJob(part, r.partObjects(i+1, 0, nil))
			}
			if r.jobEvent(parts[arm-1], BuildJobIntent).Arch != BuildArchArm {
				t.Fatal("the Arm Job was not submitted")
			}
			return r.read()
		}},
		{name: "parts_test_on_their_plans_platforms_after_a_settings_change", passes: true, run: func(t *testing.T, r *buildRig) BuildRead {
			r.armPart()
			planned := r.plan()
			objects := make([]map[string][]byte, len(planned.Parts))
			for i := range planned.Parts {
				objects[i] = r.partObjects(i+1, 0, nil)
			}
			r.read()
			r.runPlan(r.planObjects())
			r.restart(func(bt *BuildTester) {
				bt.Settings.NativePlatform, bt.Settings.ArmPlatform = "//settings:amd64", "//settings:arm64"
			})
			r.read()
			parts := r.jobsOf(BuildRolePart)
			if len(parts) != len(planned.Parts) {
				t.Fatalf("the read after the plan sent %d parts, want the plan's %d", len(parts), len(planned.Parts))
			}
			for i, part := range parts {
				_, command := BuildPlanCheckoutForTest(t, r.tester, r.jobName(part))
				for name, value := range map[string]string{"MB_NATIVE_PLATFORM": planned.Platforms.Native, "MB_ARM_PLATFORM": planned.Platforms.Arm} {
					if !strings.Contains(command, name+"="+shellQuote(value)+"\n") {
						t.Fatalf("part %d's command does not set %s to %q, its plan's", i+1, name, value)
					}
				}
				r.run(part, jobRun{objects: objects[i]})
			}
			return r.read()
		}},
		{name: "native_part_bep_on_another_platform", want: `part 1's Bazel test ran on platform "//bazel/remote:linux_arm64", and its plan read ""`,
			run: func(t *testing.T, r *buildRig) BuildRead {
				objects := r.partObjects(1, 0, nil)
				const platform = `{"optionName":"platforms","optionValue":"//bazel/remote:linux_arm64"}`
				objects[BuildBEPObject] = []byte(strings.Replace(string(objects[BuildBEPObject]), `{"optionName":"repo_env"`, platform+`,{"optionName":"repo_env"`, 1))
				return r.partsRun(map[int]jobRun{1: {objects: objects}})
			}},
		{name: "arm_part_bep_on_the_default_platform", want: `part 3's Bazel test ran on platform "", and its plan read "//bazel/remote:linux_arm64"`,
			run: func(t *testing.T, r *buildRig) BuildRead {
				arm := r.armPart()
				objects := r.partObjects(arm, 0, nil)
				platform := fmt.Sprintf(`{"optionName":"platforms","optionValue":%q},`, DefaultBuildArmPlatform)
				objects[BuildBEPObject] = []byte(strings.Replace(string(objects[BuildBEPObject]), platform, "", 1))
				return r.partsRun(map[int]jobRun{arm: {objects: objects}})
			}},
		{name: "arm_part_bep_whose_last_platform_is_the_plans", passes: true, run: func(t *testing.T, r *buildRig) BuildRead {
			arm := r.armPart()
			objects := r.partObjects(arm, 0, nil)
			platform := fmt.Sprintf(`{"optionName":"platforms","optionValue":%q}`, DefaultBuildArmPlatform)
			earlier := `{"optionName":"platforms","optionValue":"//example:other"},`
			objects[BuildBEPObject] = []byte(strings.Replace(string(objects[BuildBEPObject]), platform, earlier+platform, 1))
			return r.partsRun(map[int]jobRun{arm: {objects: objects}})
		}},
		{name: "bep_without_a_command_line", want: "part 1's BEP has no canonical command line", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			var kept []string
			for line := range strings.Lines(string(objects[BuildBEPObject])) {
				if !strings.Contains(line, `"structuredCommandLine"`) {
					kept = append(kept, line)
				}
			}
			objects[BuildBEPObject] = []byte(strings.Join(kept, ""))
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "bep_with_no_command_options_section", want: "part 1's BEP's canonical command line has 0 command options sections",
			run: func(t *testing.T, r *buildRig) BuildRead {
				objects := r.partObjects(1, 0, nil)
				objects[BuildBEPObject] = []byte(strings.Replace(string(objects[BuildBEPObject]), `"sectionLabel":"command options"`, `"sectionLabel":"startup options"`, 1))
				return r.partsRun(map[int]jobRun{1: {objects: objects}})
			}},
		{name: "bep_with_two_command_options_sections", want: "part 1's BEP's canonical command line has 2 command options sections",
			run: func(t *testing.T, r *buildRig) BuildRead {
				objects := r.partObjects(1, 0, nil)
				const other = `{"sectionLabel":"command options","optionList":{"option":[{"optionName":"platforms","optionValue":"//example:other"}]}},`
				objects[BuildBEPObject] = []byte(strings.Replace(string(objects[BuildBEPObject]), `"sections":[`, `"sections":[`+other, 1))
				return r.partsRun(map[int]jobRun{1: {objects: objects}})
			}},
		{name: "native_part_bep_with_a_platform_outside_its_command_options", passes: true, run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			const startup = `{"sectionLabel":"startup options","optionList":{"option":[{"optionName":"platforms","optionValue":"//bazel/remote:linux_arm64"}]}},`
			objects[BuildBEPObject] = []byte(strings.Replace(string(objects[BuildBEPObject]), `"sections":[`, `"sections":[`+startup, 1))
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "arm_part_wrong_plan_digest", want: "manifest gives another list digest", run: func(t *testing.T, r *buildRig) BuildRead {
			arm := r.armPart()
			return r.partsRun(map[int]jobRun{arm: {manifest: func(m *buildManifest) { m.TargetsSHA256 = strings.Repeat("f", 64) }}})
		}},
		{name: "wrong_manager_token", want: "no Job with its run token", run: func(t *testing.T, r *buildRig) BuildRead {
			parts := r.toParts(jobRun{})
			r.completeServiceJob(parts[0], r.partObjects(1, 0, nil))
			r.mgr.edit(r.jobName(parts[0]), func(j *fakeBuildJob) { j.job.Labels[rigLabel] = "other-token" })
			return r.read()
		}},
		{name: "other_commit", want: "not the staging commit", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {manifest: func(m *buildManifest) { m.Commit = strings.Repeat("e", 40) }}})
		}},
		{name: "object_changed", want: "is not the one its manifest gives", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {afterPublish: func(r *buildRig, job string, _ buildManifest) {
				objects := r.partObjects(1, 0, nil)
				r.bkt.replace(r.tester.Settings.object(job, BuildBEPObject), append(objects[BuildBEPObject], '\n'))
			}}})
		}},
		{name: "object_not_in_manifest", want: "is not in the manifest", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {manifest: func(m *buildManifest) {
				m.Objects = slices.DeleteFunc(m.Objects, func(o buildManifestObject) bool { return o.Name == BuildPartObject })
			}}})
		}},
		{name: "target_tags_absent", want: "object target-tags.json is not in the manifest", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			delete(objects, buildTargetTags)
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "target_reports_absent_from_otherwise_green_run", want: "object target-tags.json is not in the manifest", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			delete(objects, buildTargetTags)
			delete(objects, "testlogs/a/a_test/test.xml")
			read := r.partsRun(map[int]jobRun{1: {objects: objects}})
			b, stagings := r.bot()
			b.Modes[r.s.Repo] = ModeLand
			r.stepBot(b)
			results := r.jr.kinds(BuildResult)
			if len(stagings.ended) != 0 || len(stagings.unknown) != 0 || len(stagings.pushes) != 1 ||
				len(results) != 1 || results[0].Result != "none" || len(r.publications) != 0 {
				t.Fatalf("green BEP without reports: ends %v, unknown %v, retries %v, results %+v, publications %+v; want one retry and no verdict or publication",
					stagings.ended, stagings.unknown, stagings.pushes, results, r.publications)
			}
			return read
		}},
		{name: "no_manifest", want: "stored no manifest", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {afterPublish: func(r *buildRig, job string, _ buildManifest) {
				r.bkt.mu.Lock()
				delete(r.bkt.objects, r.tester.Settings.object(job, BuildManifestObject))
				r.bkt.mu.Unlock()
			}}})
		}},
		{name: "service_manifest_with_historical_fields", passes: true, run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {manifestBytes: func(m buildManifest) []byte {
				data := mustJSON(map[string]any{"commit": m.Commit, "objects": m.Objects, "targets_sha256": m.TargetsSHA256})
				return append(data[:len(data)-1], fmt.Sprintf(`,"pod":%q,"pod_uid":%q,"job_uid":%q}`, m.Pod, m.PodUID, m.JobUID)...)
			}}})
		}},
		{name: "foreign_plan_output", want: "is not the one its manifest gives", run: func(t *testing.T, r *buildRig) BuildRead {
			r.read()
			r.runPlanJob(jobRun{objects: r.planObjects(), afterPublish: func(r *buildRig, job string, m buildManifest) {
				foreign := r.plan()
				foreign.Parts[0].Targets, foreign.Parts[1].Targets = foreign.Parts[1].Targets, foreign.Parts[0].Targets
				data := mustJSON(foreign)
				r.bkt.replace(r.tester.Settings.object(job, BuildPlanObject), data)
			}})
			return r.read()
		}},
		{name: "manifest_digest_mismatch", want: "is not the termination message's", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {afterPublish: func(r *buildRig, job string, m buildManifest) {
				r.bkt.write(r.tester.Settings.object(job, BuildManifestObject), append(mustJSON(m), '\n'))
			}}})
		}},
		{name: "manifest_object_digest_mismatch", want: "is not the one its manifest gives", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {manifest: func(m *buildManifest) {
				for i := range m.Objects {
					if m.Objects[i].Name == BuildBEPObject {
						m.Objects[i].SHA256 = strings.Repeat("0", 64)
					}
				}
			}}})
		}},
		{name: "malformed_manifest", want: "manifest does not decode", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {manifestBytes: func(buildManifest) []byte { return []byte(`{"objects":`) }}})
		}},
		{name: "bep_other_commit", want: "BEP ran commit", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			bep := strings.TrimPrefix(string(objects[BuildBEPObject]), bepIdentity(r.s.SHA, r.s.BaseSHA))
			objects[BuildBEPObject] = []byte(bepIdentity(strings.Repeat("f", 40), r.s.BaseSHA) + bep)
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "bep_missing_base", want: "BEP used base", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			bep := strings.TrimPrefix(string(objects[BuildBEPObject]), bepIdentity(r.s.SHA, r.s.BaseSHA))
			objects[BuildBEPObject] = []byte(bepIdentity(r.s.SHA, "") + bep)
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "bep_filtered_test_cases", want: "BEP applies --test_filter", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			const filter = `{"optionName":"test_filter","optionValue":"TestOnlyOneCase"}`
			bep := strings.Replace(string(objects[BuildBEPObject]), `{"optionName":"repo_env"`, filter+`,{"optionName":"repo_env"`, 1)
			objects[BuildBEPObject] = []byte(bep)
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "bep_with_events_after_last_message", want: "events after its last message", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			objects[BuildBEPObject] = append(objects[BuildBEPObject], []byte("\n{}\n")...)
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "planned_test_without_summary", want: "has no result", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			label := r.plan().Parts[0].Targets[0]
			objects[BuildBEPObject] = []byte(strings.Replace(string(objects[BuildBEPObject]), bepSummary(label, "k8", "PASSED"), "", 1))
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "manifest_extra_object_missing", want: "is not the one its manifest gives", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {manifest: func(m *buildManifest) {
				m.Objects = append(m.Objects, buildManifestObject{Name: BuildFailedObject, Generation: 999, Size: 1, SHA256: strings.Repeat("0", 64)})
			}}})
		}},
		{name: "manifest_duplicate_name", want: "more than once", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {manifest: func(m *buildManifest) { m.Objects = append(m.Objects, m.Objects[0]) }}})
		}},
		{name: "object_rewritten_same_bytes", want: "is not the one its manifest gives", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {afterPublish: func(r *buildRig, job string, _ buildManifest) {
				r.bkt.replace(r.tester.Settings.object(job, BuildBEPObject), r.partObjects(1, 0, nil)[BuildBEPObject])
			}}})
		}},
		{name: "object_over_limit", want: "the limit is", run: func(t *testing.T, r *buildRig) BuildRead {
			r.tester.Settings.MaxObjectBytes = 64
			r.read()
			r.runPlan(r.planObjects())
			return r.read()
		}},
		{name: "reads_the_manifest_generation_even_if_latest_differs", passes: true, run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {afterPublish: func(r *buildRig, job string, _ buildManifest) {
				r.bkt.write(r.tester.Settings.object(job, BuildBEPObject), []byte("newer unrelated content"))
			}}})
		}},
		{name: "object_larger_than_manifest", want: "larger than the", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {manifest: func(m *buildManifest) {
				for i := range m.Objects {
					if m.Objects[i].Name == BuildBEPObject {
						m.Objects[i].Size = 3
					}
				}
			}}})
		}},
		{name: "manifest_without_required_objects", want: "object part.json is not in the manifest", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {manifest: func(m *buildManifest) { m.Objects = nil }}})
		}},
		{name: "bep_failed_configuration_then_passed_exit0", want: "Bazel exit is 0 beside", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			label := r.plan().Parts[0].Targets[0]
			const output = "testlogs/a/a_test/test.xml"
			objects[BuildBEPObject] = []byte(bepIdentity(r.s.SHA, r.s.BaseSHA) + bepTwoConfigurations(label, output) + bepEnd(0))
			objects[output] = []byte(twoConfigurationXML)
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "bep_build_failure_then_passed_summary_exit0", want: "Bazel exit is 0 beside", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			label := r.plan().Parts[0].Targets[0]
			objects[BuildBEPObject] = []byte(strings.Replace(string(objects[BuildBEPObject]), bepCompletion(label, "k8", true), bepCompletion(label, "k8", false), 1))
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "manifest_unexpected_name", want: "the manifest names object extra.bin, which a part Job does not store", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			objects["extra.bin"] = []byte("bytes a test stored")
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "run_bytes_over_cap", want: "Dispatch holds for a run", run: func(t *testing.T, r *buildRig) BuildRead {
			r.tester.Settings.MaxRunBytes = int64(len(r.planObjects()[BuildPlanObject])+len(r.planObjects()[BuildInventoryObject])) + 64
			return r.partsRun(nil)
		}},
		{name: "bep_without_build_finished", want: "no buildFinished event", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			bep := string(objects[BuildBEPObject])
			objects[BuildBEPObject] = []byte(bep[:strings.Index(bep, `{"id":{"buildFinished"`)])
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "bep_without_last_message", want: "never reached its last message", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			objects[BuildBEPObject] = []byte(strings.Replace(string(objects[BuildBEPObject]), `,"lastMessage":true`, "", 1))
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "bep_summary_without_completion", want: "has no result", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			label := r.plan().Parts[0].Targets[0]
			objects[BuildBEPObject] = []byte(strings.Replace(string(objects[BuildBEPObject]), bepCompletion(label, "k8", true), "", 1))
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "bep_summary_borrows_completion_from_another_configuration", want: "has no result", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			label := r.plan().Parts[0].Targets[0]
			objects[BuildBEPObject] = []byte(strings.Replace(string(objects[BuildBEPObject]), bepSummary(label, "k8", "PASSED"), bepSummary(label, "other", "PASSED"), 1))
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "bep_finished_payload_on_another_event", want: "malformed buildFinished event", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			objects[BuildBEPObject] = []byte(strings.Replace(string(objects[BuildBEPObject]), `{"buildFinished":{}}`, `{"progress":{"opaqueCount":1}}`, 1))
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "arm_part_without_arm_job", want: "gives no Arm Job", run: func(t *testing.T, r *buildRig) BuildRead {
			r.armPart()
			r.tester.Settings.ArmJob = nil
			r.read()
			r.runPlan(r.planObjects())
			return r.read()
		}},
		{name: "plan_drops_a_target_it_also_lists", want: "both lists and drops", run: func(t *testing.T, r *buildRig) BuildRead {
			r.read()
			p := r.plan()
			p.Dropped = append(p.Dropped, buildDropped{Label: p.Targets[0].Label, Reason: droppedManual})
			objects := r.planObjects()
			objects[BuildPlanObject] = mustJSON(p)
			r.runPlan(objects)
			return r.read()
		}},
		{name: "plan_drops_a_target_for_no_known_reason", want: "for the reason", run: func(t *testing.T, r *buildRig) BuildRead {
			r.read()
			p := r.plan()
			p.Dropped = append(p.Dropped, buildDropped{Label: "//x:gone", Reason: "because"})
			objects := r.planObjects()
			objects[BuildPlanObject] = mustJSON(p)
			r.runPlan(objects)
			return r.read()
		}},
		{name: "plan_and_parts_omit_a_target", want: "the plan omits targets in the inventory", run: func(t *testing.T, r *buildRig) BuildRead {
			r.read()
			objects := r.planObjects()
			p := r.plan()
			p.Targets = p.Targets[:1]
			p.TargetsSHA256 = targetsSHA256([]string{p.Targets[0].Label})
			p.Parts[1].Targets = nil
			objects[BuildPlanObject] = mustJSON(p)
			r.runPlanJob(jobRun{objects: objects, manifest: func(m *buildManifest) {
				m.TargetsSHA256 = p.TargetsSHA256
			}})
			return r.read()
		}},
		{name: "plan_puts_an_arm_target_on_a_native_part", want: `of platform "arm64" in the inventory, to part 1 on amd64`, run: func(t *testing.T, r *buildRig) BuildRead {
			r.armPart()
			r.read()
			objects := r.planObjects()
			p := r.plan()
			p.Parts[0].Targets = append(p.Parts[0].Targets, "//r:arm_only_test")
			p.Parts = p.Parts[:len(p.Parts)-1]
			objects[BuildPlanObject] = mustJSON(p)
			r.runPlan(objects)
			return r.read()
		}},
		{name: "delete_uid_mismatch", run: func(t *testing.T, r *buildRig) BuildRead {
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			own := r.jobUID(plan)
			jn := r.jobName(plan)
			r.mgr.beforeDelete = func() { r.mgr.edit(jn, func(j *fakeBuildJob) { j.job.UID = "uid-replacement" }) }
			err := r.tester.DeleteOwnJob(context.Background(), r.s.Repo, jn)
			if !errors.Is(err, ErrBuildJobRefused) {
				t.Fatalf("the delete with a stale UID precondition: %v, want a refusal", err)
			}
			if refusals := r.jr.kinds(BuildRefusal); len(refusals) != 1 || !strings.Contains(refusals[0].Reason, "precondition") {
				t.Fatalf("refusals %+v, want the precondition's refusal recorded", refusals)
			}
			if got := r.jobUID(plan); got != "uid-replacement" {
				t.Fatalf("the manager's Job %s has UID %q, want the replacement left in place", plan, got)
			}
			if len(r.mgr.deletes) != 1 || r.mgr.deletes[0] != jn+"/"+own {
				t.Fatalf("deletes %q, want one with the precondition on Dispatch's UID %s", r.mgr.deletes, own)
			}
			r.mgr.beforeDelete = nil
			if err := r.tester.DeleteOwnJob(context.Background(), r.s.Repo, jn); !errors.Is(err, ErrBuildJobRefused) {
				t.Fatalf("delete of the replacement: %v, want a refusal", err)
			}
			if len(r.mgr.deletes) != 1 || len(r.jr.kinds(BuildRefusal)) != 2 {
				t.Fatalf("the refused delete reached the manager (%q) or left no record", r.mgr.deletes)
			}
			return BuildRead{State: BuildNoResult, Reason: "checked"}
		}, want: "checked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			read := r.atReadAgain(tc.run(t, r))
			if tc.passes {
				if read.State != BuildPassed {
					t.Fatalf("state %v, reason %q; want passed", read.State, read.Reason)
				}
				return
			}
			wantNoResult(t, read, tc.want)
		})
	}
}

type buildCreateRecorder struct {
	*fakeManager
	attempts int
}

func (m *buildCreateRecorder) CreateJob(ctx context.Context, raw json.RawMessage) (string, string, error) {
	m.attempts++
	return m.fakeManager.CreateJob(ctx, raw)
}

func TestBuildServicePreflightsParts(t *testing.T) {
	t.Parallel()
	const armTest = "//r:arm_only_test"
	const armLibrary = "//r:arm_library"
	const incompatible = "//platform:unavailable_test"
	for _, tc := range []struct {
		name, reason  string
		armTemplate   json.RawMessage
		placement     bool
		badPartition  bool
		manifest      func(*buildManifest)
		manifestBytes func(buildManifest) []byte
		keepEvidence  bool
	}{
		{name: "configured_arm", armTemplate: rigNativeJob},
		{name: "missing_arm", reason: "gives no Arm Job", placement: true, keepEvidence: true},
		{name: "rejected_arm", reason: "has no RT_RUN or RT_REF", placement: true, keepEvidence: true,
			armTemplate: json.RawMessage(strings.Replace(string(rigNativeJob), `"name":"RT_REF"`, `"name":"OTHER_REF"`, 1))},
		{name: "undecodable_arm", reason: "the Job template does not decode as a JSON object", placement: true, keepEvidence: true,
			armTemplate: json.RawMessage(`{"template_value":1e77777777}`)},
		{name: "lost_test_container", reason: `the Job template has no container "test"`, placement: true, keepEvidence: true,
			armTemplate: json.RawMessage(strings.ReplaceAll(string(rigNativeJob), `"name":"RT_RUN","value":"legion-rt-template-run"`, `"name":"RT_RUN","value":"test"`))},
		{name: "bad_later_partition", reason: "the plan's parts hold target //r:invented_target, which its list does not",
			badPartition: true, keepEvidence: true},
		{name: "wrong_plan_digest", reason: "another list digest than plan.json", keepEvidence: true,
			manifest: func(m *buildManifest) { m.TargetsSHA256 = strings.Repeat("f", 64) }},
		{name: "wrong_manifest_binding", reason: "not the staging commit",
			manifest: func(m *buildManifest) { m.Commit = strings.Repeat("d", 40) }},
		{name: "malformed_manifest", reason: "manifest does not decode",
			manifestBytes: func(buildManifest) []byte { return []byte(`{"commit":`) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			manager := &buildCreateRecorder{fakeManager: r.mgr}
			r.tester.Manager = manager
			r.tester.Settings.Parts = 1
			r.tester.Settings.ArmJob = tc.armTemplate
			r.push.Run = 750
			r.armPart()
			r.targets = append(r.targets, buildTarget{Label: armLibrary})
			r.armTargets = append(r.armTargets, armLibrary)
			r.read()
			planJob := r.jobsOf(BuildRolePlan)[0]
			objects := r.planObjects()
			if tc.badPartition {
				p := r.plan()
				p.Dropped = append(p.Dropped, buildDropped{Label: incompatible, Reason: droppedIncompatible})
				p.Parts[1].Targets = append(p.Parts[1].Targets, "//r:invented_target")
				objects[BuildPlanObject] = mustJSON(p)
				var inventory []buildTarget
				if err := json.Unmarshal(objects[BuildInventoryObject], &inventory); err != nil {
					t.Fatal(err)
				}
				objects[BuildInventoryObject] = mustJSON(append(inventory, buildTarget{Label: incompatible, Test: true, Platform: buildPlatformNone}))
			}
			var published buildManifest
			r.runPlanJob(jobRun{objects: objects, manifest: tc.manifest, manifestBytes: tc.manifestBytes,
				afterPublish: func(_ *buildRig, _ string, m buildManifest) { published = m }})

			read, err := r.tester.Read(t.Context(), r.s, r.push, r.now)
			parts := r.jobsOf(BuildRolePart)
			if tc.reason == "" {
				if err != nil || read.State != BuildPending || len(parts) != 2 || manager.attempts != 4 || len(manager.creates) != 4 {
					t.Fatalf("read = %+v, err = %v, part intents = %v, create attempts = %d, manager creates = %v; want native and Arm Jobs after the plan and inventory Jobs",
						read, err, parts, manager.attempts, manager.creates)
				}
				for i, arch := range []string{"amd64", "arm64"} {
					if intent := r.jobEvent(parts[i], BuildJobIntent); intent.Part != i+1 || intent.Arch != arch ||
						r.jobName(parts[i]) != manager.creates[i+2] {
						t.Fatalf("part %d: intent = %+v, manager create = %q; want created %s Job", i+1, intent, manager.creates[i+2], arch)
					}
				}
				return
			}
			inventoryJob := r.jobsOf(BuildRoleInventory)[0]
			if len(parts) != 0 || manager.attempts != 2 || !slices.Equal(manager.creates, []string{r.jobName(planJob), r.jobName(inventoryJob)}) {
				t.Fatalf("part intents = %v, create attempts = %d, manager creates = %v, err = %v; want only the plan and inventory Jobs before refusal",
					parts, manager.attempts, manager.creates, err)
			}
			if err != nil {
				t.Fatal(err)
			}
			wantNoResult(t, read, tc.reason)
			if tc.placement {
				for _, detail := range []string{`part 2 (arm64)`, `affected tests ["` + armTest + `"]`} {
					if !strings.Contains(read.Reason, detail) {
						t.Errorf("refusal reason %q does not contain %q", read.Reason, detail)
					}
				}
			} else if strings.Contains(read.Reason, armTest) || strings.Contains(read.Reason, "affected tests") {
				t.Fatalf("refusal %q uses a coverage diagnosis without a valid bound plan", read.Reason)
			}
			for _, unexpected := range []string{incompatible, armLibrary, "//a:a_test", "//b:b_test", "1e77777777"} {
				if strings.Contains(read.Reason, unexpected) {
					t.Fatalf("refusal %q includes unrelated diagnostic input %q", read.Reason, unexpected)
				}
			}

			b, stagings := r.bot()
			b.Modes[r.s.Repo] = ModeLand
			r.stepBot(b)
			if parts := r.jobsOf(BuildRolePart); len(parts) != 0 || manager.attempts != 2 {
				t.Fatalf("recording the refusal made part intents %v or extra create attempts (%d total)", parts, manager.attempts)
			}
			if len(stagings.pushes) != 1 || stagings.pushes[0].N != r.push.N+1 || stagings.pushes[0].Reason != PushRunsAgain ||
				len(stagings.pushParents) != 1 || stagings.pushParents[0] != (buildPushParent{repo: r.s.Repo, staging: r.s.ID, n: r.push.N, run: r.push.Run}) ||
				len(stagings.ended) != 0 || len(stagings.left) != 0 || len(stagings.unknown) != 0 || len(r.publications) != 0 {
				t.Fatalf("pushes = %+v, parents = %+v, ends = %v, leaves = %+v, unknown = %v, reports = %d; want retry of the same staging with no verdict",
					stagings.pushes, stagings.pushParents, stagings.ended, stagings.left, stagings.unknown, len(r.publications))
			}
			results := r.jr.kinds(BuildResult)
			if len(results) != 1 || results[0].Result != "none" || results[0].Reason != read.Reason ||
				results[0].Cause != nil || len(results[0].FailedParts) != 0 || results[0].TargetReportsDigest != "" {
				t.Fatalf("results = %+v; want only the no-result reason %q", results, read.Reason)
			}
			recorded := r.jr.kinds(BuildEvidence)
			for _, evidence := range []struct {
				source string
				events []BuildEvent
			}{{"journal", recorded}, {"read", read.Evidence}} {
				if !tc.keepEvidence {
					if len(evidence.events) != 0 {
						t.Fatalf("unbound plan has retained %s evidence: %+v", evidence.source, evidence.events)
					}
					continue
				}
				if len(evidence.events) != 2 || evidence.events[0].Job != planJob || evidence.events[0].Digest != sha256Hex(mustJSON(published)) ||
					!slices.Equal(evidence.events[0].Objects, published.Objects) || evidence.events[1].Job != inventoryJob {
					t.Fatalf("%s evidence = %+v; want the digest and exact object references of the published plan, then the inventory's", evidence.source, evidence.events)
				}
			}
			if tc.keepEvidence {
				for _, ref := range recorded[0].Objects {
					key := r.tester.Settings.object(planJob, ref.Name)
					r.bkt.write(key, []byte("a later generation"))
					obj, found, err := r.bkt.Read(t.Context(), key, ref.Generation, ref.Size)
					if err != nil || !found || ref.Generation <= 0 || obj.Generation != ref.Generation ||
						sha256Hex(obj.Data) != ref.SHA256 || string(obj.Data) != string(objects[ref.Name]) {
						t.Fatalf("recorded %s at generation %d did not recover the published bytes: found=%t err=%v", ref.Name, ref.Generation, found, err)
					}
				}
			}
		})
	}
}

func TestBuildServiceKeepsInventoryWhenATestCannotRun(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.read()
	planJob := r.jobsOf(BuildRolePlan)[0]
	open := r.plan()
	const missing = "//platform:unavailable_test"
	open.Dropped = append(open.Dropped, buildDropped{Label: missing, Reason: droppedIncompatible})
	objects := r.planObjects()
	objects[BuildPlanObject] = mustJSON(open)
	var inventory []buildTarget
	if err := json.Unmarshal(objects[BuildInventoryObject], &inventory); err != nil {
		t.Fatal(err)
	}
	objects[BuildInventoryObject] = mustJSON(append(inventory, buildTarget{Label: missing, Test: true, Platform: buildPlatformNone}))
	r.runPlan(objects)
	b, stagings := r.bot()
	r.stepBot(b)
	if parts := r.jobsOf(BuildRolePart); len(parts) != 0 || len(stagings.ended) != 0 || len(stagings.left) != 0 ||
		len(stagings.pushes) != 1 || len(r.publications) != 0 {
		t.Fatalf("a plan leaving out a test did not retry the whole staging: parts=%v ends=%v leaves=%v pushes=%v publications=%v",
			parts, stagings.ended, stagings.left, stagings.pushes, r.publications)
	}
	results := r.jr.kinds(BuildResult)
	if len(results) != 1 || results[0].Result != "none" || !strings.Contains(results[0].Reason, missing) {
		t.Fatalf("results = %+v; want no result naming the unserved test", results)
	}
	evidence := r.jr.kinds(BuildEvidence)
	inventoryJob := r.jobsOf(BuildRoleInventory)[0]
	if len(evidence) != 2 {
		t.Fatalf("planning evidence = %+v; want the plan Job's and the inventory Job's", evidence)
	}
	for i, want := range []struct{ job, object string }{{planJob, BuildPlanObject}, {inventoryJob, BuildInventoryObject}} {
		if evidence[i].Job != want.job || evidence[i].Digest == "" {
			t.Fatalf("planning evidence %d = %+v; want the published evidence of %s", i, evidence[i], want.job)
		}
		index := slices.IndexFunc(evidence[i].Objects, func(ref BuildObjectRef) bool { return ref.Name == want.object })
		if index < 0 || evidence[i].Objects[index].Generation <= 0 {
			t.Fatalf("the evidence of %s lacks the recorded generation of %s: %+v", want.job, want.object, evidence[i])
		}
		ref := evidence[i].Objects[index]
		object, found, err := r.bkt.Read(t.Context(), r.tester.Settings.object(want.job, want.object), ref.Generation, ref.Size)
		if err != nil || !found || sha256Hex(object.Data) != ref.SHA256 || string(object.Data) != string(objects[want.object]) {
			t.Fatalf("the retained %s does not recover the original bytes: found=%t err=%v", want.object, found, err)
		}
	}
}

func TestBuildRejectsInvalidFailedTargetEvidence(t *testing.T) {
	t.Parallel()
	const failedLabel = "//a:a_test"
	const otherPart = "//b:b_test"
	const passedInPart = "//c:c_test"
	for _, tc := range []struct {
		name        string
		extra       FailedTarget
		wrongStatus bool
		missing     bool
	}{
		{name: "only_the_failed_target"},
		{name: "target_from_another_part", extra: FailedTarget{Label: otherPart, Status: "FAILED", Inputs: []string{"b/b.go"}}},
		{name: "passing_target_from_this_part", extra: FailedTarget{Label: passedInPart, Status: "FAILED", Inputs: []string{"c/c.go"}}},
		{name: "duplicate_failed_target", extra: FailedTarget{Label: failedLabel, Status: "FAILED", Inputs: []string{"a/a.go"}}},
		{name: "wrong_status_for_failed_target", wrongStatus: true},
		{name: "missing_failed_target", missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBuildRig(t)
			r.targets = append(r.targets, buildTarget{Label: passedInPart, Test: true})
			file := FailedTargetsFile{
				Version: FailedTargetsVersion, Complete: true,
				Packages: []string{"a", "b", "c"}, GlobalNames: []string{"MODULE.bazel"},
				Targets: []FailedTarget{{Label: failedLabel, Status: "FAILED", Inputs: []string{"a/a.go"}}},
			}
			if tc.wrongStatus {
				file.Targets[0].Status = "ABORTED"
			}
			if tc.extra.Label != "" {
				file.Targets = append(file.Targets, tc.extra)
			}
			failures := map[string]string{failedLabel: "failed"}
			if tc.missing {
				failures[passedInPart] = "failed"
			}
			objects := r.partObjects(1, 3, failures)
			objects[BuildFailedObject] = mustJSON(file)
			read := r.partsRun(map[int]jobRun{1: {objects: objects}})
			if read.State != BuildFailed {
				t.Fatalf("build state %v (%s), want accepted failure", read.State, read.Reason)
			}
			cause := FindStagingCause(read.Failures.Jobs, []MemberChange{
				{Number: 1, Files: []string{"a/a.go"}},
				{Number: 2, Files: []string{"b/b.go", "c/c.go"}},
			}, nil)
			_, named := cause.Verdict()
			if tc.wrongStatus {
				evidence := read.Failures.Jobs[0].Evidence
				if evidence.File != nil || evidence.DecodeError == nil || !strings.Contains(evidence.DecodeError.Error(), "disagrees with the BEP") {
					t.Fatalf("contradictory receipt retained for cause analysis: %+v", evidence)
				}
			}
			if tc.extra.Label == "" && !tc.missing && !tc.wrongStatus {
				if cause.Unknown != "" || !slices.Equal(named, []int{1}) {
					t.Fatalf("valid failed-target evidence gave %+v, named %v; want member 1", cause, named)
				}
			} else if cause.Unknown == "" || len(named) != 0 {
				t.Fatalf("invalid failed-target evidence gave %+v, named %v; want unknown cause", cause, named)
			}
		})
	}
}

func TestBuildServicePlanDistinguishesSuitesFromTests(t *testing.T) {
	t.Parallel()
	for _, test := range []bool{false, true} {
		name := "suite"
		if test {
			name = "test_mislabeled_as_suite"
		}
		t.Run(name, func(t *testing.T) {
			r := newBuildRig(t)
			r.read()
			const label = "//extra:suite"
			plan := r.plan()
			plan.Dropped = append(plan.Dropped, buildDropped{Label: label, Reason: "test_suite"})
			inventory := append(r.inventory(), buildTarget{Label: label, Test: test})
			r.runPlan(map[string][]byte{
				BuildPlanObject: mustJSON(plan), BuildInventoryObject: mustJSON(inventory),
			})
			read := r.read()
			if test {
				wantNoResult(t, read, "drops test "+label+" as a test suite")
			} else if read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 2 {
				t.Fatalf("read = %+v, want the parts of the plan that drops only the suite", read)
			}
		})
	}
}

func TestBuildServiceRequiresTheKataRunKey(t *testing.T) {
	t.Parallel()
	for _, wrongKey := range []bool{false, true} {
		name := "kata_run_key"
		if wrongKey {
			name = "native_run_key"
		}
		t.Run(name, func(t *testing.T) {
			r := newBuildRig(t)
			r.armPart()
			r.extraArch = BuildArchKata
			r.tester.Settings.KataJob = rigNativeJob
			parts := r.toParts(jobRun{})
			kata := parts[len(parts)-1]
			if !strings.HasPrefix(kata, "mbb-kata-") {
				t.Fatalf("Kata Job was submitted under %q", kata)
			}
			if wrongKey {
				r.restart(nil)
				r.jr.mu.Lock()
				invalid := strings.Replace(kata, "mbb-kata-", "mbb-", 1)
				for i := range r.jr.events {
					if r.jr.events[i].Job == kata {
						r.jr.events[i].Job = invalid
					}
				}
				r.jr.mu.Unlock()
				parts[len(parts)-1] = invalid
				if read := r.read(); read.State != BuildPending {
					t.Fatalf("starting worker readers after the run key changed: state %v (%s), want pending", read.State, read.Reason)
				}
			}
			for i, part := range parts {
				r.completeServiceJob(part, r.partObjects(i+1, 0, nil))
			}
			read := r.read()
			if wrongKey {
				wantNoResult(t, read, "whose run keys begin mbb-kata-")
			} else if read.State != BuildPassed {
				t.Fatalf("state %v (%s), want passed", read.State, read.Reason)
			}
		})
	}
}

// checkPlan holds each listed target to the platform its inventory gives it: a part on amd64 or
// Kata runs amd64 targets, the Arm part runs arm64 targets, and the plan drops as incompatible
// only a target that the inventory finds on neither platform. The inventory gives a platform only
// to a target a part may run, so the plan may drop as manual or as a test suite only a target
// that has none: a selection that lost a target the inventory finds runnable calls it manual. The
// plan names the Arm platform it read, on which its Arm part tests.
func TestBuildPlanRefusesATargetOnAPartOfAnotherPlatform(t *testing.T) {
	t.Parallel()
	const armTest, nativeTest = "//r:arm_only_test", "//a:a_test"
	withPlatform := func(inventory []buildTarget, label, platform string) []buildTarget {
		inventory = slices.Clone(inventory)
		for i := range inventory {
			if inventory[i].Label == label {
				inventory[i].Platform = platform
			}
		}
		return inventory
	}
	for _, tc := range []struct {
		name, want string
		kata       bool
		edit       func(p *buildPlan, inventory []buildTarget) []buildTarget
	}{
		{name: "platforms_agree"},
		{name: "kata_part_runs_amd64", kata: true},
		{name: "arm_target_on_a_native_part", want: `the plan gives target //r:arm_only_test, of platform "arm64" in the inventory, to part 1 on amd64`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				p.Parts[0].Targets = append(p.Parts[0].Targets, armTest)
				p.Parts = p.Parts[:len(p.Parts)-1]
				return inventory
			}},
		{name: "native_target_on_the_arm_part", want: `the plan gives target //a:a_test, of platform "amd64" in the inventory, to part 3 on arm64`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				p.Parts[0].Targets = slices.DeleteFunc(p.Parts[0].Targets, func(l string) bool { return l == nativeTest })
				p.Parts[2].Targets = append(p.Parts[2].Targets, nativeTest)
				return inventory
			}},
		{name: "arm_target_on_the_kata_part", kata: true, want: `the plan gives target //r:arm_only_test, of platform "arm64" in the inventory, to part 3 on kata`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				return withPlatform(inventory, armTest, BuildArchArm)
			}},
		{name: "target_without_a_platform", want: `the plan gives target //a:a_test, of platform "" in the inventory, to part 1 on amd64`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				return withPlatform(inventory, nativeTest, "")
			}},
		{name: "incompatible_target_on_a_platform", want: `the plan drops target //m:manual_library as incompatible, and the inventory gives it platform "amd64"`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				p.Dropped[0].Reason = droppedIncompatible
				return withPlatform(inventory, "//m:manual_library", BuildArchNative)
			}},
		{name: "runnable_target_dropped_as_manual", want: `the plan drops target //m:manual_library as manual, and the inventory gives it platform "amd64"`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				return withPlatform(inventory, "//m:manual_library", BuildArchNative)
			}},
		{name: "target_incompatible_on_both_dropped_as_manual", want: `the plan drops target //m:manual_library as manual, and the inventory gives it platform "none"`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				return withPlatform(inventory, "//m:manual_library", buildPlatformNone)
			}},
		{name: "runnable_target_dropped_as_a_test_suite", want: `the plan drops target //m:manual_library as test_suite, and the inventory gives it platform "arm64"`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				p.Dropped[0].Reason = droppedTestSuite
				return withPlatform(inventory, "//m:manual_library", BuildArchArm)
			}},
		{name: "plan_names_no_arm_platform", want: "the plan names no Arm platform",
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				p.Platforms.Arm = ""
				return inventory
			}},
		{name: "plan_read_another_native_platform_than_its_job_was_submitted_with",
			want: `the plan read the native platform "//example:amd64" and the Arm platform "//bazel/remote:linux_arm64", and Dispatch submitted its Job with "" and "//bazel/remote:linux_arm64"`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				p.Platforms.Native = "//example:amd64"
				return inventory
			}},
		{name: "plan_read_another_arm_platform_than_its_job_was_submitted_with",
			want: `the plan read the native platform "" and the Arm platform "//example:arm64", and Dispatch submitted its Job with "" and "//bazel/remote:linux_arm64"`,
			edit: func(p *buildPlan, inventory []buildTarget) []buildTarget {
				p.Platforms.Arm = "//example:arm64"
				return inventory
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.armPart()
			if tc.kata {
				r.extraArch = BuildArchKata
			}
			p, inventory := r.plan(), r.inventory()
			if tc.edit != nil {
				inventory = tc.edit(&p, inventory)
			}
			got := checkPlan(r.s, r.tester.Settings, p, inventory, r.tester.Settings.Parts, r.tester.Settings.platforms())
			if tc.want == "" && got != "" || tc.want != "" && !strings.Contains(got, tc.want) {
				t.Fatalf("checkPlan() = %q, want %q", got, tc.want)
			}
		})
	}
}

// The inventory comes from a Job of its own, which runs no part of the plan's command: the first
// read submits the plan Job and the inventory Job, each with its own run token, and the run sends
// no part until both have ended.
func TestBuildServiceTakesTheInventoryFromItsOwnJob(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	if read := r.read(); read.State != BuildPending {
		t.Fatalf("the first read: state %v (%s), want pending", read.State, read.Reason)
	}
	plans, inventories := r.jobsOf(BuildRolePlan), r.jobsOf(BuildRoleInventory)
	if len(plans) != 1 || len(inventories) != 1 {
		t.Fatalf("the first read made plan Jobs %v and inventory Jobs %v, want one of each", plans, inventories)
	}
	plan, inventory := plans[0], inventories[0]
	if r.token(plan) == r.token(inventory) || strings.TrimSuffix(plan, "-plan")+"-inventory" != inventory {
		t.Fatalf("plan Job %s and inventory Job %s, want the inventory named after the plan's run key, with a token of its own", plan, inventory)
	}
	_, planCommand := BuildPlanCheckoutForTest(t, r.tester, r.jobName(plan))
	_, inventoryCommand := BuildPlanCheckoutForTest(t, r.tester, r.jobName(inventory))
	if !strings.Contains(inventoryCommand, "MB_ROLE='inventory'") || !strings.Contains(inventoryCommand, "mb_put all-targets.json") ||
		strings.Contains(inventoryCommand, "selected.query") || strings.Contains(inventoryCommand, "mb_put plan.json") {
		t.Fatalf("the inventory Job's command does not store the inventory alone, or runs the plan's selection:\n%s", inventoryCommand)
	}
	if strings.Contains(planCommand, "mb_put all-targets.json") {
		t.Fatalf("the plan Job's command stores an inventory:\n%s", planCommand)
	}
	objects := r.planObjects()
	r.run(plan, jobRun{objects: map[string][]byte{BuildPlanObject: objects[BuildPlanObject]}})
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != 0 {
		t.Fatalf("with the inventory Job still running: state %v (%s), part Jobs %v; want pending with none", read.State, read.Reason, r.jobsOf(BuildRolePart))
	}
	r.run(inventory, jobRun{objects: map[string][]byte{BuildInventoryObject: objects[BuildInventoryObject]}})
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRolePart)) != len(r.plan().Parts) {
		t.Fatalf("after both Jobs: state %v (%s), part Jobs %v; want pending with %d", read.State, read.Reason, r.jobsOf(BuildRolePart), len(r.plan().Parts))
	}
}

// A run gives no result where the inventory Job's inventory and the plan Job's plan disagree, or
// where either Job gives no result of its role.
func TestBuildServiceRefusesAPlanItsInventoryJobContradicts(t *testing.T) {
	t.Parallel()
	inventoryRun := func(inventory []buildTarget) jobRun {
		return jobRun{objects: map[string][]byte{BuildInventoryObject: mustJSON(inventory)}}
	}
	for _, tc := range []struct {
		name, want string
		plan       func(objects map[string][]byte) map[string][]byte
		inventory  func(r *buildRig) jobRun
	}{
		{name: "inventory_holds_a_target_the_plan_omits", want: `the plan omits targets in the inventory: ["//z:z_test"]`,
			inventory: func(r *buildRig) jobRun {
				return inventoryRun(append(r.inventory(), buildTarget{Label: "//z:z_test", Test: true, Platform: BuildArchNative}))
			}},
		{name: "plan_lists_a_target_the_inventory_lacks", want: "the plan changes or invents target //b:b_test",
			inventory: func(r *buildRig) jobRun {
				return inventoryRun(slices.DeleteFunc(r.inventory(), func(target buildTarget) bool { return target.Label == "//b:b_test" }))
			}},
		{name: "inventory_job_failed", want: "the Job ended Failed",
			inventory: func(*buildRig) jobRun { return jobRun{end: "failed:BackoffLimitExceeded"} }},
		{name: "inventory_job_stores_no_inventory", want: "object all-targets.json is not in the manifest",
			inventory: func(*buildRig) jobRun { return jobRun{objects: map[string][]byte{}} }},
		{name: "plan_job_stores_an_inventory", want: "the manifest names object all-targets.json, which a plan Job does not store",
			plan: func(objects map[string][]byte) map[string][]byte { return objects }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBuildRig(t)
			r.read()
			plans, inventories := r.jobsOf(BuildRolePlan), r.jobsOf(BuildRoleInventory)
			if len(plans) != 1 || len(inventories) != 1 {
				t.Fatalf("the first read made plan Jobs %v and inventory Jobs %v, want one of each", plans, inventories)
			}
			objects := r.planObjects()
			planObjects := map[string][]byte{BuildPlanObject: objects[BuildPlanObject]}
			if tc.plan != nil {
				planObjects = tc.plan(objects)
			}
			r.run(plans[0], jobRun{objects: planObjects})
			run := inventoryRun(r.inventory())
			if tc.inventory != nil {
				run = tc.inventory(r)
			}
			if run.end != "" {
				r.finishJob(inventories[0], run)
			} else {
				r.run(inventories[0], run)
			}
			wantNoResult(t, r.atReadAgain(r.read()), tc.want)
			if parts := r.jobsOf(BuildRolePart); len(parts) != 0 {
				t.Fatalf("the run sent part Jobs %v of a plan that its inventory Job does not confirm", parts)
			}
		})
	}
}

// A run whose journal holds a plan Job and no inventory Job, such as one that a release before the
// inventory Job started, gets its inventory Job at the next read.
func TestBuildServiceSubmitsTheInventoryOfARunWithOnlyAPlan(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.read()
	if inventories := r.jobsOf(BuildRoleInventory); len(inventories) == 1 {
		name := r.jobName(inventories[0])
		r.jr.mu.Lock()
		r.jr.events = slices.DeleteFunc(r.jr.events, func(e BuildEvent) bool { return e.Job == inventories[0] })
		r.jr.mu.Unlock()
		r.mgr.remove(name)
	}
	if len(r.jobsOf(BuildRolePlan)) != 1 || len(r.jobsOf(BuildRoleInventory)) != 0 {
		t.Fatalf("the journal holds plan Jobs %v and inventory Jobs %v, want one plan Job alone", r.jobsOf(BuildRolePlan), r.jobsOf(BuildRoleInventory))
	}
	if read := r.read(); read.State != BuildPending || len(r.jobsOf(BuildRoleInventory)) != 1 {
		t.Fatalf("read of a run with only a plan Job: state %v (%s), inventory Jobs %v; want pending with one", read.State, read.Reason, r.jobsOf(BuildRoleInventory))
	}
}

// Dispatch records in the intents of a run's plan Job and inventory Job the platforms it submitted
// each with, and an inventory Job that it submits after a restart reads the plan Job's platforms,
// whatever the settings then give.
func TestBuildServiceRecordsThePlatformsItSubmitsThePlanWith(t *testing.T) {
	t.Parallel()
	r := newBuildRig(t)
	r.read()
	want := r.tester.Settings.platforms()
	plans, inventories := r.jobsOf(BuildRolePlan), r.jobsOf(BuildRoleInventory)
	if len(plans) != 1 || len(inventories) != 1 {
		t.Fatalf("the first read made plan Jobs %v and inventory Jobs %v, want one of each", plans, inventories)
	}
	for _, job := range []string{plans[0], inventories[0]} {
		if got := r.jobEvent(job, BuildJobIntent).Platforms; got == nil || *got != want {
			t.Fatalf("the intent of %s records the platforms %+v, want the ones Dispatch submitted it with, %+v", job, got, want)
		}
	}
	name := r.jobName(inventories[0])
	r.jr.mu.Lock()
	r.jr.events = slices.DeleteFunc(r.jr.events, func(e BuildEvent) bool { return e.Job == inventories[0] })
	r.jr.mu.Unlock()
	r.mgr.remove(name)
	r.restart(func(bt *BuildTester) {
		bt.Settings.NativePlatform, bt.Settings.ArmPlatform = "//settings:amd64", "//settings:arm64"
	})
	r.read()
	inventories = r.jobsOf(BuildRoleInventory)
	if len(inventories) != 1 {
		t.Fatalf("the read after the restart made inventory Jobs %v, want one", inventories)
	}
	_, command := BuildPlanCheckoutForTest(t, r.tester, r.jobName(inventories[0]))
	for variable, value := range map[string]string{"MB_NATIVE_PLATFORM": want.Native, "MB_ARM_PLATFORM": want.Arm} {
		if !strings.Contains(command, variable+"="+shellQuote(value)+"\n") {
			t.Errorf("the inventory Job submitted after the restart does not set %s to %q, the plan Job's", variable, value)
		}
	}
	if got := r.jobEvent(inventories[0], BuildJobIntent).Platforms; got == nil || *got != want {
		t.Errorf("the intent of the inventory Job submitted after the restart records the platforms %+v, want the plan Job's %+v", got, want)
	}
}

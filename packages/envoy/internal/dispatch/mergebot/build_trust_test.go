package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// TestMergeBotBuildServiceTrust is c-build-trust: Dispatch takes a run's objects only from its own
// Jobs, tied to the pod that it saw on the worker and to that pod's termination message.
func TestMergeBotBuildServiceTrust(t *testing.T) {
	t.Parallel()
	const bepCompleted = `{"id":{"targetCompleted":{"label":%q,"configuration":{"id":%q}}},"completed":{"success":true}}` + "\n"
	const bepPassedSummary = `{"id":{"testSummary":{"label":%q,"configuration":{"id":%q}}},"testSummary":{"overallStatus":"PASSED"}}` + "\n"

	for _, tc := range []struct {
		name   string
		run    func(t *testing.T, r *buildRig) BuildRead
		passes bool
		want   string
	}{
		{name: "own_job", passes: true, run: func(t *testing.T, r *buildRig) BuildRead { return r.partsRun(nil) }},
		{name: "other_job", want: "names worker Job", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {manifest: func(m *buildManifest) { m.JobUID = "uid-worker-of-another-sender" }}})
		}},
		{name: "same_name_replacement", want: "uid-replacement", run: func(t *testing.T, r *buildRig) BuildRead {
			parts := r.toParts(jobRun{})
			r.mgr.edit(r.jobName(parts[0]), func(j *fakeBuildJob) { j.job.UID = "uid-replacement" })
			r.run(parts[0], jobRun{objects: r.partObjects(1, 0, nil)})
			return r.read()
		}},
		{name: "replacement_after_restart", want: "uid-replacement", run: func(t *testing.T, r *buildRig) BuildRead {
			parts := r.toParts(jobRun{})
			r.tester = &BuildTester{Settings: r.tester.Settings, Manager: r.mgr, Worker: r.wk, Bucket: r.bkt, Journal: r.jr}
			r.mgr.edit(r.jobName(parts[1]), func(j *fakeBuildJob) { j.job.UID = "uid-replacement" })
			r.run(parts[0], jobRun{objects: r.partObjects(1, 0, nil)})
			return r.read()
		}},
		{name: "replacement_pod", want: "recorded no end of pod first-pod", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {pods: []runPod{{name: "first-pod"}, {publishes: true}}, claim: "first-pod"}})
		}},
		{name: "pod_owner_mismatch", want: "did not see on the worker", run: func(t *testing.T, r *buildRig) BuildRead {
			parts := r.toParts(jobRun{})
			workerUID := "uid-worker-" + parts[0]
			r.run(parts[0], jobRun{objects: r.partObjects(1, 0, nil), pods: []runPod{{publishes: true, owner: "uid-another-job"}}})
			r.wk.mu.Lock()
			delete(r.wk.pods, workerUID)
			r.wk.mu.Unlock()
			r.run(parts[1], jobRun{objects: r.partObjects(2, 0, nil)})
			return r.read()
		}},
		{name: "pod_unwitnessed", want: "did not see on the worker", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {pods: []runPod{{publishes: true, hidden: true}}}})
		}},
		{name: "arm_part_succeeded_pod", passes: true, run: func(t *testing.T, r *buildRig) BuildRead {
			arm := r.armPart()
			return r.partsRun(map[int]jobRun{arm: {claim: "-"}})
		}},
		{name: "arm_part_other_pod", want: "the manifest names pod", run: func(t *testing.T, r *buildRig) BuildRead {
			arm := r.armPart()
			return r.partsRun(map[int]jobRun{arm: {claim: "-", manifest: func(m *buildManifest) { m.Pod, m.PodUID = "another-pod", "uid-another-pod" }}})
		}},
		{name: "arm_part_replacement_pod", passes: true, run: func(t *testing.T, r *buildRig) BuildRead {
			arm := r.armPart()
			return r.partsRun(map[int]jobRun{arm: {claim: "-", pods: []runPod{{fails: true}, {publishes: true}}}})
		}},
		{name: "arm_part_end_not_recorded", want: "recorded no end", run: func(t *testing.T, r *buildRig) BuildRead {
			arm := r.armPart()
			return r.partsRun(map[int]jobRun{arm: {claim: "-", pods: []runPod{{publishes: true, endHidden: true}}}})
		}},
		{name: "other_worker_copy", want: "worker's copy", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {workerToken: "token-of-another-sender"}})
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
		{name: "no_manifest", want: "stored no manifest", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {afterPublish: func(r *buildRig, job string, _ buildManifest) {
				r.bkt.mu.Lock()
				delete(r.bkt.objects, r.tester.Settings.object(job, BuildManifestObject))
				r.bkt.mu.Unlock()
			}}})
		}},
		{name: "foreign_publication_matching_fields", want: "is not the termination message's", run: func(t *testing.T, r *buildRig) BuildRead {
			parts := r.toParts(jobRun{})
			foreign := func(m buildManifest) []byte {
				data := mustJSON(m)
				return append(data[:len(data)-1], []byte(`,"by":"another writer"}`)...)
			}
			r.run(parts[0], jobRun{objects: r.partObjects(1, 0, nil), foreign: foreign})
			r.run(parts[1], jobRun{objects: r.partObjects(2, 0, nil)})
			return r.read()
		}},
		{name: "foreign_plan_output", want: "is not the one its manifest gives", run: func(t *testing.T, r *buildRig) BuildRead {
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			r.run(plan, jobRun{objects: r.planObjects(), afterPublish: func(r *buildRig, job string, m buildManifest) {
				foreign := r.plan()
				foreign.Parts[0].Targets, foreign.Parts[1].Targets = foreign.Parts[1].Targets, foreign.Parts[0].Targets
				data := mustJSON(foreign)
				r.bkt.replace(r.tester.Settings.object(job, BuildPlanObject), data)
			}})
			return r.read()
		}},
		{name: "manifest_digest_mismatch", want: "is not the one its manifest gives", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {manifest: func(m *buildManifest) {
				for i := range m.Objects {
					if m.Objects[i].Name == BuildBEPObject {
						m.Objects[i].SHA256 = strings.Repeat("0", 64)
					}
				}
			}}})
		}},
		{name: "digest_from_other_container", want: "gives no manifest digest", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {otherContainer: true, message: func(string) string { return "LEGION_REMOTE_TEST_EXIT=0\n" }}})
		}},
		{name: "termination_message_missing", want: "gives no manifest digest", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {message: func(string) string { return "" }}})
		}},
		{name: "planned_test_without_summary", want: "has no result", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			label := r.plan().Parts[0].Targets[0]
			objects[BuildBEPObject] = []byte(fmt.Sprintf(`{"id":{"targetCompleted":{"label":%q}},"completed":{"success":true}}`+"\n", label) + bepEnd(0))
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
			r.run(r.jobsOf(BuildRolePlan)[0], jobRun{objects: r.planObjects()})
			return r.read()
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
		{name: "arm_part_end_before_phase", passes: true, run: func(t *testing.T, r *buildRig) BuildRead {
			arm := r.armPart()
			return r.partsRun(map[int]jobRun{arm: {claim: "-", pods: []runPod{{publishes: true, endsRunning: true}}}})
		}},
		{name: "bep_failed_configuration_then_passed_exit0", want: "Bazel exit is 0 beside", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			label := r.plan().Parts[0].Targets[0]
			objects[BuildBEPObject] = []byte(fmt.Sprintf(`{"id":{"testSummary":{"label":%q,"configuration":{"id":"a"}}},"testSummary":{"overallStatus":"FAILED"}}`+"\n"+
				`{"id":{"testSummary":{"label":%q,"configuration":{"id":"b"}}},"testSummary":{"overallStatus":"PASSED"}}`+"\n", label, label) + bepEnd(0))
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "bep_build_failure_then_passed_summary_exit0", want: "Bazel exit is 0 beside", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			label := r.plan().Parts[0].Targets[0]
			objects[BuildBEPObject] = []byte(fmt.Sprintf(`{"id":{"targetCompleted":{"label":%q}},"completed":{"success":false}}`+"\n"+
				`{"id":{"testSummary":{"label":%q}},"testSummary":{"overallStatus":"PASSED"}}`+"\n", label, label) + bepEnd(0))
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "manifest_unexpected_name", want: "which no Job of a run stores", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			objects["extra.bin"] = []byte("bytes a test stored")
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "run_bytes_over_cap", want: "Dispatch holds for a run", run: func(t *testing.T, r *buildRig) BuildRead {
			r.tester.Settings.MaxRunBytes = int64(len(r.planObjects()[BuildPlanObject])) + 64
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
			objects[BuildBEPObject] = []byte(fmt.Sprintf(`{"id":{"testSummary":{"label":%q}},"testSummary":{"overallStatus":"PASSED"}}`+"\n", label) + bepEnd(0))
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "bep_finished_payload_on_progress", want: "invalid buildFinished", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			label := r.plan().Parts[0].Targets[0]
			end := strings.Replace(bepEnd(0), `{"buildFinished":{}}`, `{"progress":{"opaqueCount":1}}`, 1)
			objects[BuildBEPObject] = []byte(fmt.Sprintf(bepCompleted+bepPassedSummary, label, "a", label, "a") + end)
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "bep_target_completion_after_last_message", want: "event after its last message", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			label := r.plan().Parts[0].Targets[0]
			objects[BuildBEPObject] = []byte(bepEnd(0) + fmt.Sprintf(bepCompleted+bepPassedSummary, label, "a", label, "a"))
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "bep_summary_borrows_completion_from_another_configuration", want: "has no result", run: func(t *testing.T, r *buildRig) BuildRead {
			objects := r.partObjects(1, 0, nil)
			label := r.plan().Parts[0].Targets[0]
			objects[BuildBEPObject] = []byte(fmt.Sprintf(bepCompleted+bepPassedSummary, label, "a", label, "b") + bepEnd(0))
			return r.partsRun(map[int]jobRun{1: {objects: objects}})
		}},
		{name: "arm_part_without_arm_job", want: "gives no Arm Job", run: func(t *testing.T, r *buildRig) BuildRead {
			r.armPart()
			r.tester.Settings.ArmJob = nil
			r.read()
			r.run(r.jobsOf(BuildRolePlan)[0], jobRun{objects: r.planObjects()})
			return r.read()
		}},
		{name: "plan_drops_a_target_it_also_lists", want: "both lists and drops", run: func(t *testing.T, r *buildRig) BuildRead {
			r.read()
			p := r.plan()
			p.Dropped = append(p.Dropped, buildDropped{Label: p.Targets[0].Label, Reason: droppedManual})
			r.run(r.jobsOf(BuildRolePlan)[0], jobRun{objects: map[string][]byte{BuildPlanObject: mustJSON(p)}})
			return r.read()
		}},
		{name: "plan_drops_a_target_for_no_known_reason", want: "for the reason", run: func(t *testing.T, r *buildRig) BuildRead {
			r.read()
			p := r.plan()
			p.Dropped = append(p.Dropped, buildDropped{Label: "//x:gone", Reason: "because"})
			r.run(r.jobsOf(BuildRolePlan)[0], jobRun{objects: map[string][]byte{BuildPlanObject: mustJSON(p)}})
			return r.read()
		}},
		{name: "kata_part_keeps_its_prefix", passes: true, run: func(t *testing.T, r *buildRig) BuildRead {
			kata := r.kataPart()
			read := r.partsRun(map[int]jobRun{kata: {claim: "-"}})
			if name := r.jobsOf(BuildRolePart)[kata-1]; !strings.HasPrefix(name, "mbb-kata-") {
				t.Fatalf("the Kata part's run key is %s, want the mbb-kata- prefix its admission holds apart", name)
			}
			return read
		}},
		{name: "kata_part_under_another_classs_key", want: "whose run keys begin mbb-kata-", run: func(t *testing.T, r *buildRig) BuildRead {
			kata := r.kataPart()
			parts := r.toParts(jobRun{})
			r.renameRun(parts[kata-1], strings.Replace(parts[kata-1], "mbb-kata-", "mbb-", 1))
			for i, name := range r.jobsOf(BuildRolePart) {
				run := jobRun{objects: r.partObjects(i+1, 0, nil)}
				if i == kata-1 {
					run.claim = "-"
				}
				r.run(name, run)
			}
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
			read := tc.run(t, r)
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

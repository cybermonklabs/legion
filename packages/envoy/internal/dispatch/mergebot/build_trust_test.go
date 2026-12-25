package mergebot

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// TestMergeBotBuildServiceTrust is c-build-trust: Dispatch takes a run's objects only from its own
// Jobs, tied to the pod that it saw on the worker and to that pod's termination message.
func TestMergeBotBuildServiceTrust(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, r *buildRig) BuildRead
		// passes says the run passes; else want names the reason of a run with no result.
		passes bool
		want   string
	}{
		{name: "own_job", passes: true, run: func(t *testing.T, r *buildRig) BuildRead { return r.partsRun(nil) }},
		{name: "other_job", want: "names worker Job", run: func(t *testing.T, r *buildRig) BuildRead {
			// The objects name another Job's pod and worker copy.
			return r.partsRun(map[int]jobRun{1: {manifest: func(m *buildManifest) { m.JobUID = "uid-worker-of-another-sender" }}})
		}},
		{name: "same_name_replacement", want: "uid-replacement", run: func(t *testing.T, r *buildRig) BuildRead {
			parts := r.toParts(jobRun{})
			r.mgr.edit(parts[0], func(j *fakeBuildJob) { j.job.UID = "uid-replacement" })
			r.run(parts[0], jobRun{objects: r.partObjects(1, 0, nil)})
			return r.read()
		}},
		{name: "replacement_after_restart", want: "uid-replacement", run: func(t *testing.T, r *buildRig) BuildRead {
			parts := r.toParts(jobRun{})
			// Dispatch restarts: a new tester reads the same journal. Another sender replaced the Job.
			r.tester = &BuildTester{Settings: r.tester.Settings, Manager: r.mgr, Worker: r.wk, Bucket: r.bkt, Journal: r.jr}
			r.mgr.edit(parts[1], func(j *fakeBuildJob) { j.job.UID = "uid-replacement" })
			r.run(parts[0], jobRun{objects: r.partObjects(1, 0, nil)})
			return r.read()
		}},
		{name: "replacement_pod", want: "recorded no end of pod first-pod", run: func(t *testing.T, r *buildRig) BuildRead {
			// The claim names the first pod; a replacement pod of the same Job published.
			return r.partsRun(map[int]jobRun{1: {pods: []runPod{{name: "first-pod"}, {publishes: true}}, claim: "first-pod"}})
		}},
		{name: "pod_owner_mismatch", want: "did not see on the worker", run: func(t *testing.T, r *buildRig) BuildRead {
			parts := r.toParts(jobRun{})
			workerUID := "uid-worker-" + parts[0]
			// The pod that the worker lists under the Job is owned by another Job.
			r.run(parts[0], jobRun{objects: r.partObjects(1, 0, nil), pods: []runPod{{publishes: true, owner: "uid-another-job"}}})
			r.wk.mu.Lock()
			delete(r.wk.pods, workerUID)
			r.wk.mu.Unlock()
			return r.read()
		}},
		{name: "pod_unwitnessed", want: "did not see on the worker", run: func(t *testing.T, r *buildRig) BuildRead {
			return r.partsRun(map[int]jobRun{1: {pods: []runPod{{publishes: true, hidden: true}}}})
		}},
		{name: "arm_part_succeeded_pod", passes: true, run: func(t *testing.T, r *buildRig) BuildRead {
			r.arm[2] = true
			return r.partsRun(map[int]jobRun{2: {claim: "-"}})
		}},
		{name: "arm_part_other_pod", want: "the manifest names pod", run: func(t *testing.T, r *buildRig) BuildRead {
			r.arm[2] = true
			return r.partsRun(map[int]jobRun{2: {claim: "-", manifest: func(m *buildManifest) { m.Pod, m.PodUID = "another-pod", "uid-another-pod" }}})
		}},
		{name: "arm_part_replacement_pod", passes: true, run: func(t *testing.T, r *buildRig) BuildRead {
			r.arm[2] = true
			return r.partsRun(map[int]jobRun{2: {claim: "-", pods: []runPod{{fails: true}, {publishes: true}}}})
		}},
		{name: "arm_part_end_not_recorded", want: "recorded no end", run: func(t *testing.T, r *buildRig) BuildRead {
			r.arm[2] = true
			return r.partsRun(map[int]jobRun{2: {claim: "-", pods: []runPod{{publishes: true, endHidden: true}}}})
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
			// Another writer stored a coherent manifest first: it names the witnessed pod and worker
			// Job and the staging commit, with the same objects, and one more field.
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
				// Another writer stored the plan output; the plan Job's manifest gives another digest.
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
		{name: "delete_uid_mismatch", run: func(t *testing.T, r *buildRig) BuildRead {
			r.read()
			plan := r.jobsOf(BuildRolePlan)[0]
			own := r.jobUID(plan)
			// Between Dispatch's read and its delete, another sender replaces the Job.
			r.mgr.beforeDelete = func() { r.mgr.edit(plan, func(j *fakeBuildJob) { j.job.UID = "uid-replacement" }) }
			err := r.tester.DeleteOwnJob(context.Background(), r.s.Repo, plan)
			if err == nil {
				t.Fatal("the delete with a stale UID precondition reported success")
			}
			if got := r.jobUID(plan); got != "uid-replacement" {
				t.Fatalf("the manager's Job %s has UID %q, want the replacement left in place", plan, got)
			}
			if len(r.mgr.deletes) != 1 || r.mgr.deletes[0] != plan+"/"+own {
				t.Fatalf("deletes %q, want one with the precondition on Dispatch's UID %s", r.mgr.deletes, own)
			}
			// A second try reads the replacement, refuses it and sends no call.
			r.mgr.beforeDelete = nil
			if err := r.tester.DeleteOwnJob(context.Background(), r.s.Repo, plan); !errors.Is(err, ErrBuildJobRefused) {
				t.Fatalf("delete of the replacement: %v, want a refusal", err)
			}
			if len(r.mgr.deletes) != 1 {
				t.Fatalf("the refused delete reached the manager: %q", r.mgr.deletes)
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

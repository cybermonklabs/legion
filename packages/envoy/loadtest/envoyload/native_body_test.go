package envoyload

import (
	"encoding/base64"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/githubevent"
)

// nativeTestBodies is each family's body in testdata/profiles-native-synthetic.yaml, its copied
// bytes a second over κ_f, its stored rate times its histogram's mean in the contexts the plan
// draws: 7500 / (1.0 × 2.5), 8320 / (0.8 × 5.2), 650 / (0.5 × 1.3), 900 / (0.4 × 1.5) and
// 160 / (0.2 × 1). other has no copies, so no body.
var nativeTestBodies = map[string]int{"github": 3000, "team": 2000, "agent": 1000, "dispatch": 1500, "envoy_kept": 800}

// nativeTestEffective is the run the driver applies from the render of the committed run file name
// over the synthetic profiles file, with replacements, old and new strings in turn, made in it.
func nativeTestEffective(t *testing.T, name string, replacements ...string) *EffectiveRun {
	t.Helper()
	opts := nativeTestOptions(t, name)
	opts.Profiles = []byte(strings.NewReplacer(replacements...).Replace(string(opts.Profiles)))
	jobs := renderJobsForTest(t, opts)
	staged, err := base64.StdEncoding.DecodeString(driverEnv(t, jobs[0])["RUN_FILE_B64"].(string))
	if err != nil {
		t.Fatal(err)
	}
	rf, err := ParseRunFile(staged)
	if err != nil {
		t.Fatal(err)
	}
	rf.Harness.Commit = testHarnessCommit
	eff, err := ValidateRunFile(rf, nil)
	if err != nil {
		t.Fatalf("the staged run file does not validate: %v", err)
	}
	return eff
}

// Each native source of a family stores the family's body, its data bytes β_f / κ_f of the
// version's own one-times values: a step's sources, the full-store burst's on the plan's routed
// subjects and the margin ladder's on its raised subjects alike, at one-times, ten-times and the
// fanout stress, which doubles each message's recipients and keeps each body's size. A family with
// no copies stores its source as it is, and a padded GitHub source still names its repository.
// The fanout stress's direct mail draws 4 contexts of a session, so its sessions hold up to 4.
func TestEachNativeSourceOfAFamilyStoresItsFamilysBody(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name         string
		replacements []string
	}{
		{nativeTestRunFiles[0], nil},
		{"runs/native/router/broad-follow-p4-s20903.yaml", []string{"{contexts: 3, share: 0.1}", "{contexts: 4, share: 0.1}"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			eff := nativeTestEffective(t, c.name, c.replacements...)
			if !reflect.DeepEqual(eff.Native.BodyBytes, nativeTestBodies) {
				t.Fatalf("the run's bodies are %v, want %v", eff.Native.BodyBytes, nativeTestBodies)
			}
			n := &nativeWorkload{run: eff.Native}
			stores := func(t *testing.T, id, subject, summary string) {
				t.Helper()
				family := bus.SubjectFamily(subject)
				envelope, err := n.source(id, subject, summary)
				if err != nil {
					t.Fatalf("the %s source on %s: %v", family, subject, err)
				}
				want, sized := nativeTestBodies[family]
				if !sized {
					want = len(workloadRaw(nativeSource(id, subject, summary)))
				}
				if got := len(workloadRaw(envelope)); got != want {
					t.Errorf("the %s source %s on %s stores %d data bytes, want %d", family, id, subject, got, want)
				}
				if family == nativeGitHubFamily {
					_, repository, _ := contracts.SubjectProject(subject)
					if owner, repo, named, err := githubevent.Repository(subject, workloadRaw(envelope)); err != nil || !named || owner+"/"+repo != repository {
						t.Errorf("the padded GitHub source on %s names %s/%s (%t, %v), want %s", subject, owner, repo, named, err, repository)
					}
				}
			}
			for _, phase := range eff.Phases {
				profile := phase.Profiles[0]
				t.Run(phase.Name+"/"+profile.Scale, func(t *testing.T) {
					schedule, err := BuildSchedule(profile, eff.Run.Seed, 3*time.Minute)
					if err != nil {
						t.Fatal(err)
					}
					plan, err := planNative(&schedule, eff.Native.Settings.ContextCap, 0)
					if err != nil {
						t.Fatal(err)
					}
					seen := map[string]bool{}
					for i, m := range schedule.Messages {
						seen[m.Family] = true
						stores(t, fmt.Sprintf("load-%d", i+1), m.Subject, "Load workload")
					}
					for family := range nativeTestBodies {
						if !seen[family] {
							t.Errorf("the %s schedule stores no %s source", profile.Scale, family)
						}
					}
					for i, subject := range plan.routed {
						stores(t, fmt.Sprintf("load-burst-%d", 100000+i), subject, "full-store burst")
					}
					raised, err := BuildSchedule(profile, eff.Run.Seed, 3*time.Minute)
					if err != nil {
						t.Fatal(err)
					}
					margin, err := planNative(&raised, eff.Native.Settings.ContextCap, eff.Native.Setup.Partitions)
					if err != nil {
						t.Fatal(err)
					}
					if len(margin.marginSubjects()) == 0 {
						t.Fatal("the margin plan raises no subject")
					}
					for i, subject := range margin.marginSubjects() {
						stores(t, fmt.Sprintf("load-margin-%d", 100000+i), subject, "margin rung")
					}
				})
			}
		})
	}
}

// The render refuses a family whose body is below the family's smallest source, naming the family,
// its body and that size, since no padding shrinks an envelope; a source longer than its family's
// body refuses to be stored, naming them.
func TestANativeBodyBelowItsFamilysSmallestSourceIsRefused(t *testing.T) {
	t.Parallel()
	opts := nativeTestOptions(t, nativeTestRunFiles[0])
	small := strings.Replace(string(opts.Profiles), "envoy_kept: 160,", "envoy_kept: 2,", 1)
	if small == string(opts.Profiles) {
		t.Fatal("the synthetic profiles file holds no envoy_kept copied bytes of 160")
	}
	opts.Profiles = []byte(small)
	_, err := RenderJobManifest(opts)
	if err == nil {
		t.Fatal("the render takes an envoy_kept body of 10 bytes")
	}
	for _, part := range []string{"copied_body_bytes_per_s_by_family[envoy_kept]", "10 bytes", "smallest source"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("the refusal %q does not name %s", err, part)
		}
	}
	n := &nativeWorkload{run: &EffectiveNative{BodyBytes: map[string]int{"team": 10}}}
	subject := nativeTopicSubject("team", "load-r1-g0")
	if _, err := n.source("load-1", subject, "Load workload"); err == nil || !strings.Contains(err.Error(), "team") || !strings.Contains(err.Error(), "10 bytes") {
		t.Errorf("a team source above its body of 10 bytes answers %v, want a refusal naming the family and its body", err)
	}
}

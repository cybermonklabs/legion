//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func TestProductionJointCheckWithholdsPassForMissingCases(t *testing.T) {
	var fixedBuild sync.Once
	var jointBuild string
	const jointVerification = ":::check{#k1 when=\"after_merge\"}\n" +
		"At one built revision, verify the protected A delivery contributes a.txt and the protected B delivery contributes b.txt.\n:::\n"
	for _, trial := range []struct {
		name  string
		first int
		plant bool
	}{
		{"a_only", 0, false},
		{"b_only", 1, false},
		{"publish_a_only", 0, true},
		{"publish_b_only", 1, true},
	} {
		t.Run(trial.name, func(t *testing.T) {
			t.Parallel()
			rig := newProductionCoverageRig(t, jointVerification, false, 0)
			a, b := rig.deliveries[0], rig.deliveries[1]
			fixedBuild.Do(func() { jointBuild = b.build })
			if b.build != jointBuild {
				t.Fatalf("trial used build %s, want the same joint build %s", b.build, jointBuild)
			}
			const check = "k1"
			approved := rig.approvedCheck(check)
			type receipt struct{ name, repo, build, subject string }
			required := []receipt{{"a", a.repo, b.build, a.merge}, {"b", b.repo, b.build, b.merge}}
			subjects := []map[string]any{jointDeliverySubject(a), jointDeliverySubject(b)}
			run := func(stage string, cases []productionCoverageDelivery) []receipt {
				t.Helper()
				var actual []receipt
				var evidence []map[string]any
				for _, delivery := range cases {
					t.Run(stage+"_subject_"+delivery.name, func(t *testing.T) {
						if got := rig.origin.Git(t, rig.work, "show", b.build+":"+delivery.name+".txt"); got != delivery.name {
							t.Fatalf("the built tree at %s does not contain the protected behaviour for %s: %q", b.build, delivery.name, got)
						}
						if got := rig.origin.Git(t, rig.work, "merge-base", delivery.merge, b.build); got != delivery.merge {
							t.Fatalf("the built revision %s does not contain protected merge %s: %s", b.build, delivery.merge, got)
						}
						t.Logf("tested %s protected merge %s in build %s", delivery.repo, delivery.merge, b.build)
						actual = append(actual, receipt{delivery.name, delivery.repo, b.build, delivery.merge})
						evidence = append(evidence, map[string]any{
							"delivery": jointDeliverySubject(delivery), "case": "example.com/delivery:TestProtected/" + delivery.name,
							"commit": b.build, "verdict": "pass",
						})
					})
				}
				if trial.plant {
					partial := sendDeliveryPass(t, rig, "v2", approved, b.build, subjects, evidence)
					apitest.RequireRefused(t, partial, http.StatusBadRequest, "RESULT_INPUT")
				} else if slices.Equal(actual, required) {
					apitest.WantStatus(t, "publish the pass supported by both case receipts",
						sendDeliveryPass(t, rig, "v2", approved, b.build, subjects, evidence), http.StatusCreated)
				}
				return actual
			}
			passes := func() int {
				t.Helper()
				observed := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.Issue.Key), check)
				count := 0
				for _, result := range observed.Results {
					if result.Verdict != "pass" {
						continue
					}
					if result.CommitSHA != b.build || result.Session != rig.architect.Token {
						t.Fatalf("recorded joint pass has the wrong actor or build: %+v", result)
					}
					count++
				}
				return count
			}
			rig.requirePending(t, a.pending(check), b.pending(check))
			partial := run("partial", []productionCoverageDelivery{rig.deliveries[trial.first]})
			if !slices.Equal(partial, []receipt{required[trial.first]}) {
				t.Fatalf("partial run receipts = %+v, want only %+v at %s", partial, required[trial.first], b.build)
			}
			if published := passes(); published != 0 {
				t.Fatalf("joint pass reached Dispatch with a required case missing: receipts %+v, required %+v", partial, required)
			}
			rig.requirePending(t, a.pending(check), b.pending(check))
			if trial.plant {
				return
			}
			whole := run("complete", rig.deliveries[:])
			if !slices.Equal(whole, required) || passes() != 1 {
				t.Fatalf("expected one published pass with both required receipts for the same build: %+v", whole)
			}
			rig.requireClose(t)
		})
	}
}

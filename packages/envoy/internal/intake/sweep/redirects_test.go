//go:build unix

package sweep_test

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/intake/sweep"
)

func TestASweepFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		for _, foreign := range []bool{false, true} {
			for _, status := range []int{301, 302, 303, 307, 308} {
				t.Run(fmt.Sprintf("%s/foreign=%t/status=%d", method, foreign, status), func(t *testing.T) {
					t.Parallel()
					rig := newSweepRig(t, proctest.FirstApp.Hook, withinTheKeep)
					log := newHookLog(t, rig.clock, unreachable)
					proxy := rig.serve(log)
					const guid = "b1d2c3e4-0000-4000-8000-000000000601"
					failed := log.send(guid, sentEvent, false)
					rig.clock.Advance(time.Minute)

					var destinations atomic.Int64
					answerDestination := func(w http.ResponseWriter, r *http.Request) {
						destinations.Add(1)
						if method == http.MethodGet {
							_, _ = w.Write([]byte("[]"))
						} else {
							w.WriteHeader(http.StatusAccepted)
						}
					}
					destination := log.server.URL
					if foreign {
						server := githubtest.Serve(t, githubtest.Spec{Handle: answerDestination})
						destination = server.URL
					}
					// Use an admitted operation as the redirect target. Even where net/http
					// rewrites POST to GET and the stand-in refuses it, its record must
					// show no attempted redirect, not merely no destination request.
					path := listPath
					if method == http.MethodPost {
						path = "/app/hook/deliveries/" + fmt.Sprint(failed.ID) + "/attempts"
					}
					log.answer = func(w http.ResponseWriter, r *http.Request) bool {
						if r.URL.Query().Has("redirected") {
							answerDestination(w, r)
							return true
						}
						if r.Method == method {
							http.Redirect(w, r, destination+path+"?redirected=1", status)
							return true
						}
						return false
					}

					report, err := rig.sweeper(t, "processor-a").Pass(t.Context())
					if method == http.MethodGet {
						require.ErrorContains(t, err, fmt.Sprintf("status %d", status), "the original listing redirect is a failure")
						require.Equal(t, []string{"GET " + listPath}, callsOf(proxy.Calls()), "the transport saw a redirect attempt")
					} else {
						require.NoError(t, err)
						require.Equal(t, 1, report.Refused)
						require.Equal(t, []string{"GET " + listPath, attemptsPath(failed.ID)}, callsOf(proxy.Calls()), "the transport saw a redirect attempt")
						stored := rig.recordOf(t, guid)
						require.Zero(t, stored.Attempts, "a redirect was recorded as an accepted redelivery")
						require.Equal(t, 1, stored.Refusals)
						require.False(t, stored.Delivered)
						require.True(t, stored.NextAttemptAt.After(rig.clock.Now()), "the refused delivery lost its next try")
						lines := intaketest.LinesOf(t, rig.logs, sweep.RefusedLine)
						require.Len(t, lines, 1)
						require.Equal(t, float64(status), lines[0]["status"], "the refusal lost the original 3xx")
					}
					require.Zero(t, destinations.Load(), "a redirect destination received a request")
				})
			}
		}
	}
}

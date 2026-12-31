//go:build testhooks

package routes_test

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func nbReads(t *testing.T, seed uint64) {
	mounts, requests, want := sharedCallerParts(t)
	random := rand.New(rand.NewPCG(seed, 10462))
	for _, server := range callerServers {
		var sent []callerMount
		for _, mount := range mounts {
			if server.sends(mount) && mount.method == http.MethodGet {
				sent = append(sent, mount)
			}
		}
		random.Shuffle(len(sent), func(i, j int) { sent[i], sent[j] = sent[j], sent[i] })
		lanes := 4
		if len(sent) < 60 {
			lanes = 1
		}
		for lane := range lanes {
			label := fmt.Sprintf("reads seed %d %s lane %d", seed, server, lane)
			t.Run(label, func(t *testing.T) {
				t.Parallel()
				run := &callerRun{want: want, held: map[callerRow]bool{},
					failures: map[string][]string{}, counts: map[string]map[string]int{}, reached: map[callerReach]bool{}}
				service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
				worlds := map[bool]*callerWorld{true: newCallerReads(t, server, service, iap), false: newCallerReads(t, server, service, iap)}
				held := 0
				for at := lane; at < len(sent); at += lanes {
					mount := sent[at]
					held++
					world := worlds[mount.needsPerson()]
					t.Run(mount.Name(), func(t *testing.T) {
						run.Answers(t, world, mount, requests[mount.Name()](t, world, mount))
					})
				}
				bad := 0
				for pass, failures := range run.failures {
					for _, failure := range failures {
						bad++
						t.Errorf("NBRED %s | %s | %s", label, pass, failure)
					}
				}
				t.Logf("NBLANE %s | %d red | %d reads", label, bad, held)
			})
		}
	}
}

func TestNBReads1(t *testing.T) { nbReads(t, 1) }
func TestNBReads2(t *testing.T) { nbReads(t, 2) }
func TestNBReads3(t *testing.T) { nbReads(t, 3) }
func TestNBReads4(t *testing.T) { nbReads(t, 4) }
func TestNBReads5(t *testing.T) { nbReads(t, 5) }
func TestNBReads6(t *testing.T) { nbReads(t, 6) }

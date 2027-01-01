//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
)

const sweepParts = 12

var sweepFrame = regexp.MustCompile(`internal/dispatch/([^ ]*\.go:[0-9]+)`)

func sweepStack(stack string) string {
	var frames []string
	for _, m := range sweepFrame.FindAllStringSubmatch(stack, -1) {
		if strings.HasPrefix(m[1], "store/connwait/") || strings.HasPrefix(m[1], "store/pool") {
			continue
		}
		frames = append(frames, m[1])
		if len(frames) == 9 {
			break
		}
	}
	return strings.Join(frames, " < ")
}

func sweep(t *testing.T, part int) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	steps, waits := 0, 0
	for index, step := range testserver.TourSteps() {
		if index%sweepParts != part || step.Unserved != "" {
			continue
		}
		name := fmt.Sprintf("%s %s %s", step.Method, step.Pattern, step.Name)
		t.Run(name, func(t *testing.T) {
			on := tour
			build := func() testserver.TourRequest {
				if step.SetupIsolated != nil {
					own, request := step.SetupIsolated(t)
					on = own
					return request
				}
				return step.Setup(t, tour)
			}
			request := build()
			steps++
			for nth := 1; nth <= 80; nth++ {
				key := ""
				if step.Method != http.MethodGet {
					key = uuid.NewString()
				}
				sent := on.Request(t, on.StepRoute(t, step), request, key)
				ctx, refused := connwait.RefuseWait(sent.Context(), nth)
				response := httptest.NewRecorder()
				on.Handler.ServeHTTP(response, sent.WithContext(ctx))
				body := response.Body.String()
				if !refused.Reached() {
					if response.Code != step.Status && step.Status != 0 {
						t.Logf("SWEEPEND %s: after %d waits %d want %d %.160s", name, nth-1, response.Code, step.Status, body)
					}
					return
				}
				waits++
				if response.Code == http.StatusTooManyRequests && strings.Contains(body, "OVERLOADED") ||
					response.Code == http.StatusServiceUnavailable && strings.Contains(body, "DATABASE_BUSY") {
					continue
				}
				fmt.Printf("SWALLOWED %s | wait %d | %d %.140q | %s\n", name, nth, response.Code, body, sweepStack(refused.Stack()))
				if step.Method != http.MethodGet {
					request = build()
				}
			}
		})
	}
	fmt.Printf("SWEPT part %d: %d steps, %d refused waits\n", part, steps, waits)
}

func TestZZSweep0(t *testing.T) { sweep(t, 0) }

func TestZZSweep1(t *testing.T) { sweep(t, 1) }

func TestZZSweep2(t *testing.T) { sweep(t, 2) }

func TestZZSweep3(t *testing.T) { sweep(t, 3) }

func TestZZSweep4(t *testing.T) { sweep(t, 4) }

func TestZZSweep5(t *testing.T) { sweep(t, 5) }

func TestZZSweep6(t *testing.T) { sweep(t, 6) }

func TestZZSweep7(t *testing.T) { sweep(t, 7) }

func TestZZSweep8(t *testing.T) { sweep(t, 8) }

func TestZZSweep9(t *testing.T) { sweep(t, 9) }

func TestZZSweep10(t *testing.T) { sweep(t, 10) }

func TestZZSweep11(t *testing.T) { sweep(t, 11) }

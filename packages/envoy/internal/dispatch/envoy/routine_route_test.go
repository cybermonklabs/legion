package envoy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testport"
)

const (
	routineSendPath      = "/v1/messages/send/routine-v1"
	routinePublishPath   = "/v1/messages/publish/routine-v1"
	routineHeader        = "Envoy-Routine-Delivery"
	routineTargetSession = "ses_routine_target"
	routineRole          = "legion-routine-planner"
)

type postedRoutes struct {
	mu     sync.Mutex
	paths  []string
	bodies []map[string]any
}

func (p *postedRoutes) add(t *testing.T, r *http.Request) {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read the POST to %s: %v", r.URL.Path, err)
	}
	var body map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("decode the POST to %s: %v", r.URL.Path, err)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.paths = append(p.paths, r.URL.Path)
	p.bodies = append(p.bodies, body)
}

func (p *postedRoutes) seen() ([]string, []map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.paths), slices.Clone(p.bodies)
}

func earlierReleaseListener(t *testing.T) (*httptest.Server, *postedRoutes) {
	t.Helper()
	posted := &postedRoutes{}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posted.add(t, r)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == sendRoute:
			_, _ = w.Write([]byte(`{"event_id":"unguarded-send","recipient":"` + routineTargetSession + `"}`))
		case r.Method == http.MethodPost && r.URL.Path == publishRoute:
			_, _ = w.Write([]byte(`{"event_id":"unguarded-publish","holder":"ses_routine_holder"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	t.Cleanup(listener.Close)
	return listener, posted
}

func routineSendInput(guard bool) SendInput {
	return SendInput{
		TargetSession: routineTargetSession, Message: "A routine notice", IdempotencyKey: "routine-route:aside",
		ControllerDelivery: contracts.ControllerDeliveryRoutine, GuardAutomaticDelivery: guard,
	}
}

func routinePublishInput() RolePublishInput {
	return RolePublishInput{
		Role: routineRole, Post: testPublishedPost, Message: "A routine notice for the role", IdempotencyKey: "routine-route-role:aside",
		ControllerDelivery: contracts.ControllerDeliveryRoutine,
	}
}

func requireRoutineUnavailable(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, ErrControllerDeliveryUnavailable) || !errors.Is(err, ErrUnreachable) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("%s = %v, want ErrControllerDeliveryUnavailable that is also ErrUnreachable and ErrUnavailable", what, err)
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrNoRoleHolder) {
		t.Fatalf("%s = %v, want no no-session or no-holder verdict", what, err)
	}
}

func TestARoutineSendNeverReachesAListenerWithoutTheRoutineRoute(t *testing.T) {
	for _, guard := range []bool{true, false} {
		t.Run("guard_automatic_delivery="+strconv.FormatBool(guard), func(t *testing.T) {
			listener, posted := earlierReleaseListener(t)
			_, err := New(listener.URL, sendIdentity(t)).Send(t.Context(), routineSendInput(guard))
			paths, _ := posted.seen()
			if slices.Contains(paths, sendRoute) {
				t.Fatalf("the routine send reached %s on a listener without the routine route (paths %q, err %v)", sendRoute, paths, err)
			}
			requireRoutineUnavailable(t, "a routine send to a listener without the routine route", err)
			if !slices.Equal(paths, []string{routineSendPath}) {
				t.Fatalf("the routine send used %q, want one POST to %s", paths, routineSendPath)
			}
		})
	}
}

func TestARoutineRolePublishNeverReachesAListenerWithoutTheRoutineForm(t *testing.T) {
	listener, posted := earlierReleaseListener(t)
	_, err := New(listener.URL, sendIdentity(t)).PublishToRole(t.Context(), routinePublishInput())
	paths, _ := posted.seen()
	if slices.Contains(paths, publishRoute) {
		t.Fatalf("the routine role publish reached %s on a listener without the routine form (paths %q, err %v)", publishRoute, paths, err)
	}
	requireRoutineUnavailable(t, "a routine role publish to a listener without the routine form", err)
	if !slices.Equal(paths, []string{routinePublishPath}) {
		t.Fatalf("the routine role publish used %q, want one POST to %s", paths, routinePublishPath)
	}
}

func TestANoHolderAnswerOnTheRoutinePublishFormIsStillNoHolder(t *testing.T) {
	posted := &postedRoutes{}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posted.add(t, r)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != routinePublishPath {
			_, _ = w.Write([]byte(`{"event_id":"publish-off-the-routine-form","holder":"ses_routine_holder"}`))
			return
		}
		w.Header().Set(routineHeader, "1")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no live session holds role ` + routineRole + `"}`))
	}))
	t.Cleanup(listener.Close)
	_, err := New(listener.URL, sendIdentity(t)).PublishToRole(t.Context(), routinePublishInput())
	paths, bodies := posted.seen()
	if !slices.Equal(paths, []string{routinePublishPath}) {
		t.Fatalf("the routine role publish used %q (err %v), want one POST to %s", paths, err, routinePublishPath)
	}
	if !errors.Is(err, ErrNoRoleHolder) || errors.Is(err, ErrControllerDeliveryUnavailable) || errors.Is(err, ErrUnavailable) {
		t.Fatalf("a no-holder 404 with the routine header = %v, want ErrNoRoleHolder and neither ErrControllerDeliveryUnavailable nor ErrUnavailable", err)
	}
	if bodies[0]["controller_delivery"] != contracts.ControllerDeliveryRoutine || bodies[0]["topic"] != "notifications.role."+routineRole {
		t.Fatalf("the routine role publish body = %v, want class routine on the role's topic", bodies[0])
	}
}

func TestDeliberateAndSearchRoutesAreUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
		call func(*Client) error
	}{
		{name: "a deliberate send", path: sendRoute, call: func(client *Client) error {
			_, err := client.Send(t.Context(), SendInput{
				TargetSession: routineTargetSession, Message: "A person's message", IdempotencyKey: "deliberate-route:steer",
				ControllerDelivery: contracts.ControllerDeliveryDeliberate,
			})
			return err
		}},
		{name: "a deliberate role publish", path: publishRoute, call: func(client *Client) error {
			_, err := client.PublishToRole(t.Context(), RolePublishInput{
				Role: routineRole, Post: testPublishedPost, Message: "A person's message for the role", IdempotencyKey: "deliberate-route-role:steer",
				ControllerDelivery: contracts.ControllerDeliveryDeliberate,
			})
			return err
		}},
		{name: "a Search send", path: searchSendRoute, call: func(client *Client) error {
			_, err := client.Send(t.Context(), SendInput{
				TargetSession: routineTargetSession, Message: "An automated Search offer", IdempotencyKey: "search-route:aside",
				ControllerDelivery: contracts.ControllerDeliverySearch, GuardAutomaticDelivery: true,
			})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posted := &postedRoutes{}
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posted.add(t, r)
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == searchSendRoute {
					w.Header().Set(searchSendCapabilityHeader, "1")
				}
				_, _ = w.Write([]byte(`{"event_id":"e-1","recipient":"` + routineTargetSession + `","holder":"` + routineTargetSession + `"}`))
			}))
			t.Cleanup(listener.Close)
			if err := tc.call(New(listener.URL, sendIdentity(t))); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if paths, _ := posted.seen(); !slices.Equal(paths, []string{tc.path}) {
				t.Fatalf("%s used %q, want one POST to %s", tc.name, paths, tc.path)
			}
		})
	}
}

func routineAndControlCalls(t *testing.T) []struct {
	name    string
	routine bool
	call    func(*Client) error
} {
	t.Helper()
	return []struct {
		name    string
		routine bool
		call    func(*Client) error
	}{
		{name: "a routine send", routine: true, call: func(client *Client) error {
			_, err := client.Send(t.Context(), routineSendInput(true))
			return err
		}},
		{name: "a routine role publish", routine: true, call: func(client *Client) error {
			_, err := client.PublishToRole(t.Context(), routinePublishInput())
			return err
		}},
		{name: "a deliberate send", call: func(client *Client) error {
			_, err := client.Send(t.Context(), SendInput{
				TargetSession: routineTargetSession, Message: "A person's message", IdempotencyKey: "deliberate-control:steer",
				ControllerDelivery: contracts.ControllerDeliveryDeliberate,
			})
			return err
		}},
		{name: "a deliberate role publish", call: func(client *Client) error {
			_, err := client.PublishToRole(t.Context(), RolePublishInput{
				Role: routineRole, Post: testPublishedPost, Message: "A person's message for the role", IdempotencyKey: "deliberate-control-role:steer",
				ControllerDelivery: contracts.ControllerDeliveryDeliberate,
			})
			return err
		}},
		{name: "a Search send", call: func(client *Client) error {
			_, err := client.Send(t.Context(), SendInput{
				TargetSession: routineTargetSession, Message: "An automated Search offer", IdempotencyKey: "search-control:aside",
				ControllerDelivery: contracts.ControllerDeliverySearch, GuardAutomaticDelivery: true,
			})
			return err
		}},
	}
}

func requireTransportVerdict(t *testing.T, what string, routine bool, err error) {
	t.Helper()
	if routine {
		requireRoutineUnavailable(t, what, err)
		return
	}
	if !errors.Is(err, ErrUnreachable) || !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrControllerDeliveryUnavailable) {
		t.Fatalf("%s = %v, want today's ErrUnreachable and ErrUnavailable without ErrControllerDeliveryUnavailable", what, err)
	}
}

func TestARoutineDeliveryToAnAddressThatRefusesConnectionsIsControllerDeliveryUnavailable(t *testing.T) {
	closed := "http://" + testport.Refused(t)
	for _, tc := range routineAndControlCalls(t) {
		t.Run(tc.name, func(t *testing.T) {
			requireTransportVerdict(t, tc.name+" to an address that refuses connections", tc.routine, tc.call(New(closed, sendIdentity(t))))
		})
	}
}

func TestARoutineDeliveryWhoseDialTimesOutIsControllerDeliveryUnavailable(t *testing.T) {
	for _, dial := range []struct {
		name    string
		options []Option
		dial    func(ctx context.Context, network, address string) (net.Conn, error)
	}{
		{name: "the dial answers an i/o timeout", dial: func(_ context.Context, network, _ string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: network, Err: os.ErrDeadlineExceeded}
		}},
		{name: "the dial outlasts the call window", options: []Option{WithTimeout(200 * time.Millisecond)}, dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			<-ctx.Done()
			return nil, &net.OpError{Op: "dial", Net: network, Err: ctx.Err()}
		}},
	} {
		t.Run(dial.name, func(t *testing.T) {
			for _, tc := range routineAndControlCalls(t) {
				t.Run(tc.name, func(t *testing.T) {
					client := &http.Client{Transport: &http.Transport{DialContext: dial.dial}}
					options := append([]Option{withHTTPClient(client), sendIdentity(t)}, dial.options...)
					requireTransportVerdict(t, tc.name+" whose dial timed out", tc.routine, tc.call(New("http://listener.dedicated.invalid:8080", options...)))
				})
			}
		})
	}
}

func TestAGatewayAnswerWithoutTheRoutineHeaderLeavesARoutineDeliveryUnavailable(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			for _, headed := range []bool{false, true} {
				t.Run("routine header "+strconv.FormatBool(headed), func(t *testing.T) {
					for _, tc := range routineAndControlCalls(t) {
						t.Run(tc.name, func(t *testing.T) {
							posted := &postedRoutes{}
							listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
								posted.add(t, r)
								if headed {
									w.Header().Set(routineHeader, "1")
									w.Header().Set(searchSendCapabilityHeader, "1")
									w.Header().Set("Retry-After", "1")
								}
								w.Header().Set("Content-Type", "application/json")
								w.WriteHeader(status)
								_, _ = w.Write([]byte(`{"error":"no healthy upstream"}`))
							}))
							t.Cleanup(listener.Close)
							err := tc.call(New(listener.URL, sendIdentity(t)))
							if !errors.Is(err, ErrUnreachable) || !errors.Is(err, ErrUnavailable) {
								t.Fatalf("%s answered %d = %v, want ErrUnreachable and ErrUnavailable", tc.name, status, err)
							}
							want := tc.routine && !headed
							if got := errors.Is(err, ErrControllerDeliveryUnavailable); got != want {
								t.Fatalf("%s answered %d with the routine header %t: ErrControllerDeliveryUnavailable is %t (%v), want %t", tc.name, status, headed, got, err, want)
							}
							if paths, _ := posted.seen(); len(paths) != 1 {
								t.Fatalf("%s made %d POSTs (%q), want one", tc.name, len(paths), paths)
							}
						})
					}
				})
			}
		})
	}
}

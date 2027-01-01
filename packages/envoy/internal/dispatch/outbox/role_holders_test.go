package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/roleservicetest"
)

type toldLeases struct {
	mu   sync.Mutex
	body []byte
	err  error
}

func (l *toldLeases) tell(body []byte, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.body, l.err = body, err
}

func (l *toldLeases) Read(_ context.Context, authority string, _ []byte) (envoybus.RoleServiceAnswer, error) {
	if err := roleservicetest.CallRefusal(dispatchMachine, authority); err != nil {
		return envoybus.RoleServiceAnswer{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return envoybus.RoleServiceAnswer{Body: l.body}, l.err
}

func (l *toldLeases) Holders(context.Context, string, []byte) (envoybus.RoleServiceAnswer, error) {
	return envoybus.RoleServiceAnswer{}, errors.New("the outbox reads every holder")
}

func leaseReadExample(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile("../../../../contracts/fixtures/envoy-native/role-lease-read.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors struct {
		Reads []struct{ Name, Read string }
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	for _, vector := range vectors.Reads {
		if vector.Name == name {
			return []byte(vector.Read)
		}
	}
	t.Fatalf("the contract has no example %q", name)
	return nil
}

func TestEachReadAnswerIsReadAsItIsMeant(t *testing.T) {
	t.Parallel()
	leases := &toldLeases{}
	var deps Deps
	rig := newServedRig(t, true, func(changed *Deps) {
		changed.RoleClaims = leaseClaims{leaseReader(t, leases)}
		deps = *changed
	})
	rig.told.tell(rolesend.Answer{Outcome: rolesend.Stored})
	goesOut := func(t *testing.T, event model.Event) {
		t.Helper()
		rig.pass(t)
		if asked := rig.asked(fmt.Sprint(event.ID)); len(asked) != 1 || publishedAt(t, rig.database, event.ID) == nil {
			t.Errorf("the role service got %+v, want the event's copy once and the event settled", asked)
		}
	}
	for _, row := range []struct {
		name, example string
		err           error
		registered    string
		seen          time.Duration
		state, holder string
		waits         bool
	}{
		{name: "a live holder", example: "a lease a live holder's client instance holds", registered: "ses_a", state: "routed", holder: "ses_a"},
		{name: "a silent holder", example: "a lease an unresponsive holder holds whose connections sent no instance id", registered: "ses_b", seen: sessiontiming.LiveWindow + time.Minute, state: "will_keep", holder: "ses_b"},
		{name: "a holder that is gone", example: "a lease a gone holder with no presence still holds", registered: "ses_a", seen: roleresolution.GoneHorizon + time.Minute, state: "will_keep"},
		{name: "a lease without a holder", example: "a released lease has no holder and the epoch of its last holder", state: "will_keep"},
		{name: "no lease", example: "a role that nobody has claimed, ever or since its leases were lost, or whose holder's session the caller may not see in a project it sees", state: "will_keep"},
		{name: "unavailable", example: "an unavailable read, to ask again after a second", state: "unknown", waits: true},
		{name: "not_allowed", example: "a role in a project the caller's token does not see", state: "unknown", waits: true},
		{name: "an unknown result", example: "an unknown result", state: "unknown", waits: true},
		{name: "no answer", err: context.DeadlineExceeded, state: "unknown", waits: true},
		{name: "nobody listening", err: envoybus.ErrNobodyListens, state: "unknown", waits: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var body []byte
			if row.err == nil {
				body = leaseReadExample(t, row.example)
			}
			leases.tell(body, row.err)
			if row.registered != "" {
				rig.registeredAt(t, row.registered, row.seen)
			}
			event := rig.event(t)
			written, err := SelectWriteDestinations(t.Context(), t.Context, deps, []int64{event.ID})
			if (err != nil) != row.waits || len(written) != 1 {
				t.Fatalf("the write names %+v (%v), want its one event, and an error: %t", written, err, row.waits)
			}
			want := model.WriteRecipient{Kind: model.RecipientKindRole, ID: rig.route, State: row.state}
			if row.holder != "" {
				want.SessionID = &row.holder
			}
			if got := written[0].Items; !reflect.DeepEqual(got, []model.WriteRecipient{want}) {
				t.Errorf("the write names the recipients %+v, want %+v", got, want)
			}
			if !row.waits {
				goesOut(t, event)
				return
			}
			rig.pass(t)
			if asked := rig.asked(fmt.Sprint(event.ID)); len(asked) != 0 || publishedAt(t, rig.database, event.ID) != nil {
				t.Fatalf("the role service got %+v and the event is settled: %t, want it to wait", asked, publishedAt(t, rig.database, event.ID) != nil)
			}
			leases.tell(leaseReadExample(t, "a lease a live holder's client instance holds"), nil)
			goesOut(t, event)
		})
	}
}

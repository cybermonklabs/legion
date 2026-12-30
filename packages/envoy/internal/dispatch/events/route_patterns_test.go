package events

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type routeReading struct{ kind, addressee string }

func TestTheRoutePatternsReadARouteAsParseRouteDoes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	routes := []string{
		"session:abc", "session:A-Z_az09", "session:-", "role:reviewer", "role:a-1", "role:-",
		"", "garbage", "session:", "role:", "session", "role", "session::abc", "role:role:x",
		"Session:abc", "ROLE:reviewer", "role:Reviewer", "role:a_b", "role:a.b", "session:a.b",
		"session:a b", "session:a/b", "session:%", "role:.*", "session:abc\tdef",
		"session:abc\n", "role:abc\n", "\nrole:abc", "session:abc ", " session:abc",
		"session:é", "role:é", "role:\u017fx", "session:\u212a", "role:ab\u0301",
		"role:legion-tt-tt-1-reviewer", "role:TT.legion-tt-tt-1-reviewer", "role:_.reviewer",
	}
	for _, route := range routes {
		var want []routeReading
		if parsed, err := model.ParseRoute(route); err == nil {
			want = []routeReading{{parsed.Kind, parsed.ID}}
			if parsed.Kind == model.RecipientKindRole {
				if claim, err := contracts.RoleClaimOf(parsed.ID); err != nil || claim.Key != parsed.ID {
					t.Errorf("the role of the route %q has the claim's key %q (%v), want its own name", route, claim.Key, err)
				}
			}
		}
		var args []any
		bind := func(value any) string {
			args = append(args, value)
			return "$" + strconv.Itoa(len(args))
		}
		arms, err := recipients.Arms(recipients.Event{
			Type: "ask.answered", Notify: true, Payload: recipients.Payload{NamedTargets: []string{route}},
		}, StaticRecipientsRules, bind)
		if err != nil {
			t.Fatalf("the arms of an answer naming %q: %v", route, err)
		}
		routeOf := map[int]string{}
		var admitted, branches []string
		for _, arm := range arms {
			routeOf[arm.Order] = arm.Route
			admitted = append(admitted, arm.Route)
			branches = append(branches, "select "+strconv.Itoa(arm.Order)+", chosen.kind, chosen.addressee from ("+arm.Select+") as chosen")
		}
		if !slices.Equal(admitted, []string{"1", "6"}) {
			t.Fatalf("an answer to an ask admits arms %v, want the route arm and the answer-party arm, [1 6]", admitted)
		}
		rows, err := database.Pool.Query(t.Context(), `
			with owner as (select `+bind(route)+`::text as route, ''::text as claimant)
			`+strings.Join(branches, "\nunion all\n"), args...)
		if err != nil {
			t.Fatalf("read the route %q through the arms: %v", route, err)
		}
		got := map[string][]routeReading{}
		var order int
		var reading routeReading
		if _, err := pgx.ForEachRow(rows, []any{&order, &reading.kind, &reading.addressee}, func() error {
			got[routeOf[order]] = append(got[routeOf[order]], reading)
			return nil
		}); err != nil {
			t.Fatalf("read the route %q through the arms: %v", route, err)
		}
		for _, arm := range admitted {
			if !slices.Equal(got[arm], want) {
				t.Errorf("arm %s reads the route %q as %v, where model.ParseRoute reads it as %v", arm, route, got[arm], want)
			}
		}
	}
}

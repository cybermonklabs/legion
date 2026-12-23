package events

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// routeReading is one addressee a route reads as: a session's id or a role's name, by its kind.
type routeReading struct{ kind, addressee string }

// TestTheRoutePatternsReadARouteAsParseRouteDoes holds the two readers of an issue's route, and of
// an answer's named party, together: model.ParseRoute, which the outbox's lookup path reads them
// with, and the write's arms, which read them in Postgres with substring(route from <pattern>)
// over the patterns recipients.Rules carries. For each route of the table, good and bad, the route
// arm over an issue routed to it and the answer-party arm over an answer naming it each read the
// one addressee ParseRoute reads, and nothing where ParseRoute refuses the route.
func TestTheRoutePatternsReadARouteAsParseRouteDoes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	rules := recipients.Rules{RoleRoutePattern: model.RoleRoutePattern, SessionRoutePattern: model.SessionRoutePattern}
	routes := []string{
		"session:abc", "session:A-Z_az09", "session:-", "role:reviewer", "role:a-1", "role:-",
		"", "garbage", "session:", "role:", "session", "role", "session::abc", "role:role:x",
		"Session:abc", "ROLE:reviewer", "role:Reviewer", "role:a_b", "role:a.b", "session:a.b",
		"session:a b", "session:a/b", "session:%", "role:.*", "session:abc\tdef",
		"session:abc\n", "role:abc\n", "\nrole:abc", "session:abc ", " session:abc",
		"session:é", "role:é", "role:\u017fx", "session:\u212a", "role:ab\u0301",
	}
	for _, route := range routes {
		var want []routeReading
		if parsed, err := model.ParseRoute(route); err == nil {
			want = []routeReading{{parsed.Kind, parsed.ID}}
		}
		var args []any
		bind := func(value any) string {
			args = append(args, value)
			return "$" + strconv.Itoa(len(args))
		}
		arms := recipients.Arms(recipients.Event{
			Type: "ask.answered", Notify: true, Payload: recipients.Payload{NamedTargets: []string{route}},
		}, rules, bind)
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

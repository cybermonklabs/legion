package onesource_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestTheSecondHalfFindsTheItemsOfTheFirstAndItsRecordNamesNobody(t *testing.T) {
	t.Parallel()
	conn, ctx := connected(t), context.Background()
	const reads, asks, gone = "reads@example.invalid", "asks@example.invalid", "gone@example.invalid"
	mustExec(t, conn, `insert into people (email, name) values ('`+reads+`', 'one'), ('`+asks+`', 'two')`)
	list := func(lists []onesource.List, name onesource.Word) onesource.List {
		return lists[slices.IndexFunc(lists, func(l onesource.List) bool { return l.Name == name })]
	}
	at := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	chosen := &onesource.Chosen{
		Reader: reads, Times: onesource.Times{Newest: at, Since: at.Add(-time.Hour)}, Sessions: []string{"a session"},
		Stock: onesource.Stock{Follower: onesource.Follower{Session: "follows many", Facts: 5}},
		Asked: []onesource.Asked{
			{List: list(onesource.Lists(reads), "the Inbox"), Target: onesource.Target{Place: "#1", Who: asks, Largest: true}},
			{List: list(onesource.Lists(reads), "the questions of an issue"), Target: onesource.Target{Place: "#7", ID: "ONE-7"}},
		},
		Others: []onesource.Asked{{List: list(onesource.Others(reads), "an issue"), Target: onesource.Target{Place: "#1", ID: "ONE-1", Largest: true}}},
	}
	picks, err := onesource.PicksOf(chosen)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(picks)
	if err != nil {
		t.Fatal(err)
	}
	for _, login := range []string{reads, asks} {
		if strings.Contains(string(raw), login) {
			t.Error("the record holds a login")
		}
	}
	read := func(conn *pgx.Conn) (*onesource.Chosen, error) {
		var stored onesource.Picks
		if err := json.Unmarshal(raw, &stored); err != nil {
			t.Fatal(err)
		}
		return onesource.ChosenBy(ctx, &stored, conn)
	}
	found, err := read(conn)
	if err != nil {
		t.Fatal(err)
	}
	calls := func(c *onesource.Chosen) (out []onesource.Call) {
		for _, one := range slices.Concat(c.Asked, c.Others) {
			out = append(out, one.List.Request(one.Target, c.Times))
		}
		return out
	}
	if !slices.Equal(found.Sessions, chosen.Sessions) {
		t.Errorf("the second half counts the answers of %q; want %q", found.Sessions, chosen.Sessions)
	}
	if found.Stock.Follower != chosen.Stock.Follower {
		t.Errorf("the second half lets %+v follow; want %+v", found.Stock.Follower, chosen.Stock.Follower)
	}
	if found.Reader != reads || len(found.Asked) != 2 || len(found.Others) != 1 || !found.Asked[0].Target.Largest || !reflect.DeepEqual(calls(found), calls(chosen)) {
		t.Errorf("the second half asks %+v; want %+v", calls(found), calls(chosen))
	}
	mustExec(t, conn, `update people set email = '`+gone+`' where email = '`+asks+`'`)
	if _, err := read(conn); err == nil {
		t.Error("an item whose person is not on the clone was left out without a word")
	}
}

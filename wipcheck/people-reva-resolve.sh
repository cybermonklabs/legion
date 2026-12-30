#!/usr/bin/env bash
# people-reva-resolve.sh [BASE]: how long a look asks 10,000 connections about 200 rows, in this tree and, where BASE is named, in that commit
set -uo pipefail
probe() {
  cat > packages/envoy/internal/login/people/zz_probe_test.go <<'G'
package people_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func TestProbeAskingManyConnections(t *testing.T) {
	const connections, projectsMany, rowsMany = 10000, 500, 200
	a := applyFixture(t, false)
	person := func(i int) string { return fmt.Sprintf("person-%05d@example.com", i) }
	key := func(i int) string { return fmt.Sprintf("P%03d", i) }
	projects := make([]accesswire.Project, projectsMany)
	for i := range projects {
		var named []string
		for j := range 5 {
			named = append(named, person(5000+(i*5+j)%5000))
		}
		projects[i] = accesswire.Project{Key: key(i), State: accesswire.Private, Named: named}
	}
	var held, limited []string
	for i := range 150 {
		held, limited = append(held, person(i)), append(limited, person(150+i))
	}
	body, err := accesswire.Encode(accesswire.List{Projects: projects, OnHold: held, Limited: limited})
	if err != nil {
		t.Fatal(err)
	}
	apply(t, a, 10, body)
	labelsOf := func(form string, i int) []string {
		id := func(kind string) string { return cutLabel(kind, fmt.Sprintf("%s-%d", kind, i)) }
		labels := []string{id("token"), id("credential"), id("signin"), id("registration"), id("binding"), id("path")}
		list := cutLabel("list", fmt.Sprintf("list-%d", i))
		if form == "no known list" {
			list = cutLabel("list", fmt.Sprintf("older-%d", i))
		}
		if form == "machines" {
			return append(labels, list, id("service"), id("pod"), cutLabel("hold", person(i)))
		}
		return append(labels, list, cutLabel("person", person(i)), cutLabel("member", "full"), id("pod"))
	}
	for _, form := range []string{"people", "machines", "no known list"} {
		read := func(context.Context, pgx.Tx) (people.Authorities, error) {
			all := make([]people.Authority, connections)
			for i := range all {
				subject := rights.Subject{Person: person(i), Scope: rights.ScopePerson, Granted: []string{key(i % projectsMany), key((i + 1) % projectsMany)}}
				if form == "machines" {
					subject.Person, subject.Service = "", fmt.Sprintf("example-fleet-%d", i)
				}
				all[i] = people.Authority{Session: fmt.Sprintf("s%d", i), ID: fmt.Sprintf("list-%d", i), Subject: subject}
			}
			return people.Authorities{Held: all}, nil
		}
		users, labels := make([]string, connections), make([][]string, connections)
		for i := range connections {
			users[i], labels[i] = fmt.Sprintf("session/s%d", i), labelsOf(form, i)
		}
		for _, kind := range []string{people.KindProject, people.KindHold} {
			rows := make([]ends.Row, rowsMany)
			for i := range rows {
				rows[i] = ends.Row{Number: int64(i + 1), Kind: kind, Record: key(i)}
				if kind == people.KindHold {
					rows[i].Record = person(i)
				}
			}
			for round := range 2 {
				began := time.Now()
				resolved, err := a.store.Resolve(t.Context(), rows, &people.Access{Keys: a.keys}, read, cutLabel, isPersonCutLabel)
				if err != nil {
					t.Fatal(err)
				}
				took, found := time.Since(began), 0
				asked := time.Now()
				for i := range connections {
					for _, row := range resolved.Rows {
						if row.Holds(users[i], labels[i]) {
							found++
						}
					}
				}
				t.Logf("PROBE %s, %s rows, round %d: Resolve %s, asking %s, %d matches", form, kind, round, took.Round(time.Millisecond), time.Since(asked).Round(time.Millisecond), found)
			}
		}
	}
	_ = slices.Sorted[string]
}
G
  go -C packages/envoy test -tags testhooks -count=1 -v -run TestProbeAskingManyConnections ./internal/login/people/ 2>&1 | grep -E 'PROBE|^ok|FAIL|panic|go:[0-9]+' | cut -c1-300
  echo "PROBE_EXIT ${PIPESTATUS[0]}"
  rm packages/envoy/internal/login/people/zz_probe_test.go
}
echo "PROBE_TREE $(git rev-parse HEAD)"; nproc; probe
if [ -n "${1:-}" ]; then
  git cat-file -e "$1^{commit}" 2>/dev/null || git fetch -q --depth=1 origin "$1"
  other=$(mktemp -d)/base; git worktree add -q --detach "$other" "$1" && cd "$other" && echo "PROBE_BASE $(git rev-parse HEAD)" && probe
fi

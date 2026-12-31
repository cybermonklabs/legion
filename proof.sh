#!/usr/bin/env bash
set -u; cd packages/envoy
cat > natsgrant/zz_reach_test.go <<'G'
package natsgrant_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestZZReach(t *testing.T) {
	const wake = "private.PUB.notifications.legion.wake"
	show := func(name string, g natsgrant.Permissions) {
		var allow, deny []string
		for _, e := range g.Publish {
			if natsgrant.SubjectsOverlap(e, wake) {
				allow = append(allow, e)
			}
		}
		for _, e := range g.PublishDeny {
			if natsgrant.SubjectsOverlap(e, wake) {
				deny = append(deny, e)
			}
		}
		if len(allow)+len(deny) > 0 {
			fmt.Printf("REACH %-44s allow=%q deny=%q\n", name, allow, deny)
		}
	}
	n := 0
	for _, b := range natsgrant.Builders() {
		n++
		show(b.Name, b.Grant)
	}
	fmt.Printf("REACH builders=%d subject=%s stored-family=%s\n", n, wake, bus.PrivateLegionWakeSubjects())
}
G
go vet ./natsgrant 2>&1 | head -5
go test -vet=off -count=1 ./natsgrant -run '^TestZZReach$' -v 2>&1 | grep -E 'REACH|undefined|zz_reach|FAIL|ok' | cut -c1-260

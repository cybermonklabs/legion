package storetest

import (
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/roleservice"
)

// TestGroups runs the cases of the records that say who serves the roles. open gives them with a function
// that writes both, and gives each its number. To make them whole changes nothing that they say, and makes no record.
func TestGroups(t *testing.T, open func(t *testing.T) (records roleservice.GroupRecords, serve func(roleservice.Groups))) {
	lost, restored := time.UnixMilli(1_798_387_200_123).UTC(), time.UnixMilli(1_798_387_260_456).UTC()
	named := map[string]bool{"ACME.reviewer": true, "legion-acme-acme-12-architect": true}
	for name, want := range map[string]roleservice.Groups{
		"the listener serves both": {
			Small: roleservice.Group{Side: roleservice.SideListener}, Rest: roleservice.Group{Side: roleservice.SideListener}, InSmall: named,
		},
		"the service serves the small group": {
			Small: roleservice.Group{Side: roleservice.SideService}, Rest: roleservice.Group{Side: roleservice.SideListener}, InSmall: named,
		},
		"the small group names no role": {
			Small: roleservice.Group{Side: roleservice.SideListener}, Rest: roleservice.Group{Side: roleservice.SideService},
		},
		"a group moves to the service": {
			Small: roleservice.Group{Side: roleservice.SideMoving, From: roleservice.SideListener, StartedAt: lost}, Rest: roleservice.Group{Side: roleservice.SideListener}, InSmall: named,
		},
		"a group moves away from the service": {
			Small: roleservice.Group{Side: roleservice.SideMoving, From: roleservice.SideService, StartedAt: lost}, Rest: roleservice.Group{Side: roleservice.SideListener}, InSmall: named,
		},
		"each group has its own goal": {
			Small: roleservice.Group{Side: roleservice.SideService, Goal: roleservice.SideListener, StartedAt: lost},
			Rest:  roleservice.Group{Side: roleservice.SideService, Goal: roleservice.SideService, StartedAt: restored}, InSmall: named,
		},
		"each group has its own times": {
			Small:   roleservice.Group{Side: roleservice.SideService, StartedAt: restored, LeasesLostAt: lost},
			Rest:    roleservice.Group{Side: roleservice.SideService, LeasesLostAt: restored, RestoredAt: lost},
			InSmall: named,
		},
		"no group has a record": {},
	} {
		t.Run(name, func(t *testing.T) {
			records, serve := open(t)
			serve(want)
			for _, when := range []string{"as they were written", "once they were made whole"} {
				before := time.Now()
				got, err := records.Read(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				got.Small.Number, got.Rest.Number = 0, 0
				if got.Small != want.Small || got.Rest != want.Rest || !maps.Equal(got.InSmall, want.InSmall) {
					t.Errorf("%s the records are read as %+v, want %+v", when, got, want)
				}
				if got.StoreTime.Before(before) || got.StoreTime.After(time.Now()) {
					t.Errorf("the store's clock says %s in an answer to a question of %s", got.StoreTime, before)
				}
				if err := records.MakeWhole(t.Context()); err != nil {
					t.Errorf("make the records whole: %v", err)
				}
			}
		})
	}
}

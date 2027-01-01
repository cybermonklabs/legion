package reviewed

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheFamiliesAtNativeFollowItsStoresAndPlaces(t *testing.T) {
	t.Parallel()
	kept := 0
	for _, family := range FamiliesAt(NativeStep) {
		account := ""
		for _, a := range Native().Accounts {
			for _, store := range a.Stores {
				if slices.ContainsFunc(store.Subjects, func(subject string) bool { return natsgrant.SubjectsOverlap(subject, family.Pattern) }) {
					account = a.Name
				}
			}
		}
		if got := family.CaptureAccount[NativeStep]; got != account {
			t.Errorf("%s is kept in %q at native, and its store stands in %q", family.Pattern, got, account)
		}
		if account == "" {
			continue
		}
		kept++
		var writers []string
		for _, placement := range Placements(NativeStep) {
			if slices.Contains(family.Writers, placement.Kind) ||
				(slices.Contains(family.Writers, IdentityHeldOperator) && placement.Kind == natsgrant.KindOperator && placement.Account == account) {
				writers = append(writers, placement.Account)
			}
		}
		slices.Sort(writers)
		if got := family.WriterAccounts[NativeStep]; !slices.Equal(got, slices.Compact(writers)) {
			t.Errorf("%s is written from %q at native, and its writers stand in %q", family.Pattern, got, writers)
		}
	}
	if kept == 0 {
		t.Error("no family is kept at native")
	}
	for _, row := range nativeFamilyRows(t) {
		if _, ok := familyOf(FamiliesAt(NativeStep), row.Pattern); !ok {
			t.Errorf("native.json names the family %s, which no file gives its writers", row.Pattern)
		}
	}
}

func TestTheNumberedBarriersOfRoleMailHaveTheirRowAtNativeAlone(t *testing.T) {
	t.Parallel()
	const all, role, barrier = "notifications.envoy.mailbox.>", "notifications.envoy.mailbox.role.>", "notifications.envoy.mailbox.role.*.hold.barrier"
	for _, pattern := range []string{all, role} {
		if err := rowExcludesBarrier(FamiliesAt(NativeStep), pattern, barrier); err != nil {
			t.Error(err)
		}
	}
	for _, step := range steps {
		if !reflect.DeepEqual(FamiliesAt(step), Families()) {
			t.Errorf("the rows at %s are not those of every step", step)
		}
	}
}

func nativeFamilyRows(t *testing.T) []nativeFamilyRow {
	t.Helper()
	raw, err := files.ReadFile("native.json")
	if err != nil {
		t.Fatal(err)
	}
	var file nativeFile
	if err := decodeStrict(raw, &file); err != nil {
		t.Fatal(err)
	}
	return file.Families
}

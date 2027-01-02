package reviewed

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/natscred"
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
			isStores := placement.Kind == natsgrant.KindOperator && placement.User != natscred.ServiceUser
			if writes(placement.Kind, family) && !isStores ||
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
}

func writes(kind string, family Family) bool {
	if kind == natsgrant.KindDispatch {
		return slices.Contains(family.Writers, IdentityDispatchListener) || slices.Contains(family.Writers, IdentityDispatchOutbox)
	}
	return slices.Contains(family.Writers, kind)
}

func TestEachFamilyHasItsRowAtNative(t *testing.T) {
	t.Parallel()
	const unknown = "notifications.envoy.zz.>"
	first := Families()[0].Pattern
	for _, row := range []struct {
		name, pattern string
		edit          func(*nativeFile)
	}{
		{"a-family-without-a-row", first, func(f *nativeFile) {
			f.Families = slices.DeleteFunc(f.Families, func(r nativeFamilyRow) bool { return r.Pattern == first })
		}},
		{"a-row-of-no-family", unknown, func(f *nativeFile) { f.Families = append(f.Families, nativeFamilyRow{Pattern: unknown}) }},
		{"exceptions-of-no-family", unknown, func(f *nativeFile) {
			f.ExceptionsHereAlone = append(f.ExceptionsHereAlone, nativeExceptionsRow{Pattern: unknown})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			file := readNativeFile(t)
			var accounts []string
			for _, account := range file.Accounts {
				accounts = append(accounts, account.Name)
			}
			if err := addNativeFamilies(file, accounts, &reviewedData{families: Families()}); err != nil {
				t.Fatal(err)
			}
			row.edit(&file)
			if err := addNativeFamilies(file, accounts, &reviewedData{families: Families()}); err == nil || !strings.Contains(err.Error(), row.pattern) {
				t.Errorf("the file was read with %v, want a refusal that names %s", err, row.pattern)
			}
		})
	}
}

func TestTheNumberedBarriersOfRoleMailHaveTheirRowsAtNative(t *testing.T) {
	t.Parallel()
	const all, role = "notifications.envoy.mailbox.>", "notifications.envoy.mailbox.role.>"
	for _, n := range []string{"0", "1", "2", "3"} {
		for _, pattern := range []string{all, role} {
			if err := rowExcludesBarrier(FamiliesAt(NativeStep), pattern, role[:len(role)-1]+n+".hold.barrier"); err != nil {
				t.Error(err)
			}
		}
	}
	for _, step := range steps {
		if !reflect.DeepEqual(FamiliesAt(step), Families()) {
			t.Errorf("the rows at %s are not those of every step", step)
		}
	}
}

func readNativeFile(t *testing.T) nativeFile {
	t.Helper()
	raw, err := files.ReadFile("native.json")
	if err != nil {
		t.Fatal(err)
	}
	var file nativeFile
	if err := decodeStrict(raw, &file); err != nil {
		t.Fatal(err)
	}
	return file
}

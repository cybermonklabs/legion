package advisorystore

import (
	"reflect"
	"testing"
)

// TakeOf builds the take that the registry built for its row before it was exported, and refuses a
// mode or a scope the row does not list, inputs that are not one for each input part of the key
// form, a key form that folds its input in Postgres, and a statement that binds anything but the
// key inputs.
func TestATakeOfARowIsTheRowsTakeAndRefusesWhatTheRowDoesNotList(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ got, want Take }{
		"two inputs":   {TakeOf(&StoretestTemplateHold, Shared, Session, "class", "name"), take(&StoretestTemplateHold, Shared, Session, "class:name", "class", "name")},
		"a number":     {TakeOf(&StoretestRun, Tried, Session, "-42"), take(&StoretestRun, Tried, Session, "-42", int64(-42))},
		"a literal":    {TakeOf(&StoretestTemplateBuild, Exclusive, Session, "class"), take(&StoretestTemplateBuild, Exclusive, Session, "class", "class")},
		"transactions": {TakeOf(&SpecTerms, Exclusive, Transaction, "ACME-1"), take(&SpecTerms, Exclusive, Transaction, "ACME-1", "ACME-1")},
	} {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("%s: TakeOf gave %+v, want %+v", name, c.got, c.want)
		}
	}
	for name, build := range map[string]func() Take{
		"a mode the row does not list":                func() Take { return TakeOf(&StoretestRun, Exclusive, Session, "1") },
		"a scope the row does not list":               func() Take { return TakeOf(&StoretestRun, Tried, Transaction, "1") },
		"fewer inputs than input parts":               func() Take { return TakeOf(&StoretestTemplateHold, Shared, Session, "class") },
		"more inputs than input parts":                func() Take { return TakeOf(&SpecTerms, Exclusive, Transaction, "ACME-1", "ACME-2") },
		"a number input that is no number":            func() Take { return TakeOf(&StoretestRun, Tried, Session, "run") },
		"a statement that binds a namespace":          func() Take { return TakeOf(&PersonMarks, Exclusive, Transaction, "alice") },
		"a key form that folds its input in Postgres": func() Take { return TakeOf(&MachineLoginApprovals, Exclusive, Transaction, "a@example.com") },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Error("TakeOf built the take")
				}
			}()
			build()
		})
	}
}

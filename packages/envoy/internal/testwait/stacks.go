package testwait

import (
	"reflect"
	"testing"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

var packagePrefix = reflect.TypeFor[Stream[struct{}]]().PkgPath() + "."

func Diagnose(t testing.TB, what string, began, end time.Time, cutoff string) {
	t.Helper()
	shared.Diagnose(t, shared.Wait{
		What:           what,
		Began:          began,
		End:            end,
		GaveUp:         time.Now(),
		EndDescription: cutoff,
	})
}

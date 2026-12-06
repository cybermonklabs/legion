package oplimit

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestADeclarationAfterTheFirstReadPanicsNamingTheRow(t *testing.T) {
	var limits table
	limits.all()
	assertPanicsNamingRow(t, "late", func() {
		limits.declare(0, Count("late", 1, "The late row."))
	})
}

func TestANameDeclaredTwiceByOnePackagePanics(t *testing.T) {
	var limits table
	limits.declare(0, Count("duplicate", 1, "The first row."))
	assertPanicsNamingRow(t, "duplicate", func() {
		limits.declare(0, Duration("duplicate", time.Second, "The second row."))
	})
}

func TestADeclarationRecordsItsCallersPackage(t *testing.T) {
	var limits table
	limits.declare(0, Count("from-caller", 1, "The caller's row."))
	rows := limits.all()
	if len(rows) != 1 || rows[0].Package != "internal/oplimit" {
		t.Fatalf("declared rows = %+v, want one row from internal/oplimit", rows)
	}
}

func TestCallerPackageUsesTheFunctionNameAndFile(t *testing.T) {
	for _, test := range []struct {
		name, function, file, want string
	}{
		{"command", "main.init", "/checkout/packages/envoy/cmd/dispatch/x.go", "cmd/dispatch"},
		{"trimmed command", "main.init", "github.com/sjawhar/envoy/cmd/dispatch/x.go", "cmd/dispatch"},
		{"module package", "github.com/sjawhar/envoy/internal/dispatch/store.init.0", "", "internal/dispatch/store"},
		{"escaped path", "github.com/sjawhar/envoy/internal/example%2ev2.init", "", "internal/example.v2"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := callerPackage(test.function, test.file); got != test.want {
				t.Errorf("callerPackage(%q, %q) = %q, want %q", test.function, test.file, got, test.want)
			}
		})
	}
}

func TestCountAndDurationWriteTheConstantsValue(t *testing.T) {
	var limits table
	limits.declare(0, Duration("y", 15*time.Second, "The duration."), Count("x", 64, "The count."))
	rows := limits.all()
	if len(rows) != 2 || rows[0].Name != "x" || rows[0].Value != "64" || rows[1].Name != "y" || rows[1].Value != "15s" {
		t.Fatalf("declared rows = %+v, want x=64 followed by y=15s", rows)
	}
}

func assertPanicsNamingRow(t *testing.T, name string, declare func()) {
	t.Helper()
	defer func() {
		got := recover()
		if text := fmt.Sprint(got); !strings.Contains(text, "internal/oplimit") || !strings.Contains(text, name) {
			t.Errorf("declaration panic = %v, want it to name internal/oplimit and %q", got, name)
		}
	}()
	declare()
}

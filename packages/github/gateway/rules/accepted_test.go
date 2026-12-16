package rules_test

import (
	"testing"

	"github.com/sjawhar/legion/github/gateway/rules"
)

func parse(t *testing.T, header string) rules.Accepted {
	t.Helper()
	a, err := rules.ParseAccepted(header)
	if err != nil {
		t.Fatalf("ParseAccepted(%q): %v", header, err)
	}
	return a
}

func TestAcceptedPermissionsAreAlternativesOfConjunctions(t *testing.T) {
	t.Parallel()
	a := parse(t, "pull_requests=read,contents=read; issues=read,contents=read")
	for _, row := range []struct {
		held map[string]string
		want bool
	}{
		{map[string]string{"issues": "read", "contents": "read"}, true},
		{map[string]string{"pull_requests": "read", "contents": "read"}, true},
		{map[string]string{"pull_requests": "read"}, false},
		{map[string]string{"contents": "read"}, false},
		{map[string]string{"pull_requests": "read", "issues": "read"}, false},
		{map[string]string{}, false},
	} {
		if got := rules.Satisfies(row.held, a); got != row.want {
			t.Errorf("Satisfies(%v) = %t, want %t", row.held, got, row.want)
		}
	}
}

func TestAWritePermissionIsNotMetByRead(t *testing.T) {
	t.Parallel()
	a := parse(t, "contents=write")
	if rules.Satisfies(map[string]string{"contents": "read"}, a) {
		t.Error("contents read met contents=write")
	}
	if !rules.Satisfies(map[string]string{"contents": "write"}, a) {
		t.Error("contents write did not meet contents=write")
	}
	if rules.Satisfies(map[string]string{"contents": "write"}, parse(t, "contents=admin")) {
		t.Error("contents write met contents=admin")
	}
	if rules.Satisfies(map[string]string{"contents": "none"}, parse(t, "contents=read")) {
		t.Error("a level that is none of read, write and admin met contents=read")
	}
}

func TestAdminMeetsWrite(t *testing.T) {
	t.Parallel()
	for _, header := range []string{"contents=write", "contents=read"} {
		if !rules.Satisfies(map[string]string{"contents": "admin"}, parse(t, header)) {
			t.Errorf("contents admin did not meet %s", header)
		}
	}
}

func TestPermissionlessAccessIsMetByAnyone(t *testing.T) {
	t.Parallel()
	a := parse(t, "allows_permissionless_access=true")
	for _, held := range []map[string]string{nil, {}, {"contents": "read"}} {
		if !rules.Satisfies(held, a) {
			t.Errorf("%v did not meet allows_permissionless_access=true", held)
		}
	}
}

func TestAMalformedHeaderIsRefused(t *testing.T) {
	t.Parallel()
	for _, header := range []string{
		"",
		"   ",
		"contents",
		"contents=",
		"=read",
		"contents=maintain",
		"contents=read,,metadata=read",
		"contents=read;",
		";contents=read",
		"contents=read=write",
		"Contents=read",
		"allows_permissionless_access=false",
		"contents=read, allows_permissionless_access=yes",
	} {
		if a, err := rules.ParseAccepted(header); err == nil {
			t.Errorf("ParseAccepted(%q) = %v, want an error", header, a)
		}
	}
	if a := parse(t, " contents=read , metadata=read ;issues=write"); len(a) != 2 || len(a[0]) != 2 || len(a[1]) != 1 ||
		a[0][0] != (rules.Permission{Name: "contents", Level: "read"}) || a[1][0] != (rules.Permission{Name: "issues", Level: "write"}) {
		t.Errorf("a header with spaces parsed as %v", a)
	}
	if rules.Satisfies(map[string]string{"contents": "admin"}, nil) {
		t.Error("an empty Accepted was met")
	}
}

func TestCanonicalAccept(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ accept, want string }{
		{"", "application/vnd.github+json"},
		{"*/*", "application/vnd.github+json"},
		{"application/json", "application/vnd.github+json"},
		{"application/vnd.github+json", "application/vnd.github+json"},
		{"application/vnd.github.v3+json", "application/vnd.github+json"},
		{"  Application/VND.GitHub+JSON ", "application/vnd.github+json"},
		{"application/vnd.github.sha", "application/vnd.github.sha"},
		{"Application/Vnd.GitHub.SHA", "application/vnd.github.sha"},
		{"application/vnd.github.diff", "application/vnd.github.diff"},
		{"application/vnd.github.raw+json;  charset=utf-8", "application/vnd.github.raw+json; charset=utf-8"},
	} {
		if got := rules.CanonicalAccept(row.accept); got != row.want {
			t.Errorf("CanonicalAccept(%q) = %q, want %q", row.accept, got, row.want)
		}
	}
}

func TestCanonicalAPIVersion(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ version, want string }{
		{"", "2022-11-28"},
		{"  ", "2022-11-28"},
		{"2022-11-28", "2022-11-28"},
		{" 2026-03-10 ", "2026-03-10"},
	} {
		if got := rules.CanonicalAPIVersion(row.version); got != row.want {
			t.Errorf("CanonicalAPIVersion(%q) = %q, want %q", row.version, got, row.want)
		}
	}
}

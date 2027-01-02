package peoplestore

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestSignInPersistsAndKeepsProviderName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	const email = "sam@example.com"
	check := func(want *string) {
		t.Helper()
		var got *string
		if err := database.Pool.QueryRow(ctx, `select name from people where email = $1`, email).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Fatalf("name = %v, want %v", got, want)
		}
	}
	if err := people.SignIn(ctx, email, "refresh", "Sam One"); err != nil {
		t.Fatal(err)
	}
	check(new("Sam One"))
	if err := people.SignInSubject(ctx, email, "subject", "refresh", "Sam Two"); err != nil {
		t.Fatal(err)
	}
	check(new("Sam Two"))
	if err := people.SignInSubject(ctx, email, "subject", "refresh", ""); err != nil {
		t.Fatal(err)
	}
	check(new("Sam Two"))
	if err := people.SignIn(ctx, email, "refresh", ""); err != nil {
		t.Fatal(err)
	}
	check(new("Sam Two"))
	if err := people.SignInSubject(ctx, email, "new-subject", "refresh", ""); err != nil {
		t.Fatal(err)
	}
	check(nil)
}

func TestSignInSanitizesProviderName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	people := NewPgPeopleStore(database.Pool, testSigningKey(), nil)
	const email = "long-name@example.com"
	input := "A\x00\x07\u202e\u2066\u200d" + strings.Repeat("界", 256)
	if err := people.SignIn(ctx, email, "refresh", input); err != nil {
		t.Fatal(err)
	}
	var got *string
	if err := database.Pool.QueryRow(ctx, `select name from people where email = $1`, email).Scan(&got); err != nil {
		t.Fatal(err)
	}
	want := "A\u200d" + strings.Repeat("界", 254)
	if got == nil || *got != want {
		t.Fatalf("stored name = %v, want %q", got, want)
	}
	if err := people.SignInSubject(ctx, "domain@example.com", "subject", "refresh", input); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select name from people where email = $1`, "domain@example.com").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got == nil || *got != want {
		t.Fatalf("domain name = %v, want %q", got, want)
	}
	if err := people.SignInSubject(ctx, "domain@example.com", "subject", "refresh", "\x07\u202e"); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `select name from people where email = $1`, "domain@example.com").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got == nil || *got != want {
		t.Fatalf("name after controls-only claim = %v, want %q", got, want)
	}
}

func TestSafePersonNameDropsInvisibleFormatCharacters(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, in, want string
	}{
		{"zero-width space", "Sam\u200bOne", "SamOne"},
		{"word joiner and invisible operators", "A\u2060B\u2061C\u2064D", "ABCD"},
		{"byte order mark", "\ufeffSam", "Sam"},
		{"tag characters spelling text", "Sam\U000E0068\U000E0069\U000E007F", "Sam"},
		{"soft hyphen", "Sa\u00adm", "Sam"},
		{"bidi controls", "\u202eSam\u2066\u200f", "Sam"},
		{"zero-width joiner and non-joiner kept", "\U0001F469\u200d\U0001F52C a\u200cb", "\U0001F469\u200d\U0001F52C a\u200cb"},
		{"plain name unchanged", "Sam One", "Sam One"},
	} {
		if got := safePersonName(tc.in); got != tc.want {
			t.Errorf("%s: safePersonName(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
	long := strings.Repeat("界", model.MaxPersonNameRunes+10)
	if got := safePersonName("\u200b" + long); got != strings.Repeat("界", model.MaxPersonNameRunes) {
		t.Errorf("long name kept %d code points, want %d", len([]rune(got)), model.MaxPersonNameRunes)
	}
}

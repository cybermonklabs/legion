package store

import (
	"context"
	"strings"
	"testing"
)

func TestSignInPersistsAndKeepsProviderName(t *testing.T) {
	ctx := context.Background()
	database := openTestStore(t)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	people := NewPgPeopleStore(database.Pool, testSigningKey, nil)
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
	ctx := context.Background()
	database := openTestStore(t)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	people := NewPgPeopleStore(database.Pool, testSigningKey, nil)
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

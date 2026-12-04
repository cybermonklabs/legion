package store

import (
	"context"
	"testing"
)

func TestSignInPersistsAndClearsProviderName(t *testing.T) {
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
	check(nil)
}

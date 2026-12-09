package store

import (
	"context"
	"testing"
)

// peopleRegistrationVersion adds people.registered_at, an admin's registration of a person, and
// people.invited_sign_in, which rule admitted the row's last sign-in, and marks each row no
// sign-in has stamped as registered.
const peopleRegistrationVersion = 20261205153954

// Before the migration, a row whose signed_in_at is null is one an admin wrote before a first
// sign-in (member-kind, or PUT /api/v2/members/{email}), so it is a registration, of either kind;
// a row a sign-in stamped may be one the admin wrote too, but nothing tells, and a person a sign-in
// admitted needs no registration to sign in again. So the migration marks the two rows no sign-in
// stamped, full and restricted, and neither signed-in row, and every row reads invited_sign_in
// false: before it no sign-in was admitted by an invitation. Its census counts nothing, since the
// rows it writes take values of its own new columns.
func TestThePeopleRegistrationMigrationMarksOnlyRowsNoSignInStamped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, peopleRegistrationVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into people (email, member_kind, signed_in_at) values
			('unsigned-full@example.com', 'full', null),
			('unsigned-limited@outside.example', 'restricted', null),
			('signed-full@example.com', 'full', now() - interval '3 days'),
			('signed-limited@outside.example', 'restricted', now() - interval '3 days');
	`); err != nil {
		t.Fatalf("seed two rows no sign-in stamped and two signed-in rows: %v", err)
	}
	if count, refused := censusOfOne(t, store, peopleRegistrationVersion); count != 0 || refused {
		t.Fatalf("census of %d = %d (refused %t), want 0 and no refusal", peopleRegistrationVersion, count, refused)
	}
	migrateAbove(t, store, peopleRegistrationVersion-1, peopleRegistrationVersion)

	want := map[string]bool{
		"unsigned-full@example.com":        true,
		"unsigned-limited@outside.example": true,
		"signed-full@example.com":          false,
		"signed-limited@outside.example":   false,
	}
	rows, err := store.Pool.Query(ctx, `select email, registered_at is not null, invited_sign_in from people order by email`)
	if err != nil {
		t.Fatalf("read the people after %d: %v", peopleRegistrationVersion, err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var email string
		var registered, invited bool
		if err := rows.Scan(&email, &registered, &invited); err != nil {
			t.Fatalf("scan a person: %v", err)
		}
		seen++
		wantRegistered, known := want[email]
		if !known {
			t.Errorf("after %d a row %s the test did not write", peopleRegistrationVersion, email)
			continue
		}
		if registered != wantRegistered {
			t.Errorf("after %d %s registered %t, want %t", peopleRegistrationVersion, email, registered, wantRegistered)
		}
		if invited {
			t.Errorf("after %d %s reads invited_sign_in true, want false", peopleRegistrationVersion, email)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the people after %d: %v", peopleRegistrationVersion, err)
	}
	if seen != len(want) {
		t.Fatalf("after %d %d people, want %d", peopleRegistrationVersion, seen, len(want))
	}
}

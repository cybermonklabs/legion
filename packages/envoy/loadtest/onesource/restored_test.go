package onesource_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func restoredFrom(t *testing.T, text string) (*onesource.Restored, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rights.sql")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(text))
	return onesource.ReadRestored(path, hex.EncodeToString(sum[:]))
}

func TestTheRightsThatARestoreLeavesOutAreTakenBeforeAnyServer(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `create function public.restored_one(text[], n integer) returns int language sql as 'select 1'; create function public.restored_two() returns int language sql as 'select 1';
		create function public.restored_four(p_keys text[], p_at timestamptz) returns int language sql as 'select 1';
		create function public.restored_five(a_name text, timestamptz) returns int language sql as 'select 1'`)
	const file = `-- a comment

revoke execute on function public.restored_one(text[], integer) from public;
revoke all on function restored_two() from public;
revoke execute on function public.restored_three(text) from public;
REVOKE ALL ON FUNCTION public.restored_four(p_keys text[], p_at timestamp with time zone) FROM PUBLIC;
revoke all on function public.restored_five(text,timestamptz) from public, current_user;
`
	shut := func(text string) (string, error) {
		restored, err := restoredFrom(t, text)
		if err != nil {
			t.Fatal(err)
		}
		var log bytes.Buffer
		err = restored.Shut(context.Background(), onesource.NewLog(&log, time.Now), conn)
		return log.String(), err
	}
	for range 2 {
		said, err := shut(file)
		if err != nil || !strings.Contains(said, `"function":"restored_three"`) || !strings.Contains(said, `"statements":5,"functions_that_are_not_there":1,"still_open_to_everybody":0`) {
			t.Errorf("a file that closes four of five functions: %v, %s", err, said)
		}
	}
	for name, grant := range map[string]string{
		"restored_two":  "grant execute on function public.restored_two() to public;\n",
		"restored_five": "grant execute on function public.restored_five(text, timestamptz) to public;\n",
		"restored_four": "GRANT ALL ON FUNCTION public.restored_four(p_keys text[], p_at timestamp with time zone) TO PUBLIC;\n",
	} {
		if said, err := shut(file + grant); err == nil || err.Error() != "everybody may still run a function that the file closes: "+name {
			t.Errorf("a function that stays open: %v, %s", err, said)
		}
	}
	if said, err := shut("revoke all on function public.restored_four(p_keys text[], p_at timestamptz) from public;\n"); err == nil || !strings.HasPrefix(err.Error(), "the rights on the functions: ") {
		t.Errorf("the program cannot tell who may run a function and goes on: %v, %s", err, said)
	}

	if _, err := shut("grant execute on function public.restored_two() to a_role_that_nobody_made;\n"); err == nil || !strings.Contains(err.Error(), "the rights of the function restored_two") {
		t.Errorf("a role that is not there: %v", err)
	}
	if err := (*onesource.Restored)(nil).Shut(context.Background(), nil, nil); err != nil {
		t.Errorf("without a file: %v", err)
	}
}

func TestTheFileWithTheRightsHoldsNothingElse(t *testing.T) {
	t.Parallel()
	const good = "revoke execute on function public.one() from public;\n"
	if _, err := restoredFrom(t, good); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"", "-- a comment alone\n", good + "drop table public.a_planted_word;\n", good + "revoke execute on function public.one() from public; drop table public.a_planted_word;\n", good + "revoke execute on function public.one() from public\n"} {
		if _, err := restoredFrom(t, text); err == nil || strings.Contains(err.Error(), "planted") {
			t.Errorf("%q: %v; want a refusal without a word of it", text, err)
		}
	}
	path := filepath.Join(t.TempDir(), "rights.sql")
	if err := os.WriteFile(path, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := onesource.ReadRestored(path, strings.Repeat("0", 64)); err == nil || !strings.Contains(err.Error(), "is not the SHA-256") {
		t.Errorf("another file than the one that was named: %v", err)
	}
}

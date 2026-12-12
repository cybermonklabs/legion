package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/tools/bazelci/inputidentity"
)

func TestUserRecordNormalizesGroupOrderWithoutChangingInput(t *testing.T) {
	groups := []int{20, 3, 100}
	record := userRecord(1001, 1002, 2001, 2002, groups)
	encoded, err := inputidentity.Canonical(record)
	const want = `{"egid":2002,"euid":1002,"gid":2001,"groups":[3,20,100],"uid":1001}`
	if err != nil || string(encoded) != want {
		t.Fatalf("USER record = %s, %v; want %s", encoded, err, want)
	}
	if !reflect.DeepEqual(groups, []int{20, 3, 100}) {
		t.Fatalf("normalization mutated caller groups: %v", groups)
	}
	if identityOf(t, record) != identityOf(t, userRecord(1001, 1002, 2001, 2002, []int{100, 20, 3})) {
		t.Fatal("supplementary group order changed USER")
	}
	if identityOf(t, userRecord(1, 1, 1, 1, nil)) != identityOf(t, userRecord(1, 1, 1, 1, []int{})) {
		t.Fatal("two representations of no supplementary groups differed")
	}
}

func TestUserCredentialChangesAreIndependentOfFileIdentities(t *testing.T) {
	dir := t.TempDir()
	native, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	copyFile(t, native, filepath.Join(dir, "tmux"))
	fileIdentity := func() string {
		value, err := fixtureMeasurement(t, dir).measure(context.Background(), "TMUX")
		if err != nil {
			t.Fatal(err)
		}
		return identityOf(t, value)
	}
	beforeFile := fileIdentity()
	beforeUser := identityOf(t, userRecord(10, 11, 20, 21, []int{30, 40}))
	for _, test := range []struct {
		name                 string
		uid, euid, gid, egid int
		groups               []int
	}{
		{"uid", 12, 11, 20, 21, []int{30, 40}},
		{"euid", 10, 12, 20, 21, []int{30, 40}},
		{"gid", 10, 11, 22, 21, []int{30, 40}},
		{"egid", 10, 11, 20, 22, []int{30, 40}},
		{"groups", 10, 11, 20, 21, []int{30, 41}},
	} {
		t.Run(test.name, func(t *testing.T) {
			afterUser := identityOf(t, userRecord(test.uid, test.euid, test.gid, test.egid, test.groups))
			if afterUser == beforeUser {
				t.Fatalf("changing %s did not change USER", test.name)
			}
			if fileIdentity() != beforeFile {
				t.Fatalf("changing %s contaminated the file identity", test.name)
			}
		})
	}
}

func TestUserMeasuresCredentialsRatherThanEnvironment(t *testing.T) {
	m := fixtureMeasurement(t, t.TempDir())
	before, err := m.measure(context.Background(), "USER")
	if err != nil {
		t.Fatal(err)
	}
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	want := userRecord(os.Getuid(), os.Geteuid(), os.Getgid(), os.Getegid(), groups)
	if !reflect.DeepEqual(before, want) {
		t.Fatalf("USER did not read the process credentials: %#v; want %#v", before, want)
	}
	m.env = append(m.env, "USER=someone-else", "UID=999999", "EUID=999998", "GID=999997", "EGID=999996", "GROUPS=999995 999994")
	after, err := m.measure(context.Background(), "USER")
	if err != nil || identityOf(t, before) != identityOf(t, after) {
		t.Fatalf("credential environment variables changed USER: %v", err)
	}
}

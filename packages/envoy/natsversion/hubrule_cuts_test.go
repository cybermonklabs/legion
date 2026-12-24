package natsversion_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lastseqfault/cuts"
	"github.com/sjawhar/envoy/natsversion"
)

// cutRecords is the directory of the records of the cuts of nats-server's release line.
const cutRecords = "../internal/testnats/testdata/hooked/cuts"

// listedWithoutTheMember is why rule lists a patched build whose cut record, in dir, does not say
// that the cut carries the fix's member, or nil.
func listedWithoutTheMember(rule natsversion.HubRule, dir string) error {
	for _, build := range rule.Patched {
		record, err := cuts.Read(dir, build.GitCommit)
		if err != nil {
			return fmt.Errorf("the rule lists %s at %s, whose cut record cannot be read: %w", build.Version, build.GitCommit, err)
		}
		if !record.Member {
			return fmt.Errorf("the rule lists %s at %s, whose cut record says that it does not carry the fix's member", build.Version, build.GitCommit)
		}
	}
	return nil
}

// The hub's rule lists a cut only where the cut's record says that it carries the fix's member: a
// listing whose record says not, or that has no record, fails, and this build's own rule passes.
func TestTheHubRuleListsOnlyCutsWhoseRecordSaysTheyCarryTheMember(t *testing.T) {
	t.Parallel()
	if _, err := os.ReadDir(cutRecords); err != nil {
		t.Fatalf("read the directory of cut records: %v", err)
	}
	if err := listedWithoutTheMember(natsversion.CurrentHubRule(), cutRecords); err != nil {
		t.Errorf("this build's hub rule: %v", err)
	}

	dir := t.TempDir()
	for commit, record := range map[string]string{"abc1234": "member: yes\nbase: no\n", "def5678": "member: no\nbase: no\n"} {
		if err := os.WriteFile(filepath.Join(dir, commit), []byte(record), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	withTheMember := natsversion.HubBuild{Version: "2.15.4", GitCommit: "abc1234"}
	withoutTheMember := natsversion.HubBuild{Version: "2.15.4", GitCommit: "def5678"}
	unrecorded := natsversion.HubBuild{Version: "2.15.4", GitCommit: "0123456"}
	for _, row := range []struct {
		name  string
		rule  natsversion.HubRule
		fails string
	}{
		{"a cut whose record says that it carries the member", natsversion.HubRule{Hold: []natsversion.Service{natsversion.ServiceRoleService}, Patched: []natsversion.HubBuild{withTheMember}}, ""},
		{"a cut whose record says that it does not", natsversion.HubRule{Hold: []natsversion.Service{natsversion.ServiceRoleService}, Patched: []natsversion.HubBuild{withoutTheMember}}, "does not carry the fix's member"},
		{"a cut that carries the member listed before one that does not", natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{withTheMember, withoutTheMember}}, "does not carry the fix's member"},
		{"a cut with no record", natsversion.HubRule{General: true, Patched: []natsversion.HubBuild{unrecorded}}, "cannot be read"},
	} {
		err := listedWithoutTheMember(row.rule, dir)
		switch {
		case row.fails == "" && err != nil:
			t.Errorf("%s: %v", row.name, err)
		case row.fails != "" && (err == nil || !strings.Contains(err.Error(), row.fails)):
			t.Errorf("%s: answered %v, want an error naming %q", row.name, err, row.fails)
		}
	}
}

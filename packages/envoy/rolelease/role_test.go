package rolelease_test

import (
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/rolelease"
)

func TestRoles(t *testing.T) {
	for _, row := range []struct {
		project, name, key, mailbox string
	}{
		{"ACME", "legion-acme-acme-12-architect", "legion-acme-acme-12-architect", "notifications.envoy.mailbox.role.ACME.legion-acme-acme-12-architect"},
		{"ACME", "reviewer", "ACME.reviewer", "notifications.envoy.mailbox.role.ACME.reviewer"},
		{"CORE", "reviewer", "CORE.reviewer", "notifications.envoy.mailbox.role.CORE.reviewer"},
		{"_", "reviewer", "reviewer", "notifications.envoy.mailbox.role._.reviewer"},
	} {
		role, err := rolelease.NewRole(row.project, row.name)
		if err != nil || role != (rolelease.Role{Project: row.project, Name: row.name}) {
			t.Errorf("NewRole(%q, %q) = %v, %v", row.project, row.name, role, err)
			continue
		}
		if role.Key() != row.key || role.Mailbox() != row.mailbox {
			t.Errorf("%v has key %q and mailbox %q", role, role.Key(), role.Mailbox())
		}
		if back, err := rolelease.ParseRole(row.key); err != nil || back != role {
			t.Errorf("ParseRole(%q) = %v, %v", row.key, back, err)
		}
		if back, err := rolelease.RoleOfMailbox(row.mailbox); err != nil || back != role {
			t.Errorf("RoleOfMailbox(%q) = %v, %v", row.mailbox, back, err)
		}
	}
}

func TestWhatIsNoRole(t *testing.T) {
	for _, row := range [][2]string{
		{"", "reviewer"}, {"acme", "reviewer"}, {"ACME", ""}, {"ACME", "a.b"}, {"ACME", "Reviewer"}, {"ACME", "*"},
		{"CORE", "legion-acme-acme-12-architect"}, {"_", "legion-acme-acme-12-architect"},
	} {
		if role, err := rolelease.NewRole(row[0], row[1]); !errors.Is(err, rolelease.ErrNoRole) {
			t.Errorf("NewRole(%q, %q) = %v, %v", row[0], row[1], role, err)
		}
	}
	for _, key := range []string{"", "group.small", "ACME.legion-acme-acme-12-architect", "ACME.a.b"} {
		if role, err := rolelease.ParseRole(key); !errors.Is(err, rolelease.ErrNoRole) {
			t.Errorf("ParseRole(%q) = %v, %v", key, role, err)
		}
	}
	for _, mailbox := range []string{"", "notifications.envoy.mailbox.session.s1.c1", "notifications.envoy.mailbox.role.ACME.reviewer.9f2c", "notifications.envoy.mailbox.role.reviewer"} {
		if role, err := rolelease.RoleOfMailbox(mailbox); !errors.Is(err, rolelease.ErrNoRole) {
			t.Errorf("RoleOfMailbox(%q) = %v, %v", mailbox, role, err)
		}
	}
}

package mailbox_test

import (
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/mailbox"
)

func TestSubjectAndParse(t *testing.T) {
	t.Parallel()
	const role = "notifications.envoy.mailbox.role.ACME.reviewer"
	for _, row := range []struct {
		subject string
		of      mailbox.Name
		id      mailbox.ID
		ok      bool
	}{
		{role + ".9f2c", role, "9f2c", true},
		{"notifications.envoy.mailbox.session.01a2.c1.7", "notifications.envoy.mailbox.session.01a2.c1", "7", true},
		{"notifications.envoy.mailbox.role.hold.barrier", "notifications.envoy.mailbox.role.hold", "barrier", false},
		{role + ".a.b", role, "a.b", false},
		{role + ".*", role, "*", false},
		{role + ".>", role, ">", false},
		{role + ".", role, "", false},
		{role + ".a b", role, "a b", false},
		{"notifications.envoy.mailbox.role..reviewer.9f2c", "notifications.envoy.mailbox.role..reviewer", "9f2c", false},
		{"notifications.envoy.mailbox.role.*.reviewer.9f2c", "notifications.envoy.mailbox.role.*.reviewer", "9f2c", false},
		{".", "", "", false},
	} {
		of, id, ok := mailbox.Parse(row.subject)
		if ok != row.ok || ok && (of != row.of || id != row.id) {
			t.Errorf("Parse(%q) = %q, %q, %t", row.subject, of, id, ok)
		}
		subject, err := mailbox.Subject(row.of, row.id)
		if row.ok && (err != nil || subject != row.subject) || !row.ok && !errors.Is(err, mailbox.ErrInvalid) {
			t.Errorf("Subject(%q, %q) = %q, %v", row.of, row.id, subject, err)
		}
	}
}

func TestAHeaderComesBackAsItWas(t *testing.T) {
	t.Parallel()
	stored := time.Date(2026, 12, 27, 9, 0, 0, 5, time.UTC)
	moved := time.Date(2026, 12, 25, 9, 0, 0, 123456789, time.FixedZone("", 3600))
	meta := map[string]string{"Envoy-Projects": `["ACME","ÅNGSTRÖM"]`, "envoy-empty": "", "Envoy-Sender": "a: b"}
	for _, row := range []struct {
		name  string
		first time.Time
		want  time.Time
	}{
		{"a new message has the store's time", time.Time{}, stored},
		{"a moved one keeps its first time", moved, moved},
	} {
		header, err := mailbox.Header(mailbox.New{First: row.first, Meta: meta})
		if err != nil {
			t.Fatalf("%s: %v", row.name, err)
		}
		header["Nats-Request-Info"] = "the server's own"
		first, got, err := mailbox.ReadHeader(header, stored)
		if err != nil || !first.Equal(row.want) || !maps.Equal(got, meta) {
			t.Errorf("%s: read %s, %q, %v", row.name, first, got, err)
		}
	}
	if _, _, err := mailbox.ReadHeader(map[string]string{mailbox.FirstHeader: "yesterday"}, stored); !errors.Is(err, mailbox.ErrUnreadable) {
		t.Errorf("a first time that is no time read as %v", err)
	}
}

func TestARecordThatWouldChangeIsRefused(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{
		"":                                   "x",
		"with space":                         "x",
		"with:colon":                         "x",
		"Größe":                              "x",
		"Nats-TTL":                           "1h",
		"nats-msg-id":                        "x",
		mailbox.FirstHeader:                  "x",
		strings.ToLower(mailbox.FirstHeader): "x",
		"Envoy-Break":                        "one\r\nNats-TTL: 1s",
		"Envoy-Newline":                      "one\ntwo",
		"Envoy-Front":                        " x",
		"Envoy-Back":                         "x\t",
	} {
		if header, err := mailbox.Header(mailbox.New{Meta: map[string]string{name: value}}); !errors.Is(err, mailbox.ErrInvalid) {
			t.Errorf("a record with %q = %q was taken: %q, %v", name, value, header, err)
		}
	}
}

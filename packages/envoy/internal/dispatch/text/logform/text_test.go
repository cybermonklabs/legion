package logform

import (
	"errors"
	"slices"
	"testing"
)

func TestATextShowsNoSlugOfADocument(t *testing.T) {
	t.Parallel()
	for given, want := range map[string]string{
		"notifications.dispatch.document.ACME.quillwort-plan.document.retired":                      "notifications.dispatch.document.ACME.{slug}.document.retired",
		"notifications.dispatch.document.ACME.quill.wort plan.comment.created":                      "notifications.dispatch.document.ACME.{slug}.comment.created",
		`bus: refused: "notifications.dispatch.document.ACME.quillwort.comment.created": too long`:  `bus: refused: "notifications.dispatch.document.ACME.{slug}.comment.created": too long`,
		"notifications.dispatch.document.ACME.quillwort.comment.created: timeout. see nats.io.docs": "notifications.dispatch.document.ACME.{slug}.comment.created: timeout. see nats.io.docs",
		"notifications.dispatch.issue.ACME.ACME-1.comment.created":                                  "notifications.dispatch.issue.ACME.ACME-1.comment.created",
		"read the blocks of ACME-1/quillwort-plan: timeout":                                         "read the blocks of ACME-1/{slug}: timeout",
		"dispatch://ACME/quillwort.md#b-7 and (ACME-12/quill)":                                      "dispatch://ACME/{slug}#b-7 and (ACME-12/{slug})",
		"dispatch://ACME-1/ask/7: acme/quill has no key":                                            "dispatch://ACME-1/ask/7: acme/quill has no key",
		"dispatch://ACME-1/artifact/quillwort@v2":                                                   "dispatch://ACME-1/artifact/{slug}@v2",
		"no document here": "no document here",
	} {
		if got := Text(given); got != want {
			t.Errorf("%q is logged as %q, want %q", given, got, want)
		}
	}
	if got := Texts([]string{"ACME-1/quillwort", "ACME-1"}); !slices.Equal(got, []string{"ACME-1/{slug}", "ACME-1"}) {
		t.Errorf("a list is logged as %q", got)
	}
	if got := Error(errors.New("no node at ACME-1/quillwort")); got != "no node at ACME-1/{slug}" || Error(nil) != "" {
		t.Errorf("an error is logged as %q, and none as %q", got, Error(nil))
	}
}

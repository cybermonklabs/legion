package logform

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestATextShowsNoSlugOfADocument(t *testing.T) {
	t.Parallel()
	for given, want := range map[string]string{
		"notifications.dispatch.document.ACME.quillwort-plan.document.retired":                      "notifications.dispatch.document.ACME.{slug}.document.retired",
		"notifications.dispatch.document.ACME.quillwort-plan.>":                                     "notifications.dispatch.document.ACME.{slug}.>",
		"[notifications.dispatch.document.ACME.quillwort-plan dispatch.document.ACME.quill]":        "[notifications.dispatch.document.ACME.{slug} dispatch.document.ACME.{slug}]",
		"notifications.dispatch.document.ACME.> and notifications.dispatch.document.ACME.*.deleted": "notifications.dispatch.document.ACME.> and notifications.dispatch.document.ACME.*.deleted",
		`bus: refused: "notifications.dispatch.document.ACME.quillwort.comment.created": too long`:  `bus: refused: "notifications.dispatch.document.ACME.{slug}.comment.created": too long`,
		"notifications.dispatch.document.ACME.quillwort.comment.created: timeout. see nats.io.docs": "notifications.dispatch.document.ACME.{slug}.comment.created: timeout. see nats.io.docs",
		"notifications.dispatch.issue.ACME.ACME-1.comment.created":                                  "notifications.dispatch.issue.ACME.ACME-1.comment.created",

		"read the blocks of ACME-1/quillwort-plan: timeout":                       "read the blocks of ACME-1/{slug}: timeout",
		"dispatch://ACME/quillwort.md#b-7 and (ACME-12/quill). See ACME-1/quill.": "dispatch://ACME/{slug}#b-7 and (ACME-12/{slug}). See ACME-1/{slug}.",
		"dispatch://ACME-1/artifact/quillwort@v2":                                 "dispatch://ACME-1/artifact/{slug}@v2",
		"dispatch://ACME/artifact/quillwort/ask/7":                                "dispatch://ACME/artifact/{slug}/ask/7",
		"agent/planner-1/quillwort#b-7":                                           "agent/planner-1/{slug}#b-7",
		"dispatch://agent/planner-1/artifact/quillwort":                           "dispatch://agent/planner-1/artifact/{slug}",
		"Get \"https://a.test/refs/dispatch%3A%2F%2FACME-1%2Fquill\"":             "Get \"https://a.test/refs/dispatch%3A%2F%2FACME-1%2F{slug}\"",
		"node dispatch%3A%2F%2FACME-1%2Fartifact%2Fquillwort":                     "node dispatch%3A%2F%2FACME-1%2F{slug}",
		"read /api/v1/issues/ACME-1/artifacts/quillwort: timeout":                 "read /api/v1/issues/ACME-1/artifacts/{slug}: timeout",
		"/projects/ACME/documents/quillwort?ask=7":                                "/projects/ACME/documents/{slug}?ask=7",
		"ACME-1/2026": "ACME-1/{slug}",
		"ACME-1/documents#gone, ACME-1/artifact and ACME-2/artifacts": "ACME-1/{slug}#gone, ACME-1/{slug} and ACME-2/{slug}",
		"dispatch://ACME-1/artifact/{slug}@v2":                        "dispatch://ACME-1/artifact/{slug}@v2",
		"write graph node artifact/ACME-1/quillwort in project ACME":  "write graph node artifact/ACME-1/{slug} in project ACME",
		"node block/ACME-1/quillwort#b-7: no row":                     "node block/ACME-1/{slug}#b-7: no row",
		"node artifact/agent/planner-1/quillwort, block/agent/s/q#b1": "node artifact/{slug}/planner-1/{slug}, block/agent/s/{slug}#b1",

		"dispatch://ACME-1/ask/7: acme/quill has no key":                                          "dispatch://ACME-1/ask/7: acme/quill has no key",
		"dispatch://ACME-1/message/3f0c7a52-5f0e-4a51-9c35-0f3a8c1f1d11":                          "dispatch://ACME-1/message/3f0c7a52-5f0e-4a51-9c35-0f3a8c1f1d11",
		"/issues/ACME-1/comments":                                                                 "/issues/ACME-1/comments",
		"/api/v2/artifacts/3f0c7a52-5f0e-4a51-9c35-0f3a8c1f1d11/versions":                         "/api/v2/artifacts/3f0c7a52-5f0e-4a51-9c35-0f3a8c1f1d11/versions",
		"/api/v1/issues/ACME-1/artifacts/{slug}, ACME-1/{slug} and dispatch.document.ACME.{slug}": "/api/v1/issues/ACME-1/artifacts/{slug}, ACME-1/{slug} and dispatch.document.ACME.{slug}",
		"/api/v1/projects/ACME/issues?after=7":                                                    "/api/v1/projects/ACME/issues?after=7",
		"net/http: HTTP/1.x transport connection broken: EOF":                                     "net/http: HTTP/1.x transport connection broken: EOF",
		"http: Transport does not support unencrypted HTTP/2 yet":                                 "http: Transport does not support unencrypted HTTP/2 yet",
		"update HTTP/budget-plan":                                                                 "update HTTP/{slug}",
		"update HTTP/2026-budget":                                                                 "update HTTP/{slug}",
		"Mozilla/5.0 (X11; Linux) Chrome/120.0.0.0 OPR/106.0.0.0":                                 "Mozilla/5.0 (X11; Linux) Chrome/120.0.0.0 OPR/106.0.0.0",
		"no document here": "no document here",
	} {
		if got := Text(given); got != want {
			t.Errorf("%q is logged as %q, want %q", given, got, want)
		}
	}
}

func TestEachValueOfALineShowsNoSlugOfADocument(t *testing.T) {
	t.Parallel()
	const address, form = "dispatch://ACME-1/artifact/quillwort-plan", "dispatch://ACME-1/artifact/{slug}"
	for name, handler := range map[string]func(*bytes.Buffer) slog.Handler{
		"text": func(lines *bytes.Buffer) slog.Handler { return slog.NewTextHandler(lines, Options(nil)) },
		"json": func(lines *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(lines, Options(nil)) },
	} {
		var lines bytes.Buffer
		log := slog.New(handler(&lines)).With("held", address)
		var absent *namelessError
		log.WithGroup("group").Warn("no block of "+address,
			"string", address,
			"error", fmt.Errorf("read %s: %w", address, errors.New("timeout")),
			"list", []string{address, "ACME-1"},
			"struct", struct{ Ref string }{address},
			"absent", absent,
			slog.Group("inner", "node", address))
		if got := strings.Count(lines.String(), form); got != 7 || strings.Contains(lines.String(), "quillwort") {
			t.Errorf("the %s line holds the address's form %d times, want 7 and no slug:\n%s", name, got, lines.String())
		}
	}
}

type namelessError struct{ name string }

func (e *namelessError) Error() string { return e.name }

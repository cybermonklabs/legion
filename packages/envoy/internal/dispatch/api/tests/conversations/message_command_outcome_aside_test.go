//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestAnAcceptedAsideCommandRecordsItsOutcomeAndIsListedAsACommand(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			f := testserver.NewCommandReplyFixture(t, version)
			run := f.Send("/effort low", "aside", true)
			f.Body(run.ID, "Thinking set to low.", "ran", false, http.StatusCreated)
			shell := f.Send("!printf hi", "aside", true)
			f.Body(shell.ID, "!printf hi\n\n```\nhi\n```", "ran", false, http.StatusCreated)
			refused := f.Send("/new", "aside", true)
			f.Body(refused.ID, "/new runs only in the session's own terminal; nothing was sent.", "refused", false, http.StatusCreated)
			claudeShell := f.Send("!printf cc", "aside", true)

			items := f.Answers()
			apitest.RequireCommandAnswer(t, items, run, "ran")
			apitest.RequireCommandAnswer(t, items, shell, "ran")
			apitest.RequireCommandAnswer(t, items, refused, "refused")
			apitest.RequireCommandAnswer(t, items, claudeShell, "not_known")
		})
	}
}

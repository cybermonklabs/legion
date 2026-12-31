//go:build testhooks

package conversations_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

const claudeTokenlessRefusal = "This message was not run: the mod could not command.run: claude-envoy: $.command.run takes { command, args? } (the command's name without the slash)"

func TestATokenlessSlashSendIsListedAsACommand(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(fmt.Sprintf("v%d", version), func(t *testing.T) {
			f := testserver.NewCommandReplyFixture(t, version)
			words := f.Send("/ please reply with the single word banana.", "steer", true)
			f.Body(words.ID, claudeTokenlessRefusal, "refused", false, http.StatusCreated)
			bare := f.Send("/", "steer", true)
			f.Body(bare.ID, claudeTokenlessRefusal, "refused", false, http.StatusCreated)
			prompt := f.Send("/ please reply with the single word cherry.", "steer", true)

			items := f.Answers()
			apitest.RequireCommandAnswer(t, items, words, "refused")
			apitest.RequireCommandAnswer(t, items, bare, "refused")
			apitest.RequireCommandAnswer(t, items, prompt, "not_known")
		})
	}
}

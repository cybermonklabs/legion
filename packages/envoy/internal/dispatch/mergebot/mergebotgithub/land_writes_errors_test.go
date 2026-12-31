package mergebotgithub_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/brokertokens"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot/mergebotgithub"
)

func TestLandWriteErrorsLeaveNoPartOfACredentialAtACut(t *testing.T) {
	placeholder := placeholder(brokertokens.GITHUB_MERGE_BOT_LAND)
	body := `{"message":"` + strings.Repeat("x", 512-len(`{"message":"`)-12) + placeholder + `"}`
	if cut := []rune(body)[:512]; !strings.HasSuffix(string(cut), placeholder[:12]) {
		t.Fatalf("control: the cut at 512 runes ends %q; want the placeholder's first 12 bytes", string(cut[len(cut)-20:]))
	}
	status := http.StatusBadGateway
	writes := mergebotgithub.NewLandWrites(landClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}), nil, &brokerGrants{})
	_, err := writes.SquashMerge(t.Context(), repo, 7, head, "", false)
	var refusal *mergebot.MergeRefusal
	if err == nil || errors.As(err, &refusal) || strings.Contains(err.Error(), placeholder[:4]) || !strings.Contains(err.Error(), "[redacted]…") {
		t.Fatalf("a 502 repeating the placeholder across the cut answered %v; want an error of unknown outcome ending [redacted]… with no part of the placeholder", err)
	}
	status = http.StatusUnprocessableEntity
	_, err = writes.SquashMerge(t.Context(), repo, 7, head, "", false)
	if !errors.As(err, &refusal) || strings.Contains(refusal.Reason, placeholder[:4]) || !strings.Contains(refusal.Reason, "[redacted]") {
		t.Fatalf("a 422 repeating the placeholder across the cut answered %v; want a refusal whose reason holds no part of the placeholder", err)
	}
}

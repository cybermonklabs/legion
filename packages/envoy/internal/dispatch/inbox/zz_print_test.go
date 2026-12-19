package inbox

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestZZPrintCountingStatements prints the two counting statements and their arguments, for the
// Inbox reader of the expert-press seed, so a pod can EXPLAIN them (not for merge).
func TestZZPrintCountingStatements(t *testing.T) {
	const reader = "inbox-reader@example.com"
	for _, every := range []bool{true, false} {
		viewer := model.Viewer{Open: true, All: true}
		if !every {
			viewer = model.Viewer{Open: true, Sees: []string{"CORE"}}
		}
		r := Request{
			Reader: reader, Who: model.Actor{Kind: "user", ID: reader},
			Viewer: access.VisibilityArgument(viewer), State: StateInbox, WaitingOn: WaitingOnMe,
			CountsOnly: true, RewriteBound: time.Minute,
		}
		for _, which := range []half{askHalf, threadHalf} {
			st, err := statementOf(context.Background(), r, which)
			if err != nil {
				t.Fatal(err)
			}
			texts := make([]string, len(st.args))
			for index, arg := range st.args {
				switch value := arg.(type) {
				case []byte:
					texts[index] = string(value)
				case string:
					texts[index] = value
				default:
					texts[index] = fmt.Sprint(value)
				}
			}
			t.Logf("ZZSTATEMENT every=%t half=%d args=%s\nZZSQL %s\nZZEND", every, which, strings.Join(texts, "\x1f"), st.text)
		}
	}
}

package commentcmd

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/dispatchcli/cmdtest"
)

const (
	stateDoc          = "d0c0d0c0-89ab-cdef-0123-456789abcdef"
	idProblem         = "comment must be a bare comment id - a whole uuid, or a prefix of at least 8 hex characters - or a dispatch://.../comment/<id> reference"
	deletedCommentEnd = "No read of it gives its body again; the events of a reply's creation and of each edit of the reply written before the delete keep the preview of it they carried, and the document's events written before the delete keep the name an accepted suggestion gave its version."
)

type hostlessExec struct {
	*cmdtest.Exec
	err error
}

func (x hostlessExec) Origin(context.Context) (dispatchcli.Origin, error) {
	return dispatchcli.Origin{}, x.err
}

func runHostless(t *testing.T, x *cmdtest.Exec, path string, argv ...string) error {
	t.Helper()
	l := registered().leaf(t, path)
	if err := l.cmd.ParseFlags(argv); err != nil {
		t.Fatalf("parse %v: %v", argv, err)
	}
	if x.Replies == nil {
		x.Replies = map[string][]cmdtest.Reply{}
	}
	x.Cmd = l.cmd
	unknown := clikit.Failure(clikit.Problem{Code: "UNKNOWN_DISPATCH_HOST", Detail: `DISPATCH_HOST is "bogus". Choose omp, claude, or codex.`})
	return l.c.Run(t.Context(), hostlessExec{Exec: x, err: unknown}, l.cmd.Flags().Args())
}

func sentJSON(t *testing.T, body any) string {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func actorJSON(t *testing.T) string {
	t.Helper()
	return sentJSON(t, hostActor())
}

func stateAnswer(fields string) cmdtest.Reply {
	return cmdtest.Reply{Status: 200, Body: []byte(`{"id":"` + wholeA + `",` + fields + `,` + nobody + `}`)}
}

func documentAddress() cmdtest.Reply {
	return cmdtest.JSON(map[string]any{"id": stateDoc, "project": "DSP", "slug": "plan-md", "issue_key": nil, "session_id": nil, "kind": "document"})
}

func requireDryRunNeedsTheHost(t *testing.T, path string, argv ...string) {
	t.Helper()
	x := &cmdtest.Exec{Dry: true}
	exit, p := exitOf(t, runHostless(t, x, path, argv...))
	if exit != 1 || p.Code != "UNKNOWN_DISPATCH_HOST" || len(x.Calls) != 0 || len(x.Printed) != 0 {
		t.Fatalf("exit %d code %q steps %v printed %d; want exit 1 UNKNOWN_DISPATCH_HOST before any step or print", exit, p.Code, x.Names(), len(x.Printed))
	}
}

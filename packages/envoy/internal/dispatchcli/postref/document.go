package postref

import (
	"context"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func documentOf(_ context.Context, _ dispatchcli.Exec, address string) (Document, error) {
	return Document{}, clikit.Failure(clikit.Problem{
		Code: "DOCUMENT_ADDRESS_UNRESOLVED", Title: "The document of the address is not resolved", Applied: clikit.AppliedNo,
		Detail: "this build does not resolve " + address + " yet: give the post's whole id",
	})
}

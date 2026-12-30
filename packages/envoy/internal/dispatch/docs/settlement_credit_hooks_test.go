//go:build testhooks

package docs

import (
	"context"
	"net/http"

	"github.com/reearth/ygo/crdt"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
)

type dialedBrowser struct {
	peer *docspeer.Peer
	err  error
}

func connectBrowserAsync(serverURL, artifactID, login string) chan dialedBrowser {
	dialed := make(chan dialedBrowser, 1)
	go func() {
		peer, err := docspeer.DialContext(context.Background(), socketURL(serverURL, artifactID),
			http.Header{"X-Dispatch-User": []string{login}}, artifactID, crdt.New())
		dialed <- dialedBrowser{peer: peer, err: err}
	}()
	return dialed
}

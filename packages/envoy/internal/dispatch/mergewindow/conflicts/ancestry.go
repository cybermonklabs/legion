package conflicts

import (
	"context"
	"fmt"
	"net/http"
)

// AncestryRequest asks whether Commit's history holds Ancestor in Repo, a commit holding itself.
type AncestryRequest struct {
	Repo     string `json:"repo"`
	Ancestor string `json:"ancestor"`
	Commit   string `json:"commit"`
}

func (AncestryRequest) secrets() []string { return nil }

// AncestryStatus is the worker's answer to an AncestryRequest. AncestryMissing says the worker's
// store cannot answer: it holds no store of the repository, is shallow, lacks either commit or an
// object of the history between them, or git failed. The caller then asks GitHub.
type AncestryStatus string

const (
	AncestryHolds       AncestryStatus = "holds"
	AncestryDoesNotHold AncestryStatus = "does_not_hold"
	AncestryMissing     AncestryStatus = "missing"
)

type ancestryAnswer struct {
	AncestryRequest
	Status AncestryStatus `json:"status"`
}

// Ancestry answers req from the worker's store of the repository, which the merge window's own
// fetches fill. The worker never fetches objects for this request.
func (c *Client) Ancestry(ctx context.Context, req AncestryRequest) (AncestryStatus, error) {
	var got ancestryAnswer
	if err := c.post(ctx, "/v1/ancestry", req, &got); err != nil {
		return "", err
	}
	if got.AncestryRequest != req {
		return "", fmt.Errorf("the conflict worker returned ancestry for a different pair")
	}
	switch got.Status {
	case AncestryHolds, AncestryDoesNotHold, AncestryMissing:
		return got.Status, nil
	default:
		return "", fmt.Errorf("the conflict worker returned an unknown ancestry status")
	}
}

func (h *handler) ancestry(w http.ResponseWriter, r *http.Request) {
	var req AncestryRequest
	if !decode(w, r, &req) {
		return
	}
	respond(w, ancestryAnswer{AncestryRequest: req, Status: AncestryMissing})
}

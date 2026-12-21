// Package api delivers comments.
package api

import "github.com/sjawhar/envoy/internal/contracts"

// deliveryBody is a comment delivery's HTTP body.
func deliveryBody() map[string]any {
	return map[string]any{"expects_reply": string((contracts.ExpectsReplyNone))} // want `^expectsreply: contracts\.ExpectsReplyNone marshals`
}

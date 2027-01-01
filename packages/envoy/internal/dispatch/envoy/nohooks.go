//go:build !testhooks

package envoy

import "net/http"

func (*Client) afterTimeouts(*http.Transport) {}

//go:build testhooks

package api

import (
	"encoding/json"
)

type logAnswer struct {
	Items []struct {
		ID  int64 `json:"id"`
		Seq int64 `json:"seq"`
	} `json:"items"`
	Total  json.RawMessage `json:"total"`
	Limit  int             `json:"limit"`
	Offset int             `json:"offset"`
}

package api

import (
	"encoding/json"
)

// logAnswer is a log's answer as a client reads it: its items' positions, and its total as JSON,
// null or a number.
type logAnswer struct {
	Items []struct {
		ID  int64 `json:"id"`
		Seq int64 `json:"seq"`
	} `json:"items"`
	Total  json.RawMessage `json:"total"`
	Limit  int             `json:"limit"`
	Offset int             `json:"offset"`
}

package delivery

import (
	"encoding/json"
	"strconv"
)

type windowPageVariables struct {
	Cursor *string `json:"cursor"`
	Name   string  `json:"name"`
	Owner  string  `json:"owner"`
}

type windowCodeOwnersVariables struct {
	A     string `json:"a"`
	B     string `json:"b"`
	C     string `json:"c"`
	Name  string `json:"name"`
	Owner string `json:"owner"`
	Root  string `json:"root"`
}

type windowQueueEventVariables struct {
	Number int    `json:"number"`
	Owner  string `json:"owner"`
	Repo   string `json:"repo"`
	Type   string `json:"type"`
}

type windowCheckPageVariables struct {
	After string `json:"after"`
	Name  string `json:"name"`
	OID   string `json:"oid"`
	Owner string `json:"owner"`
}

type windowReviewNodeVariables struct {
	ID string `json:"id"`
}

type windowReviewPageVariables struct {
	Cursor string `json:"cursor"`
	Name   string `json:"name"`
	Number int    `json:"number"`
	Owner  string `json:"owner"`
}

type windowPullVariables struct {
	Name    string
	Owner   string
	Numbers []int
}

func (v windowPullVariables) MarshalJSON() ([]byte, error) {
	fields := make(map[string]json.RawMessage, len(v.Numbers)+2)
	fields["name"], _ = json.Marshal(v.Name)
	fields["owner"], _ = json.Marshal(v.Owner)
	for i, number := range v.Numbers {
		fields["n"+strconv.Itoa(i)] = strconv.AppendInt(nil, int64(number), 10)
	}
	return json.Marshal(fields)
}

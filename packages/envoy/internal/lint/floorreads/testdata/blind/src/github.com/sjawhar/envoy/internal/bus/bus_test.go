package bus

import "encoding/json"

func (o *CIPurgeOperator) nextCIPurgeMessage(seq uint64) ([]byte, error) {
	return json.Marshal(struct {
		Seq  uint64 `json:"seq"`
		Next string `json:"next_by_subj"`
	}{seq, "ci.copies.>"})
}

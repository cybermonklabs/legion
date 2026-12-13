//go:build engineparity

package judge

import "encoding/json"

func init() {
	paritySpecCheckOutline = func(markdown string, raw json.RawMessage) error {
		var outline []Heading
		if err := json.Unmarshal(raw, &outline); err != nil {
			return err
		}
		return checkOutline(markdown, outline)
	}
}

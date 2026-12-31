//go:build testhooks

package docs

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func replayAttributes(values map[string]any) model.EditAttributes {
	attributes := make(model.EditAttributes, len(values))
	for name, value := range values {
		raw, err := json.Marshal(value)
		if err != nil {
			panic(err)
		}
		attributes[name] = raw
	}
	return attributes
}

func replayAttributeValues(attributes model.EditAttributes) map[string]any {
	values := make(map[string]any, len(attributes))
	for name, raw := range attributes {
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			panic(err)
		}
		values[name] = value
	}
	return values
}

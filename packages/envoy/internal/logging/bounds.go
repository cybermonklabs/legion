package logging

import (
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/credentialform"
)

const (
	textBytes = 4 << 10
	listBytes = 16 << 10
)

func boundAttr(_ []string, a slog.Attr) slog.Attr {
	switch a.Value.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(boundText(a.Value.String(), textBytes))
	case slog.KindAny:
		a.Value = boundAny(a.Value)
	}
	return a
}

func boundAny(value slog.Value) slog.Value {
	switch held := value.Any().(type) {
	case slog.Level:
	case []string:
		return slog.AnyValue(boundList(held))
	case error:
		if text := fmt.Sprint(held); len(text) > textBytes {
			return slog.StringValue(boundText(text, textBytes))
		}
	default:
		if encoded, err := json.Marshal(held); err == nil && len(encoded) > listBytes {
			return slog.StringValue(boundText(string(encoded), textBytes))
		}
	}
	return value
}

func boundList(list []string) []string {
	if len(list) == 0 {
		return list
	}
	bounded, size := []string{}, 0
	for i, text := range list {
		if size += len(text) + len(`"",`); i > 0 && size > listBytes {
			return append(bounded, fmt.Sprintf("… and %d more", len(list)-i))
		}
		bounded = append(bounded, boundText(text, textBytes))
	}
	return bounded
}

func boundText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	kept, _ := credentialform.MaskCut(text, limit)
	return fmt.Sprintf("%s… (%d bytes)", kept, len(text))
}

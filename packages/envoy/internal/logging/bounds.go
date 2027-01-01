package logging

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform"
)

const (
	textBytes = 4 << 10
	listBytes = 16 << 10

	valueBytes = 2 * listBytes
)

// BoundText is text as a line of a bounded log holds it: whole up to 4 KiB, and past that masked, cut
// to its first 4 KiB and followed by its length.
func BoundText(text string) string {
	if len(text) <= textBytes {
		return text
	}
	return credentialform.MaskBound(text, textBytes)
}

func boundAttr(_ []string, a slog.Attr) slog.Attr {
	switch a.Value.Kind() {
	case slog.KindString:
		a.Value = slog.StringValue(BoundText(a.Value.String()))
	case slog.KindAny:
		a.Value = boundAny(a.Value)
	}
	return a
}

func boundAny(value slog.Value) slog.Value {
	switch held := value.Any().(type) {
	case slog.Level:
		return value
	case []string:
		if len(held) == 0 {
			return value
		}
		return slog.AnyValue(boundList(held, func(text string) any { return BoundText(text) }))
	case json.Marshaler:
	case error:
		if text := fmt.Sprint(held); len(text) > textBytes {
			return slog.StringValue(BoundText(text))
		}
		return value
	}
	if bounded := boundJSON(value.Any()); bounded != nil {
		return slog.AnyValue(bounded)
	}
	return value
}

func boundJSON(held any) (bounded any) {
	defer func() {
		if recover() != nil {
			bounded = nil
		}
	}()
	encoded, err := lineJSON(held)
	if err != nil || len(encoded) <= textBytes {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(&bounded); err != nil {
		return nil
	}
	bounded = boundDecoded(bounded)
	if kept, err := lineJSON(bounded); err != nil || len(kept) > valueBytes {
		return fmt.Sprintf("%T… (%d bytes)", held, len(encoded))
	}
	return bounded
}

func lineJSON(value any) ([]byte, error) {
	var written bytes.Buffer
	encoder := json.NewEncoder(&written)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(value)
	return bytes.TrimSuffix(written.Bytes(), []byte("\n")), err
}

func boundDecoded(value any) any {
	switch held := value.(type) {
	case string:
		return BoundText(held)
	case []any:
		return boundList(held, boundDecoded)
	case map[string]any:
		for name, member := range held {
			held[name] = boundDecoded(member)
		}
	}
	return value
}

func boundList[T any](list []T, bound func(T) any) []any {
	kept, size := []any{}, 0
	for i, item := range list {
		entry := bound(item)
		encoded, _ := lineJSON(entry)
		if size += len(encoded) + len(","); size > listBytes {
			return append(kept, fmt.Sprintf("… and %d more", len(list)-i))
		}
		kept = append(kept, entry)
	}
	return kept
}

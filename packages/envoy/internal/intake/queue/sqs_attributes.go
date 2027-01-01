package queue

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
)

const (
	maxSQSAttributes = 10
	packedSQSName    = "envoy.metadata"
	packedSQSType    = "Binary.EnvoyMetadata"
	binarySQSType    = "Binary.EnvoyString"
)

var sqsAttributeName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,255}$`)

type packedAttribute struct {
	Name  []byte
	Value []byte
}

func sqsAttributes(values map[string]string) (map[string]types.MessageAttributeValue, int, error) {
	if len(values) == 0 {
		return nil, 0, nil
	}
	inline := maxSQSAttributes
	if len(values) > maxSQSAttributes {
		inline--
	} else {
		for key := range values {
			if !validSQSAttributeName(key) {
				inline--
				break
			}
		}
	}
	attrs := make(map[string]types.MessageAttributeValue, min(len(values), maxSQSAttributes))
	if id, ok := values[delivery.AttrID]; ok {
		attrs[delivery.AttrID] = sqsAttributeValue(id)
	}
	var packed []packedAttribute
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if key == delivery.AttrID {
			continue
		}
		value := values[key]
		if len(attrs) == inline || !validSQSAttributeName(key) {
			packed = append(packed, packedAttribute{Name: []byte(key), Value: []byte(value)})
			continue
		}
		attrs[key] = sqsAttributeValue(value)
	}
	if len(packed) > 0 {
		data, err := json.Marshal(packed)
		if err != nil {
			return nil, 0, err
		}
		attrs[packedSQSName] = types.MessageAttributeValue{DataType: aws.String(packedSQSType), BinaryValue: data}
	}
	size := 0
	for key, value := range attrs {
		size += len(key) + len(aws.ToString(value.DataType)) + len(aws.ToString(value.StringValue)) + len(value.BinaryValue)
	}
	return attrs, size, nil
}

func validSQSAttributeName(name string) bool {
	lower := strings.ToLower(name)
	return name != packedSQSName && sqsAttributeName.MatchString(name) && !strings.HasSuffix(name, ".") &&
		!strings.Contains(name, "..") && !strings.HasPrefix(lower, "aws.") && !strings.HasPrefix(lower, "amazon.")
}

func sqsAttributeValue(value string) types.MessageAttributeValue {
	if value != "" && utf8.ValidString(value) && strings.IndexFunc(value, invalidSQSChar) == -1 {
		return types.MessageAttributeValue{DataType: aws.String("String"), StringValue: aws.String(value)}
	}
	return types.MessageAttributeValue{DataType: aws.String(binarySQSType), BinaryValue: append([]byte{0}, value...)}
}

func invalidSQSChar(r rune) bool {
	return r != '\t' && r != '\n' && r != '\r' &&
		(r < 0x20 || r >= 0xfffe && r <= 0xffff)
}

func readSQSAttributes(attrs map[string]types.MessageAttributeValue) map[string]string {
	if len(attrs) == 0 {
		return nil
	}
	values := make(map[string]string, len(attrs))
	for key, value := range attrs {
		if key == packedSQSName && aws.ToString(value.DataType) == packedSQSType {
			var packed []packedAttribute
			if json.Unmarshal(value.BinaryValue, &packed) == nil {
				for _, attr := range packed {
					name := string(attr.Name)
					if _, direct := attrs[name]; name == packedSQSName || !direct {
						values[name] = string(attr.Value)
					}
				}
				continue
			}
		}
		if value.StringValue != nil {
			values[key] = *value.StringValue
			continue
		}
		data := value.BinaryValue
		if aws.ToString(value.DataType) == binarySQSType && len(data) > 0 && data[0] == 0 {
			data = data[1:]
		}
		values[key] = string(data)
	}
	return values
}

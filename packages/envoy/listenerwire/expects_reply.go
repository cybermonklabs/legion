package listenerwire

import (
	"encoding/json"
	"fmt"
)

type ExpectsReply string

const (
	ExpectsReplyUnset    ExpectsReply = ""
	ExpectsReplyNone     ExpectsReply = "no-reply"
	ExpectsReplyOptional ExpectsReply = "optional"
	ExpectsReplyRequired ExpectsReply = "required"
)

const ExpectsReplyVocabulary = "false, optional, required"

const expectsReplyLegacyNone = "none"

func (e ExpectsReply) MarshalJSON() ([]byte, error) {
	switch e {
	case ExpectsReplyNone:
		return []byte("false"), nil
	case ExpectsReplyOptional:
		return []byte(`"optional"`), nil
	case ExpectsReplyRequired:
		return []byte(`"required"`), nil
	case ExpectsReplyUnset:
		return nil, fmt.Errorf("expects_reply is absent and must be omitted, not written")
	default:
		return nil, expectsReplyRefusal()
	}
}

func (e *ExpectsReply) UnmarshalJSON(raw []byte) error {
	parsed, err := ParseExpectsReply(raw)
	if err != nil {
		return err
	}
	*e = parsed
	return nil
}

func ParseExpectsReply(raw json.RawMessage) (ExpectsReply, error) {
	if len(raw) == 0 {
		return ExpectsReplyUnset, nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return ExpectsReplyUnset, expectsReplyRefusal()
	}
	switch read := value.(type) {
	case nil:
		return ExpectsReplyUnset, nil
	case bool:
		if !read {
			return ExpectsReplyNone, nil
		}
	case string:
		if read == expectsReplyLegacyNone {
			return ExpectsReplyNone, nil
		}
		switch ExpectsReply(read) {
		case ExpectsReplyOptional, ExpectsReplyRequired:
			return ExpectsReply(read), nil
		}
	}
	return ExpectsReplyUnset, expectsReplyRefusal()
}

func (e ExpectsReply) Validate() error {
	switch e {
	case ExpectsReplyUnset, ExpectsReplyNone, ExpectsReplyOptional, ExpectsReplyRequired:
		return nil
	}
	return expectsReplyRefusal()
}

func expectsReplyRefusal() error {
	return fmt.Errorf("expects_reply must be one of: %s", ExpectsReplyVocabulary)
}

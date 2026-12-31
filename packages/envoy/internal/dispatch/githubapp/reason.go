package githubapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

// ReasonBytes bounds Reason, whose text an answer carries to a caller.
const ReasonBytes = 1024

// ErrorText is err's text with GitHub's own message in place of the body it ends with. A body that
// is no JSON, such as a gateway's page, holds no message, and keepPage keeps it.
func ErrorText(err error, keepPage bool) string {
	var refused *StatusError
	if errors.As(err, &refused) {
		message := refused.Message()
		if keepPage && message == "" && !json.Valid([]byte(refused.Body)) {
			return err.Error()
		}
		return withMessage(err.Error(), ShownBody(refused.Body), message)
	}
	if limited, ok := AsRateLimit(err); ok {
		if limited.Incomplete {
			return err.Error()
		}
		return withMessage(err.Error(), ShownBody(limited.Body), limited.Message())
	}
	return err.Error()
}

// Reason is ErrorText with a page kept, cut to ReasonBytes.
func Reason(err error) string {
	reason := ErrorText(err, true)
	head, cut := text.HeadBytes(reason, ReasonBytes)
	if !cut {
		return reason
	}
	return fmt.Sprintf("%s… (GitHub's error, cut to its first %d of %d bytes)", head, len(head), len(reason))
}

func withMessage(reason, body, message string) string {
	kept, ends := strings.CutSuffix(reason, body)
	if !ends {
		return reason
	}
	if kept, ends = strings.CutSuffix(kept, ": "); !ends {
		return reason
	}
	if message == "" {
		return kept
	}
	return kept + ": " + message
}

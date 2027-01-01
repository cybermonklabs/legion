package followers

import (
	"fmt"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func refusal(code, format string, args ...any) native.FanoutAnswer {
	return native.FanoutAnswer{V: native.FanoutQuestionVersion, Refusal: &native.FanoutRefusal{Code: code, Reason: fmt.Sprintf(format, args...)}}
}

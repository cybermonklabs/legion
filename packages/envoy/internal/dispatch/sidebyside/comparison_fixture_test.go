package sidebyside

import (
	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

func fixtureQuestionMapKey() []byte {
	return auth.SingleSigningKey("signing-key").Derive("dispatch question-map etag v1")[0]
}

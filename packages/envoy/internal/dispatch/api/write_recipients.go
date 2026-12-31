package api

import (
	"encoding/json"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ routing.JSONWriter = (*core.WriteRecipientWriter)(nil)

func takeStoredWriteRecipients(headers http.Header) *model.WriteRecipients {
	values := headers[core.StoredWriteRecipients]
	delete(headers, core.StoredWriteRecipients)
	var recipients *model.WriteRecipients
	if len(values) == 1 {
		_ = json.Unmarshal([]byte(values[0]), &recipients)
	}
	return recipients
}

package files_test

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"strings"
	"testing"

	smithylogging "github.com/aws/smithy-go/logging"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The AWS SDK's warning reaches Dispatch's log as one line whose message is the event's,
// "dispatch: aws sdk", and whose sdk_message is the SDK's own text: under the handler Dispatch logs
// through (logging.NewCloudHandler), which writes a line's message as message, an attribute named
// message would make the line name that member twice.
func TestTheSDKLineKeepsItsEventAndItsText(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	var logged logtest.Buffer
	logtest.SetDefault(t, logging.NewCloudHandler(&logged))

	files.LogSDK(smithylogging.Warn, "retrying %s after %d attempts", "PutObject", 2)

	written := logged.String()
	if strings.Count(written, "\n") != 1 {
		t.Fatalf("want one line, the SDK's warning, got:\n%s", written)
	}
	var entry map[string]jsontext.Value
	if err := jsonv2.Unmarshal([]byte(written), &entry); err != nil {
		t.Fatalf("the SDK's line is not one JSON object that names each member once: %v\n%s", err, written)
	}
	for key, want := range map[string]string{
		"severity":    "WARNING",
		"message":     "dispatch: aws sdk",
		"sdk_message": "retrying PutObject after 2 attempts",
	} {
		var got string
		if value := entry[key]; jsonv2.Unmarshal(value, &got) != nil || got != want {
			t.Errorf("%s = %s, want %q: %s", key, value, want, written)
		}
	}
}

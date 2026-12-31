package files_test

import (
	"testing"

	smithylogging "github.com/aws/smithy-go/logging"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog/dispatchlogtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestTheSDKLineKeepsItsEventAndItsText(t *testing.T) {
	// Not parallel: it swaps the default logger (logtest.SetDefault).
	var logged logtest.Buffer
	logtest.SetDefault(t, logging.NewCloudHandler(&logged))

	files.LogSDK(smithylogging.Warn, "retrying %s after %d attempts", "PutObject", 2)

	written := logged.String()
	lines := dispatchlogtest.CloudLines(t, written)
	if len(lines) != 1 {
		t.Fatalf("want one line, the SDK's warning, got:\n%s", written)
	}
	for key, want := range map[string]string{
		"severity":    "WARNING",
		"message":     "dispatch: aws sdk",
		"sdk_message": "retrying PutObject after 2 attempts",
	} {
		if value := lines[0][key]; value.Kind() != '"' || dispatchlog.MemberText(value) != want {
			t.Errorf("%s = %s, want the string %q: %s", key, value, want, written)
		}
	}
}

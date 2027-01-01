package queue

import (
	"strings"
	"testing"
)

func TestValidateAddressChecksProviderAndResource(t *testing.T) {
	t.Parallel()
	for _, address := range []string{
		"pubsub://test-project/ci",
		"pubsub://test-project/ci-pull",
		"https://sqs.us-east-1.amazonaws.com/123456789012/other",
		"https://sqs.cn-north-1.amazonaws.com.cn/123456789012/other",
	} {
		if err := ValidateAddress(address); err != nil {
			t.Errorf("ValidateAddress(%q) = %v, want nil", address, err)
		}
	}
	for _, address := range []string{
		"", "pubsub:///ci", "pubsub://test-project", "pubsub://test-project:80/ci",
		"pubsub://user:password@test-project/ci", "pubsub://test-project/topics/ci",
		"pubsub://test-project/ci%2Fother", "pubsub://test-project/ci?", "pubsub://test-project/ci#frag",
		"http://sqs.us-east-1.amazonaws.com/123456789012/other",
		"https://sqs.us-east-1.amazonaws.com/123456789012/",
		"https://sqs.us-east-1.amazonaws.com/123456789012/other?token=private",
		"https://sqs.us-east-1.amazonaws.com/123/other",
	} {
		if err := ValidateAddress(address); err == nil {
			t.Errorf("ValidateAddress(%q) accepted an invalid queue address", address)
		}
	}
}

func TestOpenInRegionRejectsAPubSubEndpointAsARegion(t *testing.T) {
	t.Setenv("PUBSUB_EMULATOR_HOST", "")
	if q, err := OpenInRegion(t.Context(), "pubsub://test-project/ci", "https://host.example/"); q != nil || err == nil || !strings.Contains(err.Error(), "expected a Pub/Sub region") {
		t.Fatalf("opening a Pub/Sub queue with an endpoint as the region returned %v, %v", q, err)
	}
}

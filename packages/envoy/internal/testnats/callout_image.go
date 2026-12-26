//go:build natslive

package testnats

import (
	"os"
	"testing"
)

// StartImageWithCallout runs HubImage, the nats-server the hub deploys, or
// LEGION_TEST_NATS_IMAGE_2_15_4 when set, as a test container whose configuration is
// CalloutConfig, with JetStream, removed when the test ends, and returns its client
// URL once it admits the service's own user (awaitSeed).
func StartImageWithCallout(t testing.TB, keys CalloutKeys, static ...StaticUser) (url string) {
	t.Helper()
	image := HubImage
	if given := os.Getenv("LEGION_TEST_NATS_IMAGE_2_15_4"); given != "" {
		image = given
	}
	url = startImage(t, image, CalloutConfig(keys, static...), []string{"-js"})
	awaitSeed(t, url, keys.ServiceSeed)
	return url
}

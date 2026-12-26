//go:build natslive

package testnats

import (
	"os"
	"testing"
)

// StartImageWithCallout runs the image named by LEGION_TEST_NATS_IMAGE_2_15_4,
// or HubImage (the nats-server the hub deploys) when the variable is empty, as a
// test container with CalloutConfig and JetStream. It removes the container when
// the test ends and returns its client URL once it admits the service's own user
// (awaitSeed).
func StartImageWithCallout(t testing.TB, keys CalloutKeys, static ...StaticUser) (url string) {
	t.Helper()
	image := os.Getenv("LEGION_TEST_NATS_IMAGE_2_15_4")
	if image == "" {
		image = HubImage
	}
	url = startImage(t, image, CalloutConfig(keys, static...), []string{"-js"})
	awaitSeed(t, url, keys.ServiceSeed)
	return url
}

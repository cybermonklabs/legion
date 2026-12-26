//go:build natslive

package testnats

import (
	"cmp"
	"os"
	"testing"
)

func StartImageWithCallout(t testing.TB, keys CalloutKeys, static ...StaticUser) (url string) {
	t.Helper()
	image := cmp.Or(os.Getenv("LEGION_TEST_NATS_IMAGE_2_15_4"), HubImage)
	url = startImage(t, image, CalloutConfig(keys, static...), []string{"-js"})
	awaitSeed(t, url, keys.ServiceSeed)
	return url
}

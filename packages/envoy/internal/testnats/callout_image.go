//go:build natslive

package testnats

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/testcheckout"
)

// StartImageWithCallout runs the declared NATS image with CalloutConfig and JetStream, removes
// the container when the test ends, and returns its client URL once it admits the service's own user.
// Under Bazel, LEGION_TEST_NATS_IMAGE_2_15_4 names the declared loader's local tag.
// Outside Bazel, an unset image setting defaults to HubImage.
func StartImageWithCallout(t testing.TB, keys CalloutKeys, static ...StaticUser) (url string) {
	t.Helper()
	t.Logf("candidate_revision=%s", testcheckout.Revision(buildversion.String()))
	image := os.Getenv("LEGION_TEST_NATS_IMAGE_2_15_4")
	if image == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("Bazel did not set LEGION_TEST_NATS_IMAGE_2_15_4 to the declared image tag")
		}
		image = HubImage
	}
	url = startImage(t, image, CalloutConfig(keys, static...), []string{"-js"})
	awaitSeed(t, url, keys.ServiceSeed)
	return url
}

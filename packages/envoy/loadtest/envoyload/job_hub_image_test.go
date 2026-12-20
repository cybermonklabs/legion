package envoyload

import (
	"encoding/base64"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
)

// A native run's NATS servers run the clustered hub's next image, the one Envoy's tests run, by
// default: with no -nats-image and no -nats-version the render stages testnats.HubImage and its
// version as the nats-server build's, and each NATS Job fetches that image's server.
func TestANativeRunsNATSImageDefaultsToTheHubImage(t *testing.T) {
	t.Parallel()
	if benchmarkNATSImage != testnats.HubImage {
		t.Fatalf("the native run's default NATS image is %s, want testnats.HubImage %s", benchmarkNATSImage, testnats.HubImage)
	}
	opts := nativeTestOptions(t, nativeTestRunFiles[0])
	opts.NATSImage, opts.NATSVersion = "", ""
	jobs := renderJobsForTest(t, opts)
	staged, err := base64.StdEncoding.DecodeString(driverEnv(t, jobs[0])["RUN_FILE_B64"].(string))
	if err != nil {
		t.Fatal(err)
	}
	rf, err := ParseRunFile(staged)
	if err != nil {
		t.Fatal(err)
	}
	rf.Harness.Commit = testHarnessCommit
	eff, err := ValidateRunFile(rf, nil)
	if err != nil {
		t.Fatal(err)
	}
	if eff.Native == nil || eff.Native.NATSVersion != "2.15.4" {
		t.Errorf("the native run's NATS version is %+v, want the hub image's 2.15.4", eff.Native)
	}
	for _, b := range eff.Builds {
		if b.Program == programNATSServer && b.Digest != testnats.HubImage {
			t.Errorf("the nats-server build is %+v, want testnats.HubImage", b)
		}
	}
	for _, nats := range jobs[1:] {
		container := yamlAt(t, nats, "spec", "template", "spec", "containers", 0).(map[string]any)
		if env := containerEnv(container); env["NATS_IMAGE"] != testnats.HubImage || env["NATS_VERSION"] != "2.15.4" {
			t.Errorf("%v fetches %v at version %v, want testnats.HubImage at 2.15.4", container["name"], env["NATS_IMAGE"], env["NATS_VERSION"])
		}
	}
}

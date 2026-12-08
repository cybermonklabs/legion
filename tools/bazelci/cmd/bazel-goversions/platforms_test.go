package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestArchiveMembershipChangesReachDiscovery(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{
		".github/go-release-targets.json", ".github/agent-secrets-client-targets.json", ".github/envoy-infra-targets.json",
		".github/workflows/release-envoy-listener.yaml", ".github/workflows/worker-image.yaml",
		".github/scripts/release-push.sh",
	} {
		copyOwner(t, root, path)
	}
	architectureWrite(t, filepath.Join(root, ".github/go-release-targets.json"), []byte(`{"envoy":["riscv64"],"legion":["freebsd/riscv64"]}`))
	architectureWrite(t, filepath.Join(root, ".github/agent-secrets-client-targets.json"), []byte(`{"agent-secrets-client":["freebsd/amd64"]}`))
	architectureWrite(t, filepath.Join(root, ".github/envoy-infra-targets.json"), []byte(`{"envoy-infra":["linux/s390x"]}`))
	rs, err := shippedRecipes(root, releaseGo)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"listener": {"linux/riscv64"}, "agent-secrets": {"linux/riscv64"},
		"agent-secrets-client": {"freebsd/amd64"}, "legion": {"freebsd/riscv64"},
		"infra-plugin": {"linux/s390x"}, "infra-cli": {"linux/s390x"},
	}
	for _, r := range rs {
		if platforms, ok := want[r.Name]; ok && !slices.Equal(r.Platforms, platforms) {
			t.Errorf("%s membership = %v, want %v", r.Name, r.Platforms, platforms)
		}
	}
}

func TestPlatformOwnersRefuseEmptyOrMalformedMembership(t *testing.T) {
	if err := stubCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	file := ".github/targets.json"
	for _, raw := range []string{`{}`, `{"family":[]}`, `{"family":null}`, `{"family":"linux/amd64"}`, `{"family":[""]}`, `{"family":["linux/"]}`, `{"family":["linux/amd64/extra"]}`} {
		architectureWrite(t, filepath.Join(root, file), []byte(raw))
		if got, err := jsonPlatforms(root, releaseGo, file, "family", ""); err == nil {
			t.Errorf("%s: accepted %v", raw, got)
		}
	}
	architectureWrite(t, filepath.Join(root, file), []byte(`{"family":["linux/amd64","linux/arm64"]}`))
	if got, err := jsonPlatforms(root, releaseGo, file, "family", ""); err != nil || !slices.Equal(got, []string{"linux/amd64", "linux/arm64"}) {
		t.Fatalf("valid membership: %v, %v", got, err)
	}
	var out, errs bytes.Buffer
	if code := runWith([]string{"-root", root}, &out, &errs, nil, sources{}); code != 2 {
		t.Fatalf("unreadable owner: exit %d, stderr %s", code, &errs)
	}
}

const imageWorkflow = `jobs:
  unrelated:
    strategy:
      matrix:
        arch: ${{ fromJSON(needs.targets.outputs.envoy) }}
  build:
    strategy: &platforms
      matrix:
        include:
          - arch: amd64
          - arch: arm64
    steps:
      - uses: docker/build-push-action@pin
        with:
          file: image.Dockerfile
          load: true
          platforms: ignored/${{ unknown }}
      - uses: docker/build-push-action@pin
        with:
          file: image.Dockerfile
          platforms: linux/${{ matrix.arch }}
          outputs: type=oci,dest=image.oci.tar
  second:
    strategy: *platforms
    steps:
      - uses: docker/build-push-action@pin
        with:
          file: second.Dockerfile
          platforms: linux/${{ matrix.arch }}
          push: true
`

func TestImageMembershipComesFromThePublishingStepAndMatrix(t *testing.T) {
	for _, file := range []string{"image.Dockerfile", "second.Dockerfile"} {
		got, err := imagePlatforms([]byte(imageWorkflow), file)
		if err != nil || !slices.Equal(got, []string{"linux/amd64", "linux/arm64"}) {
			t.Fatalf("%s: %v, %v", file, got, err)
		}
	}
	changed := strings.ReplaceAll(imageWorkflow, "arch: arm64", "arch: riscv64")
	if got, err := imagePlatforms([]byte(changed), "image.Dockerfile"); err != nil || !slices.Contains(got, "linux/riscv64") || slices.Contains(got, "linux/arm64") {
		t.Fatalf("canonical matrix change did not reach comparator: %v, %v", got, err)
	}
	literal := strings.ReplaceAll(imageWorkflow, "linux/${{ matrix.arch }}", "linux/amd64,linux/arm64")
	if got, err := imagePlatforms([]byte(literal), "image.Dockerfile"); err != nil || len(got) != 2 {
		t.Fatalf("literal platforms: %v, %v", got, err)
	}
	axis := strings.Replace(imageWorkflow, "include:\n          - arch: amd64\n          - arch: arm64", "arch: [amd64, arm64]", 1)
	if got, err := imagePlatforms([]byte(axis), "image.Dockerfile"); err != nil || len(got) != 2 {
		t.Fatalf("architecture axis: %v, %v", got, err)
	}
}

func TestImageMembershipFailsClosed(t *testing.T) {
	for name, raw := range map[string]string{
		"empty":              strings.ReplaceAll(imageWorkflow, "linux/${{ matrix.arch }}", ""),
		"unknown expression": strings.ReplaceAll(imageWorkflow, "linux/${{ matrix.arch }}", "linux/${{ matrix.other }}"),
		"mixed expression":   strings.ReplaceAll(imageWorkflow, "linux/${{ matrix.arch }}", "${{ other }}/linux/${{ matrix.arch }}"),
		"missing matrix":     strings.ReplaceAll(imageWorkflow, "arch: amd64", "other: amd64"),
		"missing build":      strings.ReplaceAll(imageWorkflow, "file: image.Dockerfile", "file: elsewhere.Dockerfile"),
		"ambiguous build":    imageWorkflow + "  duplicate:\n    steps:\n      - uses: docker/build-push-action@pin\n        with:\n          file: image.Dockerfile\n          platforms: linux/amd64\n          push: true\n",
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := imagePlatforms([]byte(raw), "image.Dockerfile"); err == nil {
				t.Fatalf("accepted %v", got)
			}
		})
	}
}

func TestListingFailurePreservesExitTwo(t *testing.T) {
	diagnostic := errors.New("fixture dependency listing failed")
	var out, errs bytes.Buffer
	code := runWith(nil, &out, &errs, []recipe{{Name: "fixture", Platforms: []string{"linux/arm64"}}}, sources{
		goList: func(recipe, string) (string, error) { return "", diagnostic },
	})
	if code != 2 || out.Len() != 0 || !strings.Contains(errs.String(), diagnostic.Error()) {
		t.Fatalf("exit %d, stdout %q, stderr %s", code, &out, &errs)
	}
}

func TestArchiveOSComesFromTheExecutedOwner(t *testing.T) {
	if err := stubCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	copyOwner(t, root, releaseGoSource)
	file := filepath.Join(root, releaseGoSource)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(raw), `FixedOS: "linux"`, `FixedOS: "freebsd"`, 1)
	if changed == string(raw) {
		t.Fatal("control could not change the listener owner's OS")
	}
	architectureWrite(t, file, []byte(changed))
	architectureWrite(t, filepath.Join(root, ".github/go-release-targets.json"), []byte(`{"envoy":["amd64"]}`))
	mutatedOwner, err := buildReleaseOwner(root, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got, err := jsonPlatforms(root, mutatedOwner, ".github/go-release-targets.json", "envoy", "listener")
	if err != nil || !slices.Equal(got, []string{"freebsd/amd64"}) {
		t.Fatalf("canonical OS did not reach comparator: %v, %v", got, err)
	}
	calls := stubGo(t)
	if _, err := ownerCommand(root, cleanEnvironment(), mutatedOwner, "build", "listener", "amd64", "listener", "/out/binary"); err != nil {
		t.Fatal(err)
	}
	call := calls()[0]
	if call.GOOS != "freebsd" || call.GOARCH != "amd64" {
		t.Fatalf("canonical OS did not reach the build: %#v", call)
	}
}

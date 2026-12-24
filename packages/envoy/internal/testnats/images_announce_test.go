//go:build natslive

package testnats

import (
	"os"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	ciWorkflowFile = "../../../../.github/workflows/ci.yaml"
	hubImageLoaded = "LEGION_TEST_NATS_HUB_IMAGE"
)

func TestTheImagesAnnounceTheRowsCommit(t *testing.T) {
	registry, rows := imageRows(t)
	images := map[string]string{"testnats.HubImage": HubImage}
	for name, ref := range servicesNATSImages(t) {
		images[name] = ref
	}
	names := make([]string, 0, len(images))
	for name := range images {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		ref := images[name]
		t.Run(name, func(t *testing.T) {
			_, digest, ok := strings.Cut(ref, "@")
			if !ok {
				t.Fatalf("%s is %s, which names no digest", name, ref)
			}
			row, ok := rows[digest]
			if !ok {
				t.Fatalf("%s is %s, and no row of %s holds %s", name, ref, ciImagesFile, digest)
			}
			if row.Version == "" || row.GitCommit == "" {
				t.Fatalf("the row of %s in %s records version %q and git_commit %q; record what its server announces",
					digest, ciImagesFile, row.Version, row.GitCommit)
			}
			version, commit := serverAnnounces(t, startImage(t, startable(t, registry, row), "port: 4222\n", nil))
			if version != row.Version || commit != row.GitCommit {
				t.Errorf("%s's server announces version %q and git_commit %q in its INFO, and its row in %s records version %q and git_commit %q",
					name, version, commit, ciImagesFile, row.Version, row.GitCommit)
			}
		})
	}
}

func servicesNATSImages(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile(ciWorkflowFile)
	if err != nil {
		t.Fatalf("read the CI workflow: %v", err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Services map[string]struct {
				Image string `yaml:"image"`
			} `yaml:"services"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatalf("parse %s: %v", ciWorkflowFile, err)
	}
	images := map[string]string{}
	for job, spec := range workflow.Jobs {
		if service, ok := spec.Services["nats"]; ok {
			images["ci.yaml "+job+" services.nats"] = service.Image
		}
	}
	if len(images) == 0 {
		t.Fatalf("no job of %s runs a services.nats image", ciWorkflowFile)
	}
	return images
}

func startable(t *testing.T, registry string, row imageRow) string {
	t.Helper()
	loaded := os.Getenv(hubImageLoaded)
	if loaded == "" {
		return registry + "@" + row.Digest
	}
	if want := registry + ":" + row.Tag; loaded != want {
		t.Fatalf("%s names %s, the image this target loads, and the row of %s is tagged %s: load that row's image", hubImageLoaded, loaded, row.Digest, want)
	}
	return loaded
}

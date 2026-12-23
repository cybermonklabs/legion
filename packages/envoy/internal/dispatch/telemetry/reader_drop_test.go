package telemetry_test

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// readerDrop is the one shape of the reader's pipeline this test reads: a mapping that deletes a
// message whose subject has any of the prefixes it names, and keeps every other.
var readerDrop = regexp.MustCompile(`^root = if @nats_subject\.has_prefix\("[^"]+"\)(?: \|\| @nats_subject\.has_prefix\("[^"]+"\))* \{ deleted\(\) \}$`)

var readerDropPrefix = regexp.MustCompile(`has_prefix\("([^"]+)"\)`)

// The reader's configuration is embedded as written, so its drop names the prefixes of Dispatch's
// form and the merge-state form as literals. In each form of the configuration they are exactly
// native's, so the reader drops each copy native's builders write for one session, of a project
// and of none, and keeps each owner subject of the same events: Dispatch's issue event on both of
// its owner subjects, GitHub's pull request event and the pull request's merge-state event.
func TestTheReaderDropsEachPerSessionCopyByNativesPrefixes(t *testing.T) {
	t.Parallel()
	var copies []string
	for _, build := range []func() (string, error){
		func() (string, error) { return native.DispatchAgentSubject("TT", "ses_reader") },
		func() (string, error) { return native.DispatchAgentSubject(contracts.NoProject, "ses_other") },
		func() (string, error) { return native.MergeStateSubject("acme", "gadgets", "7", "ses_reader") },
	} {
		subject, err := build()
		if err != nil {
			t.Fatal(err)
		}
		copies = append(copies, subject)
	}
	issue := "TT-1"
	_, owners, err := outbox.Envelope(model.Event{ID: 101, IssueKey: &issue, Project: "TT", Seq: 4, Type: "issue.updated", Payload: map[string]any{"status": "in_progress"}}, "")
	if err != nil || len(owners) != 2 {
		t.Fatalf("the outbox's owner subjects of an issue's event: %v, %v; want its legacy subject and its project's form", owners, err)
	}
	owners = append(owners, contracts.GithubSubject("acme", "gadgets", "pr.7"), contracts.GithubSubject("acme", "gadgets", "pr.7.merge_state"))
	want := []string{native.DispatchAgentPrefix, native.GithubMergeStatePrefix}
	slices.Sort(want)

	for name, config := range map[string][]byte{"ReaderConfig": telemetry.ReaderConfig, "ReaderNkeyConfig": telemetry.ReaderNkeyConfig} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var file struct {
				Pipeline struct {
					Processors []struct {
						Mapping string `yaml:"mapping"`
					} `yaml:"processors"`
				} `yaml:"pipeline"`
			}
			if err := yaml.Unmarshal(config, &file); err != nil {
				t.Fatalf("the reader's configuration is not YAML: %v", err)
			}
			processors := file.Pipeline.Processors
			if len(processors) != 1 || !readerDrop.MatchString(processors[0].Mapping) {
				t.Fatalf("the reader's pipeline is %+v, want one mapping that deletes a message by its subject's prefix", processors)
			}
			var prefixes []string
			for _, match := range readerDropPrefix.FindAllStringSubmatch(processors[0].Mapping, -1) {
				prefixes = append(prefixes, match[1])
			}
			slices.Sort(prefixes)
			if !slices.Equal(prefixes, want) {
				t.Errorf("the reader drops the prefixes %q, want native's %q", prefixes, want)
			}
			dropped := func(subject string) bool {
				return slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(subject, prefix) })
			}
			for _, subject := range copies {
				if !dropped(subject) {
					t.Errorf("the reader keeps %s, a copy for one session", subject)
				}
			}
			for _, subject := range owners {
				if dropped(subject) {
					t.Errorf("the reader drops %s, an owner subject", subject)
				}
			}
		})
	}
}

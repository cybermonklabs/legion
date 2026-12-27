//go:build onemachine

package singlenodetest

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type dockerEvent struct {
	Type   string `json:"Type"`
	Action string `json:"Action"`
	Actor  struct {
		ID         string            `json:"ID"`
		Attributes map[string]string `json:"Attributes"`
	} `json:"Actor"`
	TimeNano int64 `json:"timeNano"`
}

func (s *scenario) observedUpgrade(t *testing.T, target string) []dockerEvent {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	command := exec.CommandContext(ctx, "docker", "events", "--format", "{{json .}}", "--filter", "type=container", "--filter", "label=com.docker.compose.project="+s.project,
		"--filter", "event=start", "--filter", "event=die", "--filter", "event=destroy", "--filter", "event=health_status")
	pipe, err := command.StdoutPipe()
	require.NoError(t, err)
	var stderr syncBuffer
	command.Stderr = &stderr
	require.NoError(t, command.Start())
	events := make(chan dockerEvent, 256)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		scanner := bufio.NewScanner(pipe)
		for scanner.Scan() {
			var event dockerEvent
			if json.Unmarshal(scanner.Bytes(), &event) == nil {
				events <- event
			}
		}
		_ = command.Wait()
	}()
	oldBroker := s.ids["broker"]
	stdout, errorsText, err := s.lifecycle(upBound, "upgrade", "--image-tag", target)
	require.NoError(t, err, "real copied release upgrade: %s%s", stdout, errorsText)
	cancel()
	<-ended
	close(events)
	var observed []dockerEvent
	for event := range events {
		observed = append(observed, event)
	}
	var oldStopped, newHealthy int64
	var provisionStarts []int64
	for _, event := range observed {
		service := event.Actor.Attributes["com.docker.compose.service"]
		if event.Actor.ID == oldBroker && (event.Action == "die" || event.Action == "destroy") {
			if oldStopped == 0 || event.TimeNano < oldStopped {
				oldStopped = event.TimeNano
			}
		}
		if service == "broker" && event.Actor.ID != oldBroker && event.Action == "health_status: healthy" && newHealthy == 0 {
			newHealthy = event.TimeNano
		}
		if service == "provision" && event.Action == "start" {
			provisionStarts = append(provisionStarts, event.TimeNano)
		}
	}
	require.Positive(t, oldStopped, "no actual old broker exit event: %s", stderr.String())
	require.Positive(t, newHealthy, "new broker never became healthy")
	require.NotEmpty(t, provisionStarts, "real provisioning command never started")
	for _, started := range provisionStarts {
		require.GreaterOrEqual(t, started, oldStopped, "provision started while old broker still ran")
		require.GreaterOrEqual(t, started, newHealthy, "provision started before new broker healthy")
	}
	s.useInstalledBase(t)
	for name, c := range s.containers(t) {
		s.ids[name] = c.ID
	}
	if !s.host {
		s.refreshDispatchID(t)
	}
	s.waitReady(t, readyBound, "after actual release upgrade")
	s.waitDispatch(t)
	return observed
}

func (s *scenario) refreshDispatchID(t *testing.T) {
	t.Helper()
	project := s.project
	if s.host {
		project += "-dispatch"
	}
	s.dispatchID = strings.TrimSpace(mustDocker(t, "ps", "-aq", "--filter", "label=com.docker.compose.project="+project, "--filter", "label=com.docker.compose.service=dispatch"))
	require.NotEmpty(t, s.dispatchID)
}

func (s *scenario) runningDispatchImage(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(mustDocker(t, "inspect", "-f", "{{.Config.Image}}", s.dispatchID))
}

func (s *scenario) taggedImage(t *testing.T, label string) string {
	t.Helper()
	tag := fmt.Sprintf("%040x", time.Now().UnixNano())
	mustDocker(t, "tag", s.envoyImage, envoyRepository+":"+tag)
	t.Cleanup(func() { _, _, _ = command(nil, commandBound, "docker", "image", "rm", envoyRepository+":"+tag) })
	return tag
}

func (s *scenario) imagePins(t *testing.T) map[string]string {
	t.Helper()
	pins := map[string]string{}
	for service, c := range s.containers(t) {
		pins[service] = c.Image
	}
	return pins
}

func unchangedPins(t *testing.T, before, after map[string]string, except ...string) {
	t.Helper()
	for service, image := range before {
		if !slices.Contains(except, service) {
			require.Equal(t, image, after[service], "unrelated image moved for %s", service)
		}
	}
}

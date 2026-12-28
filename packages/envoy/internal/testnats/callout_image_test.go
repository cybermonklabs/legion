//go:build natslive

package testnats_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestImageCalloutLogsTheTestedCheckout(t *testing.T) {
	for _, tt := range []struct {
		name   string
		tested string
		github string
		want   string
	}{
		{
			name:   "tested checkout before GitHub",
			tested: " tested-checkout \n",
			github: "github-checkout",
			want:   "tested-checkout",
		},
		{
			name:   "blank tested checkout uses GitHub",
			tested: " \t\n",
			github: " github-checkout \n",
			want:   "github-checkout",
		},
		{
			name:   "blank revisions use build version",
			tested: " \t\n",
			github: " \t\n",
			want:   buildversion.String(),
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TESTED_SHA", tt.tested)
			t.Setenv("GITHUB_SHA", tt.github)
			t.Setenv("TEST_SRCDIR", "image-callout-test")
			t.Setenv("LEGION_TEST_NATS_HUB_IMAGE", "")
			recorder := &imageCalloutRecorder{TB: t}
			func() {
				defer func() {
					if stopped := recover(); stopped != nil {
						if _, ok := stopped.(imageCalloutFatal); !ok {
							panic(stopped)
						}
					}
				}()
				testnats.StartHubImage(recorder, testnats.CalloutConfig(testnats.CalloutKeys{}))
			}()
			if !recorder.stopped {
				t.Fatal("image helper did not refuse the missing Bazel image setting")
			}
			if want := "candidate_revision=" + tt.want; len(recorder.logs) != 1 || recorder.logs[0] != want {
				t.Fatalf("image helper logs before refusal = %q, want only %q", recorder.logs, want)
			}
		})
	}
}

type imageCalloutRecorder struct {
	testing.TB
	logs    []string
	stopped bool
}

func (r *imageCalloutRecorder) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

func (r *imageCalloutRecorder) Fatal(...any) {
	r.stopped = true
	panic(imageCalloutFatal{})
}

type imageCalloutFatal struct{}

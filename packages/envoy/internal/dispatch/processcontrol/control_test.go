//go:build testhooks

package processcontrol

import (
	"bufio"
	"context"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

const (
	helperEnv   = "PROCESS_CONTROL_HELPER"
	helperBuild = "fixture-build"
	helperAAD   = "fixture child request"
)

func TestPrivateControlHelper(t *testing.T) {
	t.Parallel()
	mode := os.Getenv(helperEnv)
	if mode == "" {
		return
	}
	if mode == "serve" {
		if err := Start(os.Getenv(DescriptorsEnv), func() (Metadata, error) {
			return Metadata{Build: helperBuild, Passes: []string{"first-pass", "second-pass"}}, nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	aeads := []cipher.AEAD{fixtureAEAD(t)}
	Observe(aeads)
	tag, err := core.QuestionMapETagSeal{Aeads: aeads}.Seal([]byte(helperAAD), core.QuestionMapTagState{DocID: "child", DocRev: 3})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(tag); err != nil {
		t.Fatal(err)
	}
	if mode == "serve" {
		_, _ = io.Copy(io.Discard, os.Stdin)
	}
}

func startControlHelper(t *testing.T, mode string) (*Client, string) {
	t.Helper()
	client := New()
	command := exec.Command(os.Args[0], "-test.run=^TestPrivateControlHelper$", "-test.count=1")
	command.Env = append(os.Environ(), helperEnv+"="+mode)
	inherited, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inherited.Close() })
	command.ExtraFiles = []*os.File{inherited}
	if err := client.Configure(command); err != nil {
		t.Fatal(err)
	}
	if command.ExtraFiles[0] != inherited {
		t.Fatal("the private control moved a descriptor that the process already inherits")
	}
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	command.Stderr = os.Stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		_ = input.Close()
		if err := command.Wait(); err != nil {
			t.Errorf("the helper process exited: %v", err)
		}
	})
	var tag string
	if err := json.NewDecoder(output).Decode(&tag); err != nil {
		t.Fatal(err)
	}
	return client, tag
}

func TestTheClientReadsWhatItsOwnProcessObserved(t *testing.T) {
	t.Parallel()
	client, tag := startControlHelper(t, "serve")
	if err := client.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	aad, err := client.QuestionMapAAD(t.Context(), tag)
	if err != nil || string(aad) != helperAAD {
		t.Fatalf("the child answered the associated data %q (%v), want %q", aad, err, helperAAD)
	}
	if state, err := openTag(fixtureAEAD(t), aad, tag); err != nil || state.DocID != "child" {
		t.Errorf("the child's tag opened as %+v (%v)", state, err)
	}
	aad, err = client.QuestionMapAAD(t.Context(), unknownTag)
	if err == nil || aad != nil {
		t.Fatalf("an unknown tag answered %q (%v), want an error alone", aad, err)
	}
	if strings.Contains(err.Error(), helperAAD) || strings.Contains(err.Error(), unknownTag) {
		t.Errorf("the refusal of an unknown tag carries observed or asked data: %v", err)
	}
	if build, err := client.ReleaseBuild(t.Context()); err != nil || build != helperBuild {
		t.Errorf("after a refused tag the child answered the build %q (%v), want %q", build, err, helperBuild)
	}
}

func TestConcurrentCallsReceiveTheirOwnAnswers(t *testing.T) {
	t.Parallel()
	client, tag := startControlHelper(t, "serve")
	if err := client.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	var calls sync.WaitGroup
	for range 8 {
		calls.Go(func() {
			if build, err := client.ReleaseBuild(t.Context()); err != nil || build != helperBuild {
				t.Errorf("the build read as %q (%v)", build, err)
			}
		})
		calls.Go(func() {
			if passes, err := client.ReleasePasses(t.Context()); err != nil || !slices.Equal(passes, []string{"first-pass", "second-pass"}) {
				t.Errorf("the passes read as %q (%v)", passes, err)
			}
		})
		calls.Go(func() {
			if aad, err := client.QuestionMapAAD(t.Context(), tag); err != nil || string(aad) != helperAAD {
				t.Errorf("the associated data read as %q (%v)", aad, err)
			}
		})
	}
	calls.Wait()
}

func TestACallToAnEndedProcessFails(t *testing.T) {
	t.Parallel()
	client, _ := startControlHelper(t, "exit")
	if err := client.Ready(t.Context()); err == nil {
		t.Fatal("an ended process passed as ready")
	}
}

func TestACanceledCallEndsWhileTheProcessOwesItsAnswer(t *testing.T) {
	t.Parallel()
	client := New()
	t.Cleanup(func() { _ = client.Close() })
	command := exec.Command(os.Args[0])
	if err := client.Configure(command); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ended := make(chan error, 1)
	go func() {
		_, err := client.ReleaseBuild(ctx)
		ended <- err
	}()
	if _, err := bufio.NewReader(command.ExtraFiles[0]).ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("the canceled call ended with %v, want its context's error", err)
	}
	if _, err := client.ReleaseBuild(t.Context()); err == nil {
		t.Fatal("a call after an interrupted one read an answer that could be the interrupted call's")
	}
}

func TestStartRefusesDescriptorsThatNameNoPipePair(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"3", "3,", "3,3", "1,4", "4,2", "three,4"} {
		if err := Start(raw, nil); err == nil {
			t.Errorf("Start took the descriptors %q", raw)
		}
	}
}

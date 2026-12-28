//go:build testhooks

package docs

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A socket pause holds the first token step of its document to reach its point until the test
// releases it: the wait answers once that step has parked, a second step at the same point and a
// step of another document or at a point nobody armed pass, and the release reports that a step
// had parked and disarms the pause. A point the token step has no seam for, a second arm and a
// wait or release of a pause nobody armed are refused, and a service built without the test
// hooks answers each hook ErrTestHooksOff and holds no step.
func TestASocketPauseHoldsTheTokenStepUntilReleased(t *testing.T) {
	t.Parallel()
	service := &Service{hooks: newTestHooks(TestHooks{Enabled: true})}
	ctx := context.Background()
	const document, other = "doc-a", "doc-b"
	if err := service.ArmSocketPause(document, "sideways"); !errors.Is(err, ErrSocketPausePoint) {
		t.Fatalf("arm at a point with no seam = %v, want ErrSocketPausePoint", err)
	}
	if err := service.ArmSocketPause(document, SocketPauseBeforeToken); err != nil {
		t.Fatalf("arm the before-token pause: %v", err)
	}
	if err := service.ArmSocketPause(document, SocketPauseBeforeToken); !errors.Is(err, ErrSocketPauseArmed) {
		t.Fatalf("arm the before-token pause again = %v, want ErrSocketPauseArmed", err)
	}
	if err := service.AwaitSocketParked(testwait.Context(t), document, SocketPauseAfterTokenRead); !errors.Is(err, ErrSocketPauseNotArmed) {
		t.Fatalf("wait at the after-token-read point nobody armed = %v, want ErrSocketPauseNotArmed", err)
	}
	if _, err := service.ReleaseSocketPause(document, SocketPauseAfterTokenRead); !errors.Is(err, ErrSocketPauseNotArmed) {
		t.Fatalf("release the after-token-read point nobody armed = %v, want ErrSocketPauseNotArmed", err)
	}
	testwait.Returns(t, "a token step of another document, and one at a point nobody armed, to pass", func() {
		service.socketPause(ctx, other, SocketPauseBeforeToken)
		service.socketPause(ctx, document, SocketPauseAfterTokenRead)
	})

	passed := make(chan struct{})
	go func() {
		service.socketPause(ctx, document, SocketPauseBeforeToken)
		close(passed)
	}()
	if err := service.AwaitSocketParked(testwait.Context(t), document, SocketPauseBeforeToken); err != nil {
		t.Fatalf("wait for the token step to park: %v", err)
	}
	select {
	case <-passed:
		t.Fatal("the token step passed the armed pause before its release")
	default:
	}
	testwait.Returns(t, "a second token step at the taken pause to pass", func() {
		service.socketPause(ctx, document, SocketPauseBeforeToken)
	})
	parked, err := service.ReleaseSocketPause(document, SocketPauseBeforeToken)
	if err != nil || !parked {
		t.Fatalf("release the pause = %t, %v, want true: a token step parked there", parked, err)
	}
	testwait.Receive(t, "the parked token step to go on once released", passed)
	if err := service.AwaitSocketParked(testwait.Context(t), document, SocketPauseBeforeToken); !errors.Is(err, ErrSocketPauseNotArmed) {
		t.Fatalf("wait at the released pause = %v, want ErrSocketPauseNotArmed: the release disarms it", err)
	}

	unhooked := &Service{}
	if err := unhooked.ArmSocketPause(document, SocketPauseBeforeToken); !errors.Is(err, ErrTestHooksOff) {
		t.Fatalf("arm on a service without the test hooks = %v, want ErrTestHooksOff", err)
	}
	if err := unhooked.AwaitSocketParked(testwait.Context(t), document, SocketPauseBeforeToken); !errors.Is(err, ErrTestHooksOff) {
		t.Fatalf("wait on a service without the test hooks = %v, want ErrTestHooksOff", err)
	}
	if _, err := unhooked.ReleaseSocketPause(document, SocketPauseBeforeToken); !errors.Is(err, ErrTestHooksOff) {
		t.Fatalf("release on a service without the test hooks = %v, want ErrTestHooksOff", err)
	}
	testwait.Returns(t, "a token step on a service without the test hooks to pass", func() {
		unhooked.socketPause(ctx, document, SocketPauseBeforeToken)
	})
}

// A token step parked at a pause goes on, with no release, once its socket's context ends: a
// delete closes the room's sockets before ygo's CloseRoom waits for each socket's read loop, which
// the parked step runs on, so a pause that waited for its release alone would hold the delete until
// the test released it. The pause stays taken, and its release reports the step that parked.
func TestASocketPauseEndsWhenItsSocketsContextEnds(t *testing.T) {
	t.Parallel()
	service := &Service{hooks: newTestHooks(TestHooks{Enabled: true})}
	const document = "doc-a"
	if err := service.ArmSocketPause(document, SocketPauseAfterTokenRead); err != nil {
		t.Fatalf("arm the after-token-read pause: %v", err)
	}
	socket, end := context.WithCancel(context.Background())
	defer end()
	passed := make(chan struct{})
	go func() {
		service.socketPause(socket, document, SocketPauseAfterTokenRead)
		close(passed)
	}()
	if err := service.AwaitSocketParked(testwait.Context(t), document, SocketPauseAfterTokenRead); err != nil {
		t.Fatalf("wait for the token step to park: %v", err)
	}
	end()
	testwait.Receive(t, "the parked token step to go on once its socket's context ended, with no release", passed)
	if parked, err := service.ReleaseSocketPause(document, SocketPauseAfterTokenRead); err != nil || !parked {
		t.Fatalf("release the pause = %t, %v, want true: a token step parked there", parked, err)
	}
}

package outbox

import (
	"fmt"
	"testing"
)

func TestAPublisherRequiresItsWindowAtConstruction(t *testing.T) {
	t.Parallel()
	defer func() {
		if got := recover(); fmt.Sprint(got) != "outbox: publisher requires WindowUntil" {
			t.Errorf("construction panic = %v, want missing WindowUntil", got)
		}
	}()
	New(Deps{Publisher: &recordingPublisher{}})
}

package docs

import (
	"bytes"
	"math"
	"testing"
	"time"
	"weak"

	"github.com/reearth/ygo/crdt"
)

// If this test fails because it is brittle, delete it.
func TestAnUpdateClassHoldsNoCopyAndMatchesByIdentity(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	recordClass := func(update []byte) *UpdateCredit {
		credit := &UpdateCredit{}
		service.queueUpdateClass(artifactID, update, documentUpdateClass{contentChanged: true, durable: true, credit: credit}, false)
		return credit
	}
	takeClass := func(update []byte, want *UpdateCredit, what string) {
		t.Helper()
		class, counted, found := service.consumeUpdateClass(artifactID, update)
		if found {
			service.finishUpdateClass(artifactID, counted, class)
		}
		switch {
		case !found:
			t.Errorf("%s found no class", what)
		case class.credit != want:
			t.Errorf("%s took another update's class", what)
		}
	}

	observed := []byte("the update a room's observer was handed")
	observedCredit := recordClass(observed)
	state := service.room(artifactID)
	state.mu.Lock()
	var recorded []byte
	if count := len(state.updateClasses); count > 0 {
		recorded = state.updateClasses[count-1].update
	}
	state.mu.Unlock()
	if len(recorded) == 0 || &recorded[0] != &observed[0] {
		t.Errorf("the recorded class holds a copy of the update (%d bytes), want the observer's own slice", len(recorded))
	}
	takeClass(observed, observedCredit, "the observed update")

	first := crdt.EncodeStateAsUpdateV1(crdt.New(), nil)
	second := crdt.EncodeStateAsUpdateV1(crdt.New(), nil)
	if !bytes.Equal(first, second) || &first[0] == &second[0] {
		t.Fatalf("two empty commits encode to %v and %v, want equal bytes in two slices", first, second)
	}
	firstCredit, secondCredit := recordClass(first), recordClass(second)
	takeClass(second, secondCredit, "the second of two empty commits, taken first")
	takeClass(first, firstCredit, "the first of two empty commits")

	fallback := []byte("an update whose persistence holds a copy")
	fallbackCredit := recordClass(fallback)
	takeClass(bytes.Clone(fallback), fallbackCredit, "a copy of a recorded update")
}

func losingPreload(t *testing.T, service *Service, room string, offered []weak.Pointer[byte]) weak.Pointer[byte] {
	t.Helper()
	if len(offered) != 2 {
		t.Fatalf("%d cold sockets offered a history, want 2", len(offered))
	}
	value, ok := service.preloads.Load(room)
	if !ok {
		t.Fatal("no preload is held for the room's load after two cold sockets offered theirs")
	}
	held := value.(*preloadedDocument).loaded.Update
	if len(held) == 0 {
		t.Fatal("the preload held for the room's load has no history")
	}
	switch &held[0] {
	case offered[0].Value():
		return offered[1]
	case offered[1].Value():
		return offered[0]
	}
	t.Fatal("the preload held for the room's load is neither socket's history")
	return weak.Pointer[byte]{}
}

func TestTheReadBudgetFollowsTheGoMemoryLimit(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		limit int64
		want  int64
	}{
		{"no limit", math.MaxInt64, 256 << 20},
		{"4 GiB", 4 << 30, 256 << 20},
		{"32 GiB", 32 << 30, 1 << 30},
		{"512 MiB", 512 << 20, 64 << 20},
	} {
		if got := readBudgetFor(test.limit); got != test.want {
			t.Errorf("the read budget under %s = %d MiB, want %d MiB", test.name, got>>20, test.want>>20)
		}
	}
}

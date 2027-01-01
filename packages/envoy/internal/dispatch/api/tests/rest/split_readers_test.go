//go:build testhooks

package rest_test

import (
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const splitReadersRegisterEnv = "DISPATCH_TEST_SPLIT_READERS_REGISTER"

// TestAKindReservableForItsAuthorIsNamedInEachIndexThatHoldsIt: the server's start refusal names
// every meaning graph and the word counts that would hold a row only some readers of its project
// may read, for each searchable kind the store would let be reserved for its author. What the store
// admits today names none.
func TestAKindReservableForItsAuthorIsNamedInEachIndexThatHoldsIt(t *testing.T) {
	t.Parallel()
	splitting := func(admitted func(nodeKind, visibility string) bool) []string {
		return requestkit.IndexesSplittingReadersForTest(store.MeaningGraphKinds, searchkit.SearchRowNodeKinds, graphstore.Visibilities(), admitted)
	}
	if got := splitting(requestkit.RowVisibilityAdmittedForTest); len(got) != 0 {
		t.Errorf("with what the store admits today the refusal names %q, want nothing", got)
	}
	for _, row := range []struct {
		nodeKind string
		want     []string
	}{
		{"issue", []string{"issue graph: issue at author", "word counts: issue at author"}},
		{"artifact", []string{"document graph: artifact at author", "word counts: artifact at author"}},
		{"ask", []string{"ask graph: ask at author", "word counts: ask at author"}},
		{"comment", []string{"comment graph: comment at author", "word counts: comment at author"}},
		{"message", []string{"message graph: message at author", "word counts: message at author"}},
		{"block", []string{"document graph: block at author"}},
		{"comment_block", []string{"comment graph: comment_block at author"}},
		{graphstore.KindLens, nil},
	} {
		got := splitting(func(nodeKind, visibility string) bool {
			return visibility == graphstore.VisibilityProject || nodeKind == row.nodeKind
		})
		if !slices.Equal(got, row.want) {
			t.Errorf("with %s reservable for its author the refusal names %q, want %q", row.nodeKind, got, row.want)
		}
	}
}

// TestTheServerDoesNotStartWhereAMessageCanBeReservedForItsAuthor: Register refuses. It runs in a
// child process, since what the store admits is fixed for a process's life.
func TestTheServerDoesNotStartWhereAMessageCanBeReservedForItsAuthor(t *testing.T) {
	t.Parallel()
	if os.Getenv(splitReadersRegisterEnv) == "" {
		stdout, stderr, err := testwait.RunChild(t, os.Args[0], 30*time.Second,
			"^TestTheServerDoesNotStartWhereAMessageCanBeReservedForItsAuthor$", splitReadersRegisterEnv+"=1")
		if err != nil {
			t.Fatalf("the server's start with message reservable for its author: %v\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
		}
		return
	}
	graphstore.AdmitAuthorOnly("message")
	defer func() {
		refusal, _ := recover().(string)
		for _, index := range []string{"message graph: message at author", "word counts: message at author"} {
			if !strings.Contains(refusal, index) {
				t.Errorf("Register refused with %q, want a refusal that names %q", refusal, index)
			}
		}
	}()
	api.Register(http.NewServeMux(), t.Context(), core.Deps{})
}

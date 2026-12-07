package pmdoc_test

import (
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testwait"
)

// historicalIdentityChild marks the copy of this test binary the restart row starts with
// -test.run naming TestHistoricalIdentityHelper alone, which reads the mark and prints the
// identities its own process builds; without the mark that test skips. A copy of this kind runs
// its one named test with or without the package's TestMain, so it starts no copy of its own
// (docs/testing/a-go-test-that-starts-a-copy-of-its-own-test-binary.md).
const historicalIdentityChild = "PMDOC_HISTORICAL_IDENTITY_CHILD"

// historicalIdentityLine opens each line TestHistoricalIdentityHelper prints.
const historicalIdentityLine = "historical identity: "

// historicalProjectionID is a whole projection-only identity as the contract names one
// (HISTORY_PROJECTION_ID_PATTERN in packages/contracts), the pattern the schema of the issue tree
// at a stored version holds a node's id to.
var historicalProjectionID = regexp.MustCompile(contracts.HistoryProjectionIDPattern)

// historicalA1 is document A1, its version 1 and the same bytes stored as version 2; collisions
// is the fixture whose first two blocks save the third block's candidate id and its first suffix,
// and repeated the one that names one saved id on two blocks (pmdoctest).
var (
	historicalA1 = docs.LegacyVersion{
		ArtifactID: uuid.MustParse(pmdoctest.HistoryA1), Number: 1, RefKey: pmdoctest.HistoryA1RefKey, Markdown: pmdoctest.HistoryA1Markdown,
	}
	historicalA1Next = docs.LegacyVersion{
		ArtifactID: historicalA1.ArtifactID, Number: 2, RefKey: historicalA1.RefKey, Markdown: historicalA1.Markdown,
	}
	historicalCollisions = docs.LegacyVersion{
		ArtifactID: uuid.MustParse(pmdoctest.HistoryCollisionsDocument), Number: 1, RefKey: pmdoctest.HistoryCollisionsRefKey, Markdown: pmdoctest.HistoryCollisions,
	}
	historicalRepeated = docs.LegacyVersion{
		ArtifactID: uuid.MustParse(pmdoctest.HistoryRepeatedIDsDocument), Number: 1, RefKey: pmdoctest.HistoryRepeatedIDsRefKey, Markdown: pmdoctest.HistoryRepeatedIDs,
	}
	historicalVersions = []docs.LegacyVersion{historicalA1, historicalA1Next, historicalCollisions, historicalRepeated}
)

// historicalView is the source view of version, through the one factory of historical identities.
func historicalView(t *testing.T, version docs.LegacyVersion) docs.LegacySourceView {
	t.Helper()
	view, err := docs.BuildLegacySourceView(version)
	if err != nil {
		t.Fatalf("build the source view of version %d of %s: %v", version.Number, version.ArtifactID, err)
	}
	return view
}

// historicalIdentities is each block of view, version's source view, as one line: its version,
// its path, its node id and its block id, in the view's order.
func historicalIdentities(version docs.LegacyVersion, view docs.LegacySourceView) []string {
	lines := make([]string, len(view.Blocks))
	for index, block := range view.Blocks {
		lines[index] = fmt.Sprintf("%s@%d %s %s %s", version.ArtifactID, version.Number, block.Path, block.ID, block.BlockID)
	}
	return lines
}

// requireContractIdentity holds each block of view, read from version, to the contract of a
// historical identity. A block whose saved id names it alone is the store's address of that id,
// which the contract's projection grammar refuses. Every other block is a projection-only
// identity the grammar accepts, naming this document, this version and the block's own path,
// holding no `#` and so no store address of any block: it is neither the store's address of its
// own block id nor that of the id its markdown saved, so no write can reach a node through it. A
// block whose version saved no id takes the rule's candidate for its path, or that candidate with
// a suffix. It answers whether each block is projection-only.
func requireContractIdentity(t *testing.T, version docs.LegacyVersion, view docs.LegacySourceView) []bool {
	t.Helper()
	projected := make([]bool, len(view.Blocks))
	for index, block := range view.Blocks {
		projected[index] = historicalProjectionID.MatchString(block.ID)
		if !projected[index] {
			if block.SavedID == "" || block.Repeated || block.ID != refs.BlockAddress(version.RefKey, block.SavedID) {
				t.Errorf("block %s of version %d is %+v: its id is no projection-only identity, so it must be the store address of a saved id that names it alone", block.Path, version.Number, block)
			}
			continue
		}
		named := strings.Split(strings.TrimPrefix(block.ID, contracts.HistoryIdentityRule+":"), ":")
		want := []string{version.ArtifactID.String(), strconv.Itoa(version.Number), "p" + block.Path}
		if !slices.Equal(named, want) {
			t.Errorf("block %s of version %d has the projection-only id %q, which names %v, want %v", block.Path, version.Number, block.ID, named, want)
		}
		if strings.Contains(block.ID, "#") || block.ID == refs.BlockAddress(version.RefKey, block.BlockID) ||
			(block.SavedID != "" && block.ID == refs.BlockAddress(version.RefKey, block.SavedID)) {
			t.Errorf("block %s of version %d has the id %q, which aliases a store address of a block", block.Path, version.Number, block.ID)
		}
		if block.SavedID != "" && !block.Repeated {
			t.Errorf("block %s of version %d saves the id %q that names it alone, yet takes the projection-only id %q", block.Path, version.Number, block.SavedID, block.ID)
		}
		if candidate := contracts.HistoryBlockIDPrefix + block.Path; block.SavedID == "" && block.BlockID != candidate && !strings.HasPrefix(block.BlockID, candidate+"-c") {
			t.Errorf("block %s of version %d saves no id and takes the block id %q, want %q or it with a suffix", block.Path, version.Number, block.BlockID, candidate)
		}
	}
	return projected
}

// A stored version's block has one identity, which the version's document, its number and the
// block's path in its whole parse decide, and the issue tree's contract reads it whole. A block
// whose saved id names it alone answers the store's address of that id, and every other block a
// projection-only identity the contract's grammar accepts and no store address aliases, so a read
// of an old version never names a node a write could reach. The rows hold that to each case the
// factory must keep: a second read, a read by another process, two blocks of the same words, the
// same bytes stored as the next version, a version that saves the candidate a block would take, and
// one that saves one id on two blocks.
func TestHistoricalIdentityUsesVersionAndPath(t *testing.T) {
	t.Parallel()

	t.Run("repeat", func(t *testing.T) {
		t.Parallel()
		for _, version := range historicalVersions {
			first := historicalView(t, version)
			requireContractIdentity(t, version, first)
			if again := historicalView(t, version); !reflect.DeepEqual(again, first) {
				t.Fatalf("a second read of version %d of %s = %+v, want the first, %+v", version.Number, version.ArtifactID, again, first)
			}
		}
	})

	t.Run("restart", func(t *testing.T) {
		t.Parallel()
		var want []string
		for _, version := range historicalVersions {
			view := historicalView(t, version)
			requireContractIdentity(t, version, view)
			want = append(want, historicalIdentities(version, view)...)
		}
		// The child's -timeout is 0: it builds four small views, and the binary's own deadline,
		// which RunChild's wait ends at, is the hang guard.
		stdout, stderr, err := testwait.RunChild(t, os.Args[0], 0, "^TestHistoricalIdentityHelper$", historicalIdentityChild+"=1")
		if err != nil {
			t.Fatalf("the child process failed: %v\n%s%s", err, stdout, stderr)
		}
		var got []string
		for line := range strings.SplitSeq(stdout, "\n") {
			if identity, printed := strings.CutPrefix(line, historicalIdentityLine); printed {
				got = append(got, identity)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("another process answers the identities\n%s\nwant this process's\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})

	t.Run("equal words", func(t *testing.T) {
		t.Parallel()
		view := historicalView(t, historicalA1)
		projected := requireContractIdentity(t, historicalA1, view)
		second, third := view.Blocks[2], view.Blocks[4]
		if words := view.Markdown[second.Typed.From:second.Typed.To]; words != view.Markdown[third.Typed.From:third.Typed.To] {
			t.Fatalf("blocks %s and %s of A1 hold %q and %q, want the same words", second.Path, third.Path, words, view.Markdown[third.Typed.From:third.Typed.To])
		}
		if !projected[2] || !projected[4] || second.ID == third.ID || second.BlockID == third.BlockID {
			t.Fatalf("the two requirements of the same words answer %q %q and %q %q, want two projection-only identities of their own", second.ID, second.BlockID, third.ID, third.BlockID)
		}
	})

	t.Run("same bytes next version", func(t *testing.T) {
		t.Parallel()
		first, next := historicalView(t, historicalA1), historicalView(t, historicalA1Next)
		projected := requireContractIdentity(t, historicalA1, first)
		requireContractIdentity(t, historicalA1Next, next)
		for index, block := range first.Blocks {
			later := next.Blocks[index]
			if later.Path != block.Path || later.BlockID != block.BlockID {
				t.Errorf("block %s of version 1 is %+v in version 2, want its path and block id", block.Path, later)
			}
			if projected[index] == (later.ID == block.ID) {
				t.Errorf("block %s answers %q in version 1 and %q in version 2: a store address stays and a projection-only identity names its version", block.Path, block.ID, later.ID)
			}
		}
	})

	t.Run("candidate collision", func(t *testing.T) {
		t.Parallel()
		view := historicalView(t, historicalCollisions)
		projected := requireContractIdentity(t, historicalCollisions, view)
		if projected[0] || projected[2] {
			t.Errorf("the blocks saving the candidates %q and %q answer %q and %q, want the store addresses of their saved ids", view.Blocks[0].SavedID, view.Blocks[2].SavedID, view.Blocks[0].ID, view.Blocks[2].ID)
		}
		unnamed := view.Blocks[4]
		if want := contracts.HistoryIdentityRule + ":" + historicalCollisions.ArtifactID.String() + ":1:p2"; !projected[4] || unnamed.ID != want || unnamed.BlockID != contracts.HistoryBlockIDPrefix+"2-c2" {
			t.Fatalf("the unnamed block 2 answers %q %q, want %q, whatever suffix its block id takes, and the block id %q", unnamed.ID, unnamed.BlockID, want, contracts.HistoryBlockIDPrefix+"2-c2")
		}
	})

	t.Run("duplicate saved ids", func(t *testing.T) {
		t.Parallel()
		view := historicalView(t, historicalRepeated)
		projected := requireContractIdentity(t, historicalRepeated, view)
		address := refs.BlockAddress(historicalRepeated.RefKey, contracts.HistoryBlockIDPrefix+"2")
		for index, block := range view.Blocks {
			if block.ID == address {
				t.Errorf("block %s answers the store address %q of an id two blocks save", block.Path, address)
			}
			if block.SavedID != "" && (!block.Repeated || !projected[index] || block.BlockID != block.SavedID) {
				t.Errorf("block %s, saving the id two blocks save, answers %+v: want its raw id kept as its block id and a projection-only identity", block.Path, block)
			}
		}
		if third := view.Blocks[4]; third.BlockID != contracts.HistoryBlockIDPrefix+"2-c1" {
			t.Errorf("the unnamed block 2 takes the block id %q, want the first suffix past the repeated id", third.BlockID)
		}
	})
}

// TestHistoricalIdentityHelper is the process the restart row starts: it builds each version's
// view in this process and prints its identities (historicalIdentities), one line each, and skips
// in any run that does not set historicalIdentityChild.
func TestHistoricalIdentityHelper(t *testing.T) {
	if os.Getenv(historicalIdentityChild) == "" {
		t.Skip("the child process the restart row of TestHistoricalIdentityUsesVersionAndPath starts")
	}
	for _, version := range historicalVersions {
		for _, identity := range historicalIdentities(version, historicalView(t, version)) {
			fmt.Println(historicalIdentityLine + identity)
		}
	}
}

package docs

import (
	"context"
	"errors"
	"maps"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type stoppableCodec struct {
	doctext.Codec
	stopped atomic.Pointer[error]
}

func (c *stoppableCodec) now() doctext.Codec {
	if err := c.stopped.Load(); err != nil {
		return doctexttest.Failing(*err)
	}
	return c.Codec
}

func (c *stoppableCodec) Read(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
	return c.now().Read(ctx, pieces)
}

func (c *stoppableCodec) Write(ctx context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
	return c.now().Write(ctx, runs)
}

func TestACodecWithoutAnAnswerStoresNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stored := versions.Stored{Text: "- [x] A task.\n\n:::plan_task{#t1 serves=\"none\"}\nOne.\n:::\n"}
	newer := versions.Stored{Text: stored.Text, SchemaVersion: pmdoc.SchemaVersion() + 1}
	for _, cause := range []error{doctext.ErrLimit, doctext.ErrUnavailable} {
		failing := doctexttest.Failing(cause)
		for name, read := range map[string]func() error{
			"a version's document": func() error {
				_, err := ReadStoredVersion(ctx, failing, "document", stored)
				return err
			},
			"a version's typed blocks": func() error {
				_, _, err := VersionBlocks(ctx, failing, "document", stored)
				return err
			},
			"all blocks of a version": func() error {
				_, _, err := VersionRenderingBlocks(ctx, failing, "document", stored)
				return err
			},
		} {
			err := read()
			if !errors.Is(err, ErrServiceUnavailable) || !errors.Is(err, cause) || errors.Is(err, pmdoc.ErrSchema) {
				t.Errorf("a read of %s where the codec answers %q ends in %v, want ErrServiceUnavailable around it and no refusal of the text", name, cause, err)
			}
		}
		for name, ask := range map[string]func() error{
			"the admission of a version of a newer schema": func() error { return newer.AdmitWith(ctx, failing) },
			"whether a version reads back": func() error {
				_, err := versionReadsBack(ctx, failing, stored)
				return err
			},
			"whether a version holds a text": func() error {
				_, err := versionHolds(ctx, failing, stored, "Another text.\n")
				return err
			},
			"whether two documents have one writing": func() error {
				_, err := provedByItsText(ctx, failing, true, stored.Text, &pmdoc.Node{Type: "doc"})
				return err
			},
			"whether a write grows a document past its limit": func() error {
				return refuseGrowth(growth{
					before: "One.\n", after: stored.Text, count: storedSize(ctx, failing), serverState: func() bool { return false },
				})
			},
		} {
			if err := ask(); !errors.Is(err, cause) || errors.Is(err, pmdoc.ErrSchema) || errors.Is(err, ErrDocumentTooLarge) {
				t.Errorf("%s, where the codec answers %q, ends in %v, want that error and no refusal", name, cause, err)
			}
		}
		service := &Service{codec: failing}
		if counted, err := service.countTaskProgress(ctx, []taskProgressIssue{{key: "PRJ-1", markdown: stored.Text}}); err != nil || len(counted) != 0 {
			t.Errorf("the count of an issue's tasks, where the codec answers %q, records %+v, %v; want the issue left owed", cause, counted, err)
		}
	}
}

func TestACodecWithoutAnAnswerLeavesAnApprovalAndItsVersionAlone(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	codec := &stoppableCodec{Codec: doctext.Go()}
	service.codec, service.settle = codec, time.Hour
	seedServiceText(t, service, artifactID, "# Spec\n\nThe first words.\n")
	settleCurrentGeneration(t, service, artifactID)
	approved := latestVersionNumber(t, service, artifactID)
	approveStoredVersion(t, service.store, artifactID, approved, "alice")
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "first words", With: "other words"}},
		model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
		t.Fatalf("edit the approved document: %v", err)
	}
	settled := func() map[string]int {
		reviews, approvals := carriedReviews(t, service.store, artifactID)
		return map[string]int{"newest version": latestVersionNumber(t, service, artifactID), "reviews": reviews, "approvals carried": approvals}
	}

	cause := error(doctext.ErrUnavailable)
	codec.stopped.Store(&cause)
	before := settled()
	settleCurrentGeneration(t, service, artifactID)
	if after := settled(); !maps.Equal(after, before) {
		t.Fatalf("a settlement whose approval check got no answer moved the document from %v to %v, want nothing written", before, after)
	}

	codec.stopped.Store(nil)
	settleCurrentGeneration(t, service, artifactID)
	if after := settled(); after["newest version"] != approved+1 {
		t.Fatalf("the settlement after the codec came back left the document at %v, want version %d", after, approved+1)
	}
}

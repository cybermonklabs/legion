//go:build engineparity

package docs

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strings"
	"syscall"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var parityControlledErrors = map[string]error{}

type parityControlledRefusal struct {
	Classes []string `json:"classes,omitempty"`
	Types   []string `json:"types,omitempty"`
	Message string   `json:"message"`
	Panic   bool     `json:"panic,omitempty"`
}

type parityControlledAnswer struct {
	Tree    json.RawMessage          `json:"tree,omitempty"`
	Value   any                      `json:"value,omitempty"`
	Refusal *parityControlledRefusal `json:"refusal,omitempty"`
}

type parityControlledInput struct {
	ID string  `json:"id"`
	MD *string `json:"md"`
}

type parityControlledRecord struct {
	ID              string                  `json:"id"`
	RebuildTree     *parityControlledAnswer `json:"rebuild_tree,omitempty"`
	RebuildMarkdown *parityControlledAnswer `json:"rebuild_markdown,omitempty"`
	ApprovalCarry   *parityControlledAnswer `json:"approval_carry,omitempty"`
}

func parityControlledTry(call func() error) (refusal *parityControlledRefusal) {
	defer func() {
		if recovered := recover(); recovered != nil {
			refusal = &parityControlledRefusal{Message: fmt.Sprint(recovered), Panic: true}
		}
	}()
	if err := call(); err != nil {
		refusal = &parityControlledRefusal{Message: err.Error()}
		for name, sentinel := range parityControlledErrors {
			if errors.Is(err, sentinel) {
				refusal.Classes = append(refusal.Classes, name)
			}
		}
		sort.Strings(refusal.Classes)
		for wrapped := err; wrapped != nil; wrapped = errors.Unwrap(wrapped) {
			refusal.Types = append(refusal.Types, fmt.Sprintf("%T", wrapped))
		}
	}
	return refusal
}

func parityControlledOf(t *testing.T, input parityControlledInput) parityControlledRecord {
	record := parityControlledRecord{ID: input.ID}
	if input.MD == nil {
		return record
	}
	lower := strings.ToLower(*input.MD)
	if !strings.Contains(lower, "data-proof") && !strings.Contains(lower, "data-dispatch") {
		return record
	}
	// Each row gets a database clone: no input's history can affect another's answer.
	t.Run("controlled", func(t *testing.T) {
		database := storetest.Open(t)
		ctx := context.Background()
		artifactID := createDocument(t, database, "Seed.\n")
		if _, err := database.Pool.Exec(ctx, `update artifact_versions set markdown = $2, renderer_version = null where artifact_id = $1 and number = 1`, artifactID, *input.MD); err != nil {
			t.Fatal(err)
		}
		service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: stagedAhead, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		defer func() {
			if err := service.Shutdown(ctx); err != nil {
				t.Error(err)
			}
		}()
		resetIDs := func() {
			minted := 0
			pmdoc.SetBlockIDGenerator(func() string { minted++; return fmt.Sprintf("parity-minted-%06d", minted) })
		}
		record.RebuildTree, record.RebuildMarkdown = &parityControlledAnswer{}, &parityControlledAnswer{}
		resetIDs()
		refusal := parityControlledTry(func() error {
			// The stored-history refusal makes the real rebuild door reachable without a large history.
			if _, err := database.Pool.Exec(ctx, `insert into doc_updates (artifact_id, version, update, content_changed) values ($1, 1, $2, true)`, artifactID, refusedDeleteRangeUpdate(7, 1<<53, 2)); err != nil {
				return err
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if _, _, err := service.RebuildDocument(joined, artifactID, nil, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				return err
			}
			if err := ledger.Commit(ctx); err != nil {
				return err
			}
			loaded, err := NewPgVersioned(database).Load(ctx, artifactID)
			if err != nil {
				return err
			}
			doc := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
				return err
			}
			tree, err := treeOf(doc)
			if err != nil {
				return err
			}
			if record.RebuildTree.Tree, err = tree.JSON(); err != nil {
				return err
			}
			markdown, err := renderTree(tree)
			if err != nil {
				return err
			}
			record.RebuildMarkdown.Value = markdown
			return nil
		})
		if refusal != nil {
			record.RebuildTree = &parityControlledAnswer{Refusal: refusal}
			record.RebuildMarkdown = &parityControlledAnswer{Refusal: refusal}
		}
		// Carry starts from the same legacy version, not from the rebuild's history.
		approveStoredVersion(t, database, artifactID, 1, "alice")
		resetIDs()
		record.ApprovalCarry = &parityControlledAnswer{}
		refusal = parityControlledTry(func() error {
			tree, err := parseInput(*input.MD)
			if err != nil {
				return err
			}
			markdown, _, err := renderTreeWithOffsets(tree)
			if err != nil {
				return err
			}
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			version, err := ledger.QueueVersion(joined, artifactID, markdown, []model.Actor{{Kind: "user", ID: "alice"}}, nil)
			if err != nil {
				return err
			}
			if err := CarryUploadedApproval(joined, tx, service.events, formKept, artifactID, version.Number, markdown, nil, testOrigins); err != nil {
				return err
			}
			if err := ledger.Commit(ctx); err != nil {
				return err
			}
			answer := struct {
				Carried bool   `json:"carried"`
				State   string `json:"state,omitempty"`
				Kind    string `json:"kind,omitempty"`
				Origin  *int   `json:"origin,omitempty"`
			}{}
			err = database.Pool.QueryRow(ctx, `select state, kind, carries_version from artifact_reviews where artifact_id = $1 and version = $2`, artifactID, version.Number).Scan(&answer.State, &answer.Kind, &answer.Origin)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			answer.Carried = err == nil
			record.ApprovalCarry.Value = answer
			return nil
		})
		if refusal != nil {
			record.ApprovalCarry = &parityControlledAnswer{Refusal: refusal}
		}
	})
	return record
}

func parityControlledDump(t *testing.T, inPath, outPath string) error {
	in, err := os.Open(inPath)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer out.Close()
	writer := bufio.NewWriter(out)
	encoder := json.NewEncoder(writer)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 1<<20), 1<<30)
	line := 0
	for scanner.Scan() {
		line++
		if strings.TrimSpace(scanner.Text()) == "" {
			continue
		}
		var input parityControlledInput
		if json.Unmarshal(scanner.Bytes(), &input) != nil {
			return fmt.Errorf("input line %d is no JSON object", line)
		}
		record := parityControlledOf(t, input)
		if t.Failed() {
			return fmt.Errorf("input line %d: controlled caller failed", line)
		}
		if err := encoder.Encode(record); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return writer.Flush()
}

func parityControlledUsage() string {
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	held := pmdoc.EngineParityReleaseChunkCaches()
	return fmt.Sprintf(`{"cpu":%d,"rss":%d,"held":%d}`, (usage.Utime.Nano()+usage.Stime.Nano())/1000, int64(usage.Maxrss)*1024, held)
}

func TestEngineParityControlledDocs(t *testing.T) {
	if os.Getenv("ENGINE_PARITY_SERVE") != "1" && os.Getenv("ENGINE_PARITY_INPUT") == "" {
		t.Skip("the parity driver supplies input and output paths")
	}
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" {
		t.Fatal("the controlled callers require their own test database server")
	}
	if os.Getenv("ENGINE_PARITY_SERVE") == "1" {
		fmt.Printf("engine-parity-ready %s\n", parityControlledUsage())
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			var request struct{ In, Out string }
			if json.Unmarshal(scanner.Bytes(), &request) != nil {
				t.Fatal("request is no JSON object")
			}
			if err := parityControlledDump(t, request.In, request.Out); err != nil {
				t.Fatal(err)
			}
			fmt.Printf("engine-parity-done %s\n", parityControlledUsage())
		}
		if err := scanner.Err(); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := parityControlledDump(t, os.Getenv("ENGINE_PARITY_INPUT"), os.Getenv("ENGINE_PARITY_OUT")); err != nil {
		t.Fatal(err)
	}
}

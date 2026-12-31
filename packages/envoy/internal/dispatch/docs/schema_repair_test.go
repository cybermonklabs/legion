package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func newSchemaRepairService(database *store.Store) *Service {
	return New(Deps{
		Store:   database,
		Events:  events.NewBroker(),
		Origins: testOrigins,
		Settle:  20 * time.Millisecond,
	})
}

// If this test fails because it is brittle, delete it.
func TestAStoredRefusalOfAnAttributesValueIsLoggedWithoutTheValue(t *testing.T) {
	t.Parallel()
	const address = "person-7@example.com"
	logs, logger := testLogger(slog.LevelInfo)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(transaction *crdt.Transaction) {
		ask := crdt.NewYXmlElement("ask")
		fragment.InsertElement(transaction, 0, ask)
		ask.SetAttributeValue(transaction, "answered_at", address)
		paragraph := crdt.NewYXmlElement("paragraph")
		ask.InsertElement(transaction, 0, paragraph)
		question := crdt.NewYXmlText()
		paragraph.InsertText(transaction, 0, question)
		question.Insert(transaction, 0, "Which one?", nil)
	})
	stored := NewPgVersioned(database)
	stored.logger = logger
	if _, err := stored.AppendUpdate(context.Background(), artifactID, crdt.EncodeStateAsUpdateV1(doc, nil)); err != nil {
		t.Fatalf("store the ask answered at an address: %v", err)
	}
	service := newTestServiceOnTo(t, database, logger)
	service.settle = time.Hour
	if _, err := service.Text(context.Background(), artifactID); !errors.Is(err, ErrDocOutsideSchema) || !strings.Contains(err.Error(), address) {
		t.Fatalf("read the ask answered at an address: %v, want ErrDocOutsideSchema quoting the value", err)
	}
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the ask answered at an address: %v", err)
	}
	if lines := logs.Lines(""); strings.Contains(lines, address) {
		t.Errorf("a log line holds the document's attribute value:\n%s", lines)
	}
	if lines, want := logs.Lines("room="+artifactID), fmt.Sprintf("error=%q", ErrDocSchema.Error()); !strings.Contains(lines, want) {
		t.Errorf("the document's log has no refusal class %s:\n%s", want, lines)
	}
}

func TestARefusalOfAnAskOrACheckIsLoggedByItsClassWithoutItsText(t *testing.T) {
	t.Parallel()
	const address = "person-7@example.com"
	question := "Should " + address + " review it?"
	broken := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{
		Type:  "ask",
		Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("a1")},
		Children: []*pmdoc.Node{
			{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: question}}},
			{Type: "code_block", Children: []*pmdoc.Node{{Type: "text", Text: "x"}}},
		},
	}}}
	reason := validateStoredAskBlocks(broken)
	if reason == nil {
		t.Fatal("an ask holding a code block after its question breaks no content rule")
	}
	check := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{
		Type:  "check",
		Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("c1"), Block: pmdoc.BlockValues{"ci_check": address, "run": "go test ./..."}},
	}}}
	refusals := []struct {
		name  string
		err   error
		class string
	}{
		{"an ask block breaking its content rule", &ErrInvalidAskBlock{Reason: reason}, "the write would leave an ask block unreadable"},
		{"an ask block carrying the question otherwise", compareAskBlockText(askBlock{question: question}, AskBlockText{Question: "Should we review it?"}), "the ask block cannot carry the text unchanged"},
		{"a check block whose ci_check breaks a rule", refuseCICheckText(introducedCIChecks(checkBlockNodes(check), nil)), "the write leaves a check block whose ci_check breaks a rule"},
	}
	logs := &logtest.Recorder{}
	logger := slog.New(logs)
	want := map[string]string{}
	for _, refusal := range refusals {
		if refusal.err == nil || !strings.Contains(refusal.err.Error(), address) {
			t.Fatalf("%s: %v, want a refusal quoting the address", refusal.name, refusal.err)
		}
		for _, wrapped := range []struct {
			how string
			err error
		}{
			{"bare", refusal.err},
			{"wrapped with %w", fmt.Errorf("sweep the ask blocks of a closed issue: %w", refusal.err)},
		} {
			line := refusal.name + ", " + wrapped.how
			if got := RefusalClass(wrapped.err); got != refusal.class {
				t.Errorf("%s: RefusalClass = %q, want %q", line, got, refusal.class)
			}
			want[line] = refusal.class
			logger.Warn(line, "error", LoggedError(wrapped.err))
		}
	}
	const unclassed = "an error of the store that quotes a document's address"
	want[unclassed] = "read the blocks of ACME-1/{slug}: connection reset"
	logger.Warn(unclassed, "error", LoggedError(errors.New("read the blocks of ACME-1/quillwort-plan: connection reset")))
	got := map[string]string{}
	for _, record := range logs.Records() {
		record.Attrs(func(attribute slog.Attr) bool {
			if strings.Contains(attribute.Value.String(), address) {
				t.Errorf("the line %q holds refusal text in %s: %q", record.Message, attribute.Key, attribute.Value.String())
			}
			if attribute.Key == "error" {
				got[record.Message] = attribute.Value.String()
			}
			return true
		})
	}
	if !maps.Equal(got, want) {
		t.Errorf("the lines name their refusals as %v, want %v", got, want)
	}
}

func TestLoggedFaultKeepsOnlyFixedClassesAndDatabaseMetadata(t *testing.T) {
	t.Parallel()
	const address = "person-7@example.com"
	for _, test := range []struct {
		name   string
		err    error
		fields map[string]string
		types  []string
	}{
		{
			name:   "the most particular room sentinel",
			err:    fmt.Errorf("load %s: %w", address, ErrRoomBehindHead),
			fields: map[string]string{"sentinel": ErrRoomBehindHead.Error()},
			types:  []string{"*fmt.wrapError", "*fmt.wrapError", "*errors.errorString"},
		},
		{
			name:   "joined size sentinels with identical words",
			err:    errors.Join(ErrDocumentTooLarge, pmdoc.ErrTooManyElements),
			fields: map[string]string{"sentinel": "document too large to store"},
			types:  []string{"*errors.joinError", "*errors.errorString", "*errors.errorString"},
		},
		{
			name: "database fields without row detail",
			err: fmt.Errorf("store %s: %w", address, &pgconn.PgError{
				Code: pgerrcode.UniqueViolation, ConstraintName: "document_versions_pkey",
				Message: "cannot store " + address, Detail: "the row holds " + address,
			}),
			fields: map[string]string{"sqlstate": pgerrcode.UniqueViolation, "constraint": "document_versions_pkey"},
			types:  []string{"*fmt.wrapError", "*pgconn.PgError"},
		},
		{
			name: "a bare 57014, as an operator's cancel or a statement's bound ends a load",
			err: fmt.Errorf("load %s: %w", address, &pgconn.PgError{
				Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request",
			}),
			fields: map[string]string{"sqlstate": pgerrcode.QueryCanceled},
			types:  []string{"*fmt.wrapError", "*pgconn.PgError"},
		},
		{
			name: "a 57014 marked with context.Canceled, as a docs reader returns a client's close",
			err: errors.Join(context.Canceled, &pgconn.PgError{
				Code: pgerrcode.QueryCanceled, Message: "canceling statement due to user request",
			}),
			fields: map[string]string{"sentinel": context.Canceled.Error(), "sqlstate": pgerrcode.QueryCanceled},
			types:  []string{"*errors.joinError", "*errors.errorString", "*pgconn.PgError"},
		},
		{
			name:   "a wrapped typed ask refusal",
			err:    fmt.Errorf("settle the ask: %w", &ErrInvalidAskBlock{Reason: fmt.Errorf("the question names %s", address)}),
			fields: map[string]string{"refusal": "the write would leave an ask block unreadable"},
			types:  []string{"*fmt.wrapError", "*docs.ErrInvalidAskBlock", "*errors.errorString"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			logs := &logtest.Recorder{}
			slog.New(logs).Error("handler fault", "error", LoggedFault(test.err))
			records := logs.Records()
			if len(records) != 1 {
				t.Fatalf("logged %d records, want one", len(records))
			}
			fields := map[string]string{}
			var types []string
			records[0].Attrs(func(attribute slog.Attr) bool {
				if attribute.Key != "error" || attribute.Value.Kind() != slog.KindGroup {
					t.Errorf("fault attribute = %s, want the structured error group", attribute)
					return true
				}
				for _, field := range attribute.Value.Group() {
					if strings.Contains(field.Value.String(), address) {
						t.Errorf("fault field %s holds document text: %s", field.Key, field.Value)
					}
					if field.Key == "types" {
						types, _ = field.Value.Any().([]string)
					} else {
						fields[field.Key] = field.Value.String()
					}
				}
				return true
			})
			if !maps.Equal(fields, test.fields) {
				t.Errorf("fault fields = %v, want %v", fields, test.fields)
			}
			if !slices.Equal(types, test.types) {
				t.Errorf("fault types = %v, want %v", types, test.types)
			}
		})
	}
}

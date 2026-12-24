package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

type Reader struct {
	ctx      context.Context
	q        store.Queryer
	kind, id string
	origins  text.Origins
	writer   model.Actor

	source *sourceReads
	items  map[prefixKey]string
}

type sourceReads struct {
	issues    map[string]bool
	questions map[string]text.Ref
	asked     bool
	pending   *PendingDocument
}

type prefixKey struct {
	kind   string
	scope  Scope
	prefix string
}

func NewReader(ctx context.Context, q store.Queryer, writer model.Actor, fromKind, fromID string, origins text.Origins) *Reader {
	return &Reader{ctx: ctx, q: q, writer: writer, kind: fromKind, id: fromID, origins: origins, source: &sourceReads{}}
}

func NewReaderInScope(ctx context.Context, q store.Queryer, writer model.Actor, fromKind, fromID string, origins text.Origins, document *PendingDocument) *Reader {
	reader := NewReader(ctx, q, writer, fromKind, fromID, origins)
	reader.source.pending = document
	return reader
}

func (r *Reader) Origins() text.Origins {
	return r.origins
}

func (r *Reader) writtenBy(writer model.Actor) *Reader {
	return &Reader{ctx: r.ctx, q: r.q, writer: writer, kind: r.kind, id: r.id, origins: r.origins, source: r.source}
}

func writerOf(raw []byte) (model.Actor, error) {
	var writer model.Actor
	if raw == nil {
		return writer, nil
	}
	if err := json.Unmarshal(raw, &writer); err != nil {
		return model.Actor{}, fmt.Errorf("decode the writer: %w", err)
	}
	return writer, nil
}

func (r *Reader) Mentions(body string) []text.Located {
	located, err := mentions.Mentions(body, r.origins, r)
	if err != nil {
		r.failed("resolve the references of a text", err)
		located = text.ExtractAt(body, r.origins)
	}
	return r.indexed(body, located)
}

func (r *Reader) indexed(body string, located []text.Located) []text.Located {
	if r.kind == "artifact" {
		located = DocumentIndexed(body, located)
	}
	return text.Indexed(located)
}

// DocumentIndexed is the mentions of a document's markdown that its index holds: located, less
// each written inside the `selected` or `answer` value of an ask block's opening line
// (pmdoc.AnswerAttributeSpans). Those two values are a copy of a person's answer that a version
// written while a build that kept an answered ask's words in its opener served keeps, and the ask
// is that answer's one source (AskIndexedText), so the document reads no reference in either.
//
// Reader.Mentions and Reader.CollectMentions of a document source answer it, and the seed, which
// writes a document's edges itself, reads the same through Mentions (cmd/dispatch-seed). It costs
// the block scan of the markdown only where the markdown holds a `:::` line, which opens an ask
// block, and an `answer=` or a `selected=`, which an opener needs to record a range.
func DocumentIndexed(markdown string, located []text.Located) []text.Located {
	if len(located) == 0 || !strings.Contains(markdown, ":::") ||
		!strings.Contains(markdown, "answer=") && !strings.Contains(markdown, "selected=") {
		return located
	}
	spans := pmdoc.AnswerAttributeSpans(markdown)
	if len(spans) == 0 {
		return located
	}
	kept := make([]text.Located, 0, len(located))
	for _, mention := range located {
		if !inAnswerSpan(spans, mention.Offset) {
			kept = append(kept, mention)
		}
	}
	return kept
}

// inAnswerSpan reports whether offset falls in one of spans, which AnswerAttributeSpans wrote in
// byte order: the mention starting there was written inside an ask opener's answer attribute.
func inAnswerSpan(spans []pmdoc.AnswerSpan, offset int) bool {
	_, found := slices.BinarySearchFunc(spans, offset, func(span pmdoc.AnswerSpan, offset int) int {
		switch {
		case span.End <= offset:
			return -1
		case span.Start > offset:
			return 1
		}
		return 0
	})
	return found
}

// CollectMentions is the mentions of body an index holds, as Mentions answers them, from scan, a
// scan of body's blocks that resolves through the resolver it is given. Every bare issue key the
// scan meets is read in one issue read; a scan that answers false is answered as it is.
func (r *Reader) CollectMentions(body string, scan func(mentions.Resolver) ([]text.Located, bool)) ([]text.Located, bool) {
	candidates := &issueCandidates{Reader: r}
	located, ok := scan(candidates)
	if !ok {
		return located, false
	}
	if len(candidates.keys) == 0 {
		return r.indexed(body, located), true
	}
	keys := make([]string, 0, len(candidates.keys))
	for key := range candidates.keys {
		keys = append(keys, key)
	}
	found, _ := r.Issues(keys)
	all := true
	if r.source.issues == nil {
		r.source.issues = make(map[string]bool, len(keys))
	}
	for _, key := range keys {
		// Cache a failed lookup as unresolved too: a retry here would send a
		// second issue read inside an already failed transaction.
		r.source.issues[key] = found[key]
		all = all && found[key]
	}
	if !all {
		if located, ok = scan(r); !ok {
			return located, false
		}
	}
	return r.indexed(body, located), true
}

type issueCandidates struct {
	*Reader
	keys map[string]bool
}

func (r *issueCandidates) Issues(keys []string) (map[string]bool, error) {
	if r.keys == nil {
		r.keys = make(map[string]bool, len(keys))
	}
	for _, key := range keys {
		r.keys[key] = true
	}
	return r.keys, nil
}

func (r *Reader) Issues(keys []string) (map[string]bool, error) {
	source := r.source
	unknown := make([]string, 0, len(keys))
	for _, key := range keys {
		if _, known := source.issues[key]; !known {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		found, err := resolveIssueTargets(r.ctx, r.q, unknown)
		if err != nil {
			r.failed("read the issues a text writes bare", err)
			return nil, nil
		}
		if source.issues == nil {
			source.issues = make(map[string]bool, len(unknown))
		}
		for _, key := range unknown {
			_, exists := found[key]
			source.issues[key] = exists
		}
	}
	answer := make(map[string]bool, len(keys))
	for _, key := range keys {
		answer[key] = source.issues[key]
	}
	return answer, nil
}

func (r *Reader) Questions() (map[string]text.Ref, error) {
	source := r.source
	if source.asked {
		return source.questions, nil
	}
	source.asked = true
	document, err := r.scope()
	if err != nil {
		r.failed("read the document a text belongs to", err)
		return nil, nil
	}
	if document == "" {
		return nil, nil
	}
	questions, err := questionMap(r.ctx, r.q, nil, document, defaultQuestionBlocksCache)
	if err != nil {
		r.failed("read the question blocks a text's `#id` names", err)
		return nil, nil
	}
	source.questions = questions.Questions
	return source.questions, nil
}

func (r *Reader) scope() (string, error) {
	if pending := r.source.pending; pending != nil {
		return pending.Scope(r.ctx, r.q)
	}
	scope, err := scopeOf(r.ctx, r.q, nil, r.kind, r.id)
	return scope.Document, err
}

func (r *Reader) Items(prefixes []mentions.Prefix) (map[int]string, error) {
	resolved := make(map[int]string, len(prefixes))
	for index, prefix := range prefixes {
		kind, scope, id, ok := PrefixScope(prefix)
		if !ok {
			continue
		}
		key := prefixKey{kind: kind, scope: scope, prefix: id}
		whole, known := r.items[key]
		if !known {
			var err error
			if whole, err = r.resolveItem(key); err != nil {
				r.failed("resolve the short ids a text writes", err)
				return resolved, nil
			}
			if r.items == nil {
				r.items = make(map[prefixKey]string, len(prefixes))
			}
			r.items[key] = whole
		}
		if whole != "" {
			resolved[index] = whole
		}
	}
	return resolved, nil
}

func (r *Reader) resolveItem(key prefixKey) (string, error) {
	found, err := readPrefixCandidates(r.ctx, r.q, r.writer, key.kind, key.scope, key.prefix, Viewer{Projects: *model.ServerViewer})
	if err != nil {
		return "", err
	}
	if candidate, ok := pickPrefixCandidate(key.kind, key.prefix, found); ok {
		return candidate.ID, nil
	}
	return "", nil
}

func PrefixScope(prefix mentions.Prefix) (kind string, scope Scope, id string, ok bool) {
	ref := prefix.Ref
	if prefix.Block {
		if ref.Item != "" {
			return "", Scope{}, "", false
		}
		document := ref
		document.Kind, document.Block, document.Pin = "artifact", "", 0
		return "block", Scope{Document: text.TargetID(document), Version: ref.Pin}, ref.Block, true
	}
	kind = ref.Kind
	if kind == "block" {
		kind = ref.Item
	}
	switch {
	case ref.IssueKey != "":
		return kind, Scope{IssueKey: ref.IssueKey}, ref.ID, true
	case ref.Project != "" && ref.Document != "":
		document := text.Ref{Kind: "artifact", Project: ref.Project, ID: ref.Document}
		return kind, Scope{Document: text.TargetID(document)}, ref.ID, true
	}
	return "", Scope{}, "", false
}

func (r *Reader) failed(what string, err error) {
	slog.Error("dispatch: could not "+what+"; it is indexed as it is written",
		"kind", r.kind, "id", r.id, "error", err)
}

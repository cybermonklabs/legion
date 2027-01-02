package refs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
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
	questions mentions.Questions
	asked     bool
	texts     *doctext.Texts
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

// ReadingWith is r for a source whose text texts reads (Reader.Read).
func (r *Reader) ReadingWith(texts *doctext.Texts) *Reader {
	r.source.texts = texts
	return r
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
	if r.kind == "artifact" {
		located = DocumentIndexed(body, located)
	}
	return text.Indexed(located)
}

// Read is the references that the index of a source holds of its text body, or of a part of it. Its
// error is that of the code that reads the text, so the caller stores nothing.
func (r *Reader) Read(body string) ([]text.Located, error) {
	located, err := mentions.MentionsByCode(body, r.origins, r, r.source.texts.Code(r.ctx, body))
	if err == nil && r.kind == "artifact" && writesAnswers(body, located) {
		var places []doctext.Places
		if places, err = r.source.texts.Places(r.ctx, doctext.Whole, body); err == nil {
			located = outsideAnswers(located, places[0].Answers)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("read the references of %s %s: %w", r.kind, r.id, err)
	}
	return text.Indexed(located), nil
}

// DocumentIndexed is the mentions of a document's markdown that its index holds: located, less
// each written inside the `selected` or `answer` value of an ask block's opening line
// (pmdoc.AnswerAttributeSpans). Those two values are a copy of a person's answer that a version
// written while a build that kept an answered ask's words in its opener served keeps, and the ask
// is that answer's one source (AskIndexedText), so the document reads no reference in either.
//
// Reader.Mentions of a document source answers it, Reader.Read with the answers that the codec finds,
// and the seed, which writes a document's edges
// itself, reads the same through it (cmd/dispatch-seed). It costs the block scan of the markdown
// only where the markdown holds a `:::` line, which opens an ask block, and an `answer=` or a
// `selected=`, which an opener needs to record a range.
func DocumentIndexed(markdown string, located []text.Located) []text.Located {
	if !writesAnswers(markdown, located) {
		return located
	}
	return outsideAnswers(located, pmdoc.AnswerAttributeSpans(markdown))
}

func writesAnswers(markdown string, located []text.Located) bool {
	return len(located) > 0 && strings.Contains(markdown, ":::") &&
		(strings.Contains(markdown, "answer=") || strings.Contains(markdown, "selected="))
}

func outsideAnswers(located []text.Located, spans []pmdoc.AnswerSpan) []text.Located {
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

func (r *Reader) Issues(keys []string) (map[string]bool, error) {
	source := r.source
	unknown := make([]string, 0, len(keys))
	for _, key := range keys {
		if _, known := source.issues[key]; !known {
			unknown = append(unknown, key)
		}
	}
	if len(unknown) > 0 {
		found, err := readAsOwner(r.ctx, r.q, store.OwnerWritesTextReferences, func(q store.Queryer) (map[string]struct{}, error) {
			return resolveIssueTargets(r.ctx, q, unknown)
		})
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

func (r *Reader) readIssuesAhead(bodies []string) {
	_, _ = r.Issues(mentions.BareIssueKeys(bodies))
}

func (r *Reader) Questions() (mentions.Questions, error) {
	source := r.source
	if source.asked {
		return source.questions, nil
	}
	source.asked = true
	document, err := r.scope()
	if err != nil {
		r.failed("read the document a text belongs to", err)
		return mentions.Questions{}, nil
	}
	if document == "" {
		return mentions.Questions{}, nil
	}
	questions, err := questionMap(r.ctx, r.q, document, defaultQuestionBlocksCache.ReadingWith(source.texts))
	if errors.Is(err, doctext.ErrNoAnswer) {
		source.asked = false
		return mentions.Questions{}, err
	}
	if err != nil {
		r.failed("read the question blocks a text's `#id` names", err)
		return mentions.Questions{}, nil
	}
	source.questions = mentions.NewQuestions(questions.Questions)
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
	found, err := readAsOwner(r.ctx, r.q, store.OwnerWritesTextReferences, func(q store.Queryer) ([]Candidate, error) {
		return readPrefixCandidates(r.ctx, q, r.writer, key.kind, key.scope, key.prefix, Viewer{Projects: *model.ServerViewer})
	})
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
	if store.EndedByClient(r.ctx, err) {
		return
	}
	slog.Error("dispatch: could not "+what+"; it is indexed as it is written",
		"kind", r.kind, "id", r.id, "error", err)
}

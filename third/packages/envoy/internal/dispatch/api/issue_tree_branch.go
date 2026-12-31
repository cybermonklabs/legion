package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type issueTreeQuery struct {
	Branch         string `query:"branch"`
	Kind           string `query:"kind" enum:"issue"`
	Cursor         string `query:"cursor"`
	CommentsBefore string `query:"comments_before"`
	View           string `query:"view" enum:"plan,conversation"`
}

type treeQuery struct {
	branch, kind, view, reader string
	before                     *treeCommentPosition
	cursor                     *treeCursor
}

type treeCursor struct {
	Issue, Branch, Kind, Reader, Source, Before string
	BranchDigest                                string                     `json:",omitempty"`
	SourceArtifact                              string                     `json:",omitempty"`
	Window                                      *issuetree.CommentWindow   `json:",omitempty"`
	View, Snapshot                              string                     `json:",omitempty"`
	Offset                                      int                        `json:",omitempty"`
	Placement                                   int64                      `json:",omitempty"`
	Node                                        *displaymodel.IssueTreeEnd `json:",omitempty"`
}

func (c treeCursor) encode(compactSource func(string) (string, bool)) *string {
	raw, _ := json.Marshal(c)
	if base64.RawURLEncoding.EncodedLen(len(raw)) > 4096 && c.Source != "" && compactSource != nil {
		if id, ok := compactSource(c.Source); ok {
			c.SourceArtifact, c.Source = id, ""
			raw, _ = json.Marshal(c)
		}
	}
	if base64.RawURLEncoding.EncodedLen(len(raw)) > 4096 && c.Branch != "" {
		c.BranchDigest, c.Branch = treeBranchDigest(c.Branch), ""
		raw, _ = json.Marshal(c)
	}
	text := base64.RawURLEncoding.EncodeToString(raw)
	return &text
}

func treeBranchDigest(branch string) string {
	digest := sha256.Sum256([]byte(branch))
	return hex.EncodeToString(digest[:])
}

func (c treeCursor) matchesBranch(branch string) bool {
	if c.BranchDigest != "" {
		return c.Branch == "" && c.BranchDigest == treeBranchDigest(branch)
	}
	return c.Branch == branch
}

func parseIssueTreeQuery(query issueTreeQuery, who model.Actor, projectScope string) (treeQuery, error) {
	asked := treeQuery{branch: query.Branch, kind: query.Kind, view: query.View}
	credential, _ := graphstore.ActingCredentialBytes(who)
	identity, err := json.Marshal(credential)
	if err != nil {
		return treeQuery{}, err
	}
	digest := sha256.Sum256(append(append(identity, 0), projectScope...))
	asked.reader = hex.EncodeToString(digest[:16])
	if asked.view != "" && (asked.branch != "" || asked.kind != "" || query.CommentsBefore != "") {
		return treeQuery{}, core.Errorf(apicode.InvalidQuery, "view=%s does not go beside branch, kind or comments_before", asked.view)
	}
	if before := query.CommentsBefore; before != "" {
		if asked.branch != "" || asked.kind != "" {
			return treeQuery{}, core.Errorf(apicode.InvalidQuery, "comments_before does not go beside branch or kind")
		}
		at, id, _ := strings.Cut(before, ",")
		stamp, timeErr := time.Parse(threadpage.ActivityTime, at)
		parsed, idErr := uuid.Parse(id)
		if timeErr != nil || idErr != nil || stamp.UTC().Format(threadpage.ActivityTime)+","+parsed.String() != before {
			return treeQuery{}, core.Errorf(apicode.InvalidQuery, "comments_before must be <made_at>,<id>")
		}
		asked.before = &treeCommentPosition{madeAt: stamp, id: parsed.String()}
	}
	if text := query.Cursor; text != "" {
		if len(text) > 4096 {
			return treeQuery{}, core.Errorf(apicode.InvalidQuery, "invalid cursor")
		}
		data, err := base64.RawURLEncoding.DecodeString(text)
		var cursor treeCursor
		if err != nil || json.Unmarshal(data, &cursor) != nil || cursor.Reader != asked.reader || cursor.Kind != asked.kind || cursor.View != asked.view || cursor.Before != query.CommentsBefore {
			return treeQuery{}, core.Errorf(apicode.InvalidQuery, "invalid cursor: read the first page again")
		}
		if cursor.SourceArtifact != "" && (cursor.Source != "" || uuid.Validate(cursor.SourceArtifact) != nil) {
			return treeQuery{}, core.Errorf(apicode.InvalidQuery, "invalid cursor: read the first page again")
		}
		asked.cursor = &cursor
	}
	return asked, nil
}

func validCommentWindow(window *issuetree.CommentWindow, before *treeCommentPosition) bool {
	if window == nil {
		return false
	}
	first, last := window.Oldest, window.Newest
	if first == nil || last == nil {
		return first == nil && last == nil && !window.HasOlder
	}
	for _, pos := range []*issuetree.CommentPosition{first, last} {
		id, err := uuid.Parse(pos.ID)
		if pos.MadeAt.IsZero() || err != nil || id.String() != pos.ID {
			return false
		}
	}
	if first.MadeAt.After(last.MadeAt) || first.MadeAt.Equal(last.MadeAt) && first.ID > last.ID {
		return false
	}
	return before == nil || last.MadeAt.Before(before.madeAt) || last.MadeAt.Equal(before.madeAt) && last.ID < before.id
}

type treeCommentPosition struct {
	madeAt time.Time
	id     string
}

func (s *server) getIssueTreeV2(w http.ResponseWriter, r *http.Request) {
	if _, err := s.ReadyPool(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	who, viewer, ok := s.ActingViewer(w, r)
	if !ok {
		return
	}
	query := core.V2Query[issueTreeQuery](r)
	decoded, _ := core.DecodedV2(r)
	if _, present := decoded.Values["session"]; present {
		s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "unknown issue tree query parameter %q", "session"))
		return
	}
	for _, name := range []string{"branch", "kind", "cursor", "comments_before"} {
		if values := decoded.Values[name]; len(values) != 0 && values[0] == "" {
			s.WriteHandlerError(w, r, core.Errorf(apicode.InvalidQuery, "%s is a nonempty value given once", name))
			return
		}
	}
	asked, err := parseIssueTreeQuery(query, who, treeProjectScope(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if err := s.RefuseMissingIssueOnPool(r.Context(), key); errors.Is(err, pgx.ErrNoRows) {
		s.WriteHandlerError(w, r, core.Errorf(apicode.IssueNotFound, "issue not found"))
		return
	} else if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if asked.kind == "issue" {
		s.writeIssueChildBranch(w, r, who, key, asked)
		return
	}
	ctx := r.Context()
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	answer, _, err := texttrees.PrepareDisplayResponse(ctx, func(attempt context.Context, _ pmdoc.Schema) (displaymodel.IssueTreeRead, error) {
		source := issuetree.NewStoreSource(tx, key, who, viewer)
		if asked.view == "plan" {
			return s.issuePlanPage(r.WithContext(attempt), source, key, asked, tx)
		}
		if asked.view == conversationView {
			return s.issueConversationPage(r.WithContext(attempt), tx, key, source, asked)
		}
		return s.issueTreePage(attempt, source, tx, key, query, asked, texttrees.Wanted(r))
	})
	if asked.view != "plan" && errors.Is(err, issuetree.ErrNodeTooLarge) {
		err = core.Errorf(apicode.TreeNodeTooLarge, "a tree node cannot fit on a page")
	}
	if errors.Is(err, issuetree.ErrDocumentOrderOwed) {
		refusal := core.Errorf(apicode.BlockIndexOwed, "the tree's document order is still being indexed")
		if asked.view == "plan" {
			refusal = core.Errorf(apicode.BlockIndexOwed, "the Plan's document order is still being indexed")
		}
		refusal.RetryAfter = core.BlockIndexOwedRetryAfter
		err = refusal
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (s *server) issueTreePage(ctx context.Context, source *issuetree.StoreSource, tx store.Queryer, key string, query issueTreeQuery, asked treeQuery, trees bool) (displaymodel.IssueTreeRead, error) {
	position := issuetree.Position{Kind: "issue", ID: key}
	if asked.branch != "" && asked.branch != key {
		var err error
		position, err = source.ResolveBranch(ctx, asked.branch)
		if err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
		if position.ID == "" {
			return displaymodel.IssueTreeRead{}, core.Errorf(apicode.NotFound, "no visible branch of this issue")
		}
	}
	before := query.CommentsBefore
	if c := asked.cursor; c != nil {
		if c.Issue != key || !c.matchesBranch(position.ID) {
			return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "cursor does not match this branch")
		}
		position.After = c.Source
		if c.SourceArtifact != "" {
			if position.Kind != "issue" || position.ID != key {
				return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "invalid cursor: read the first page again")
			}
			var found bool
			var err error
			position.After, found, err = source.ResolveArtifactOrder(ctx, c.SourceArtifact)
			if err != nil {
				return displaymodel.IssueTreeRead{}, err
			}
			if !found {
				return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "invalid cursor: read the first page again")
			}
		}
	}
	if asked.before != nil {
		source.Before(asked.before.madeAt, asked.before.id)
	}
	answer := displaymodel.IssueTreeRead{Issue: key, DocumentNodes: []displaymodel.IssueTreeDocumentNode{}, Tuples: []displaymodel.IssueTreeTuple{}}
	var window *issuetree.CommentWindow
	if position.Kind == "issue" && position.ID == key {
		if asked.cursor == nil {
			var err error
			window, err = source.LoadCommentWindow(ctx)
			if err != nil {
				return displaymodel.IssueTreeRead{}, err
			}
		} else {
			window = asked.cursor.Window
		}
		if !validCommentWindow(window, asked.before) {
			return displaymodel.IssueTreeRead{}, core.Errorf(apicode.InvalidQuery, "the comment window does not match this request")
		}
		source.UseCommentWindow(window)
	}
	cursor := func(p issuetree.Position) *string {
		c := treeCursor{Issue: key, Branch: p.ID, Reader: asked.reader, Source: p.After}
		if p.Kind == "issue" && p.ID == key {
			c.Before, c.Window = before, window
			return c.encode(source.ArtifactOrderID)
		}
		return c.encode(nil)
	}
	if window != nil && window.HasOlder {
		value := window.Oldest.MadeAt.UTC().Format(threadpage.ActivityTime) + "," + window.Oldest.ID
		answer.CommentsBefore = &value
	}
	var root *displaymodel.IssueTreeNode
	if asked.branch == "" && asked.cursor == nil && asked.before == nil {
		var title string
		if err := tx.QueryRow(ctx, `select title from issues where key=$1`, key).Scan(&title); err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
		root = &displaymodel.IssueTreeNode{Kind: "issue", ID: key, Supertag: "issue", Role: "tree", Text: title, State: "live", Visibility: "project", Author: []model.Actor{}, Attributes: map[string]string{}}
		var err error
		answer.Documents, answer.DocumentNodes, err = source.Documents(ctx)
		if err != nil {
			return displaymodel.IssueTreeRead{}, err
		}
	}
	pageSource := &issueTreeTextSource{Rows: source, query: tx, trees: trees}
	return issuetree.Page(ctx, pageSource, position, root, answer, cursor, issuetree.MaxChildren)
}

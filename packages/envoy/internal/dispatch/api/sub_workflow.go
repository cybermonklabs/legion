package api

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	dispatchtext "github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var subWorkflowTaskForm = regexp.MustCompile(contracts.StepTaskPattern)

type subWorkflowBindingInput struct {
	Parent     string `json:"parent" required:"true"`
	Generation int64  `json:"generation" required:"true"`
	Task       string `json:"task" required:"true"`
	BlockID    string `json:"block_id" required:"true"`
	View       bool   `json:"view" required:"true"`
	ArtifactID string `json:"artifact_id" required:"true"`
	Version    int    `json:"version" required:"true"`
}

type subWorkflowReceipt struct {
	Child    string `json:"child"`
	Revision int64  `json:"revision"`
	View     bool   `json:"view"`
}

func receiptOf(b workflowstore.Binding) subWorkflowReceipt {
	return subWorkflowReceipt{Child: b.Child, Revision: b.Revision, View: b.View}
}

func replaySubWorkflowBinding(w http.ResponseWriter, _ *http.Request, answer subWorkflowReceipt, _ []byte) {
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) gateSubWorkflowBinding(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.Method != http.MethodPost || route.Pattern != "/api/v2"+subWorkflowBindingPattern {
		return handler
	}
	return func(w http.ResponseWriter, r *http.Request) {
		writer, err := s.requestWriter(r, nil)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		key := r.PathValue("key")
		if !s.requireIssueV2(w, r, key) {
			return
		}
		if !writer.provesProjectDaemon(legionProjectOf(key)) {
			writeError(w, r, apicode.RoleHolderForbidden, "only the parent's proven project daemon can reserve a sub-workflow")
			return
		}
		handler(w, r)
	}
}

func (s *server) bindSubWorkflow(w http.ResponseWriter, r *http.Request) {
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	ctx := r.Context()
	key := r.PathValue("key")
	project := writer.callerProject
	if _, present, err := requestKeyHeader(r); err != nil || !present {
		writeError(w, r, apicode.KeyInvalid, "send Idempotency-Key for the reservation")
		return
	}
	input := v2Body[subWorkflowBindingInput](r)
	if input.Parent != key || input.Generation < 1 || !subWorkflowTaskForm.MatchString(input.Task) ||
		strings.TrimSpace(input.BlockID) == "" || len(input.BlockID) > refs.MaxBlockNodeBytes {
		writeError(w, r, apicode.InvalidBody, "name this parent, a positive generation, a task slug and its block_id")
		return
	}
	artifactID, err := uuid.Parse(input.ArtifactID)
	if !input.View || err != nil || input.Version < 1 {
		writeError(w, r, apicode.InvalidBody, "send view: true and the declaring task's artifact_id and positive version")
		return
	}
	input.ArtifactID = artifactID.String()
	title, requirements, err := s.subWorkflowViewSource(ctx, input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	binding := workflowstore.Binding{Parent: key, Generation: input.Generation, Task: input.Task, BlockID: input.BlockID,
		View: true, Version: input.Version}
	s.createIssueWithBinding(w, r, createIssueInput{Project: project, Title: title, Parent: &key, Spec: &requirements, Unassigned: true}, nil, &binding)
}

func (s *server) subWorkflowViewSource(ctx context.Context, input subWorkflowBindingInput) (string, string, error) {
	q := s.deps.Store.Pool
	artifact, err := loadArtifactRowByID(ctx, q, input.ArtifactID)
	if err != nil {
		return "", "", err
	}
	if artifactIssueKey(artifact) != input.Parent || artifact.Kind != "doc" {
		return "", "", errorf(apicode.InvalidBody, "artifact_id must name the declaring issue's plan document")
	}
	_, stored, err := s.loadVersion(ctx, q, artifact.ID, input.Version)
	if err != nil {
		return "", "", err
	}
	if stored == nil {
		return "", "", errorf(apicode.InvalidBody, "the source document version has no requirements")
	}
	markdown, blocks, err := docs.VersionBlocks(*stored)
	if err != nil {
		return "", "", err
	}
	if err := docs.AddVersionTaskIdentities(ctx, q, artifact.ID, artifact.RefKey, input.Version, blocks); err != nil {
		return "", "", err
	}
	i := slices.IndexFunc(blocks, func(b model.ArtifactBlock) bool {
		return b.Type == "plan_task" && b.ID == input.Task && b.BlockID == input.BlockID
	})
	if i < 0 {
		return "", "", errorf(apicode.InvalidBody, "task %s and block_id must identify a task of the named source version", input.Task)
	}
	block := blocks[i]
	tree, err := pmdoc.Parse(markdown[block.From:block.To])
	if err != nil {
		return "", "", err
	}
	title := strings.Join(strings.Fields(pmdoc.TextContent(tree)), " ")
	if title == "" {
		return "", "", errorf(apicode.InvalidBody, "task %s has no text for its view title", input.Task)
	}
	units := 0
	for index, r := range title {
		units++
		if r > 0xffff {
			units++
		}
		if units > contracts.IssueTitleMax {
			title = strings.TrimSpace(title[:index])
			break
		}
	}
	doc := refs.ArtifactRef(&input.Parent, artifact.Project, nil, artifact.Slug, artifact.Kind, artifact.Primary)
	var requirements strings.Builder
	fmt.Fprintf(&requirements, "Requirements: [declaring task](%s@v%d).\n", refs.BlockRef(doc, block.ID), input.Version)
	for _, attribute := range block.Attributes {
		if attribute.Name != "serves" {
			continue
		}
		for _, link := range strings.Fields(attribute.Value) {
			if ref, ok := dispatchtext.CanonicalBlockRef(link); ok {
				if address, ok := dispatchtext.FormatBlockRef(ref); ok {
					fmt.Fprintf(&requirements, "\n- <%s>\n", address)
				}
			}
		}
	}
	return title, requirements.String(), nil
}

// prepareSubWorkflowBinding runs before the create writes its first row. An existing view
// supplies the child for a later generation as well as for a replay of the same generation.
func prepareSubWorkflowBinding(ctx context.Context, tx pgx.Tx, b *workflowstore.Binding, project string) (replay bool, err error) {
	held, err := workflowstore.ReadBinding(ctx, tx, b.Parent, b.BlockID)
	if err != nil {
		return false, err
	}
	if held.Revision != 0 {
		b.Child = held.Child
	}
	plan, err := workflowstore.NewestPlan(ctx, tx, b.Parent)
	if err != nil {
		return false, err
	}
	superseded := plan != nil && plan.Generation > b.Generation
	if plan != nil && plan.Generation == b.Generation && plan.Document != nil && plan.Document.Version > b.Version {
		superseded = !slices.ContainsFunc(plan.Tasks, func(task workflowstore.PlanTask) bool {
			return task.ID == b.Task && task.BlockID == b.BlockID && task.Owner != "" && task.Issue == ""
		})
	}
	if superseded {
		return false, errorf(apicode.SubWorkflowBindingConflict, "the newest plan of %s supersedes task %s's declaration", b.Parent, b.Task)
	}
	if b.Child != "" {
		var directChild bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from issues where key = $1 and parent_key = $2 and project_key = $3)`, b.Child, b.Parent, project).Scan(&directChild); err != nil {
			return false, err
		}
		if !directChild {
			return false, errorf(apicode.SubWorkflowBindingConflict, "%s is not a child of %s in its project", b.Child, b.Parent)
		}
	}
	if held.Revision != 0 && held.Generation >= b.Generation {
		if held.Generation != b.Generation || held.Task != b.Task {
			return false, errorf(apicode.SubWorkflowBindingConflict, "plan block %s already has a reservation", b.BlockID)
		}
		*b = held
		return true, nil
	}
	return false, nil
}

func (s *server) commitSubWorkflowBinding(w http.ResponseWriter, r *http.Request, tx pgx.Tx, b workflowstore.Binding, replay bool, actor model.Actor) {
	ctx := r.Context()
	var err error
	if !replay {
		b, err = workflowstore.PutBinding(ctx, tx, b, actor, s.clock().Now())
	}
	if err == nil {
		err = bindRequestKeyRecovery(ctx, tx, receiptOf(b))
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, receiptOf(b))
}

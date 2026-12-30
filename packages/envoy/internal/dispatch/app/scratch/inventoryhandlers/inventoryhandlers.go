// Package inventoryhandlers handles the scratch-inventory module's operations (package
// inventoryops).
package inventoryhandlers

import (
	"context"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/inventoryops"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Each call's found is false where nothing stored has the key it names.
type Records interface {
	// CountRemarks counts the remarks on project's issues: those made by the time until, or all of
	// them where it is nil.
	CountRemarks(ctx context.Context, project string, until *time.Time) (count int, found bool, err error)
	AddRemark(ctx context.Context, issue, body string, author model.Actor) (id string, found bool, err error)
	NameProject(ctx context.Context, project, name string) (found bool, err error)
}

type handlers struct{ records Records }

func Bindings(records Records, hooks routing.Hooks) []routing.Binding {
	handle := handlers{records}
	return []routing.Binding{
		routing.Bind(inventoryops.ReadRemarks, handle.readRemarks, hooks),
		routing.Bind(inventoryops.AddRemark, handle.addRemark, hooks),
		routing.Bind(inventoryops.NameProject, handle.nameProject, hooks),
	}
}

func (h handlers) readRemarks(ctx context.Context, in *inventoryops.ReadRemarksInput) (*inventoryops.ReadRemarksOutput, error) {
	project := in.Path("key")
	var until *time.Time
	if cut, past := asof.CutFrom(ctx); past {
		at := cut.Time()
		until = &at
	}
	count, found, err := h.records.CountRemarks(ctx, project, until)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, refusal(apicode.ProjectNotFound, "no project has the key "+project)
	}
	return &inventoryops.ReadRemarksOutput{Status: http.StatusOK, Body: inventoryops.RemarkCount{Project: project, Remarks: count}}, nil
}

func (h handlers) addRemark(ctx context.Context, in *inventoryops.AddRemarkInput) (*inventoryops.AddRemarkOutput, error) {
	person, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	issue, body, author := in.Path("key"), in.Body().Body, person.(model.Actor)
	id, found, err := h.records.AddRemark(ctx, issue, body, author)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, refusal(apicode.IssueNotFound, "no issue has the key "+issue)
	}
	return &inventoryops.AddRemarkOutput{Status: http.StatusCreated, Body: inventoryops.Remark{ID: id, Issue: issue, Body: body, By: author.ID}}, nil
}

func (h handlers) nameProject(ctx context.Context, in *inventoryops.NameProjectInput) (*inventoryops.NameProjectOutput, error) {
	project, name := in.Path("key"), in.Body().Name
	found, err := h.records.NameProject(ctx, project, name)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, refusal(apicode.ProjectNotFound, "no project has the key "+project)
	}
	return &inventoryops.NameProjectOutput{Status: http.StatusOK, Body: inventoryops.ScratchName{Project: project, Name: name}}, nil
}

func refusal(code apicode.Code, message string) error {
	return routing.NewProblem(code.Status(), code.Name(), message, routing.ErrorBody{Code: code.Name(), Error: message}, nil)
}

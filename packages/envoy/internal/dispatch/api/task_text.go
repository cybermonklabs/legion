package api

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var (
	errTaskTextMissing = core.Errorf(apicode.TaskTextMissing, "the launch has no saved task text: its daemon sends the worker the text itself")
)

func (s *server) readTaskText(w http.ResponseWriter, r *http.Request) {
	(&issues.Server{Server: s.Server}).MutateRunReport(w, r, false, func(write *issues.RunReportWrite) (any, error) {
		number, err := issues.RunReportLaunchNumber(r)
		if err != nil {
			return nil, err
		}
		ctx := core.TaskDependencyContext(r.Context(), write.Writer.CallerProject)
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.Tx, write.Issue)
		if err != nil {
			return nil, err
		}
		attempt := workflow.Attempt(write.Run)
		if attempt == nil {
			return nil, core.ErrReportMissing
		}
		ready, err := issues.AuthorizeCurrentTaskLaunch(ctx, write.Tx, workflow, write.RunReportTarget, number, attempt.TaskKey, write.Writer, http.Header{})
		if err != nil {
			return nil, err
		}
		if !ready {
			return nil, core.ErrReportStale
		}
		read, err := workflowstore.RecordTaskTextRead(ctx, write.Tx, write.Issue, write.Run, number)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errTaskTextMissing
		}
		return read, err
	})
}

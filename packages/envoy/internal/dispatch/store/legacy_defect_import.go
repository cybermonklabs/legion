package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sjawhar/envoy/engineevent"
)

type LegacyDefectReporter struct {
	engineevent.DefectReporter
	Role   string `json:"role,omitempty"`
	Person string `json:"person,omitempty"`
}

type LegacyDefect struct {
	ID             int64                `json:"id"`
	Issue          string               `json:"issue"`
	RunEpoch       int64                `json:"run_epoch"`
	Task           *string              `json:"task_id"`
	Check          *string              `json:"check_id"`
	Reporter       LegacyDefectReporter `json:"reporter"`
	Summary        string               `json:"summary"`
	EvidenceLink   string               `json:"evidence_link"`
	RecordedAt     time.Time            `json:"recorded_at"`
	State          string               `json:"state"`
	WithdrawnAt    *time.Time           `json:"withdrawn_at"`
	WithdrawReason *string              `json:"withdraw_reason"`
	MergedAt       *time.Time           `json:"merged_at"`
}

type LegacyDefectExport struct {
	Source  string         `json:"source"`
	Project string         `json:"project"`
	Defects []LegacyDefect `json:"defects"`
}

func ReadLegacyDefectExport(input io.Reader, project string) (LegacyDefectExport, error) {
	decoder := json.NewDecoder(input)
	decoder.DisallowUnknownFields()
	var export LegacyDefectExport
	if err := decoder.Decode(&export); err != nil {
		return export, err
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return export, fmt.Errorf("expected one legacy defect export")
	}
	if export.Source == "" || project == "" || export.Project != project || export.Defects == nil {
		return export, fmt.Errorf("expected a legacy defect export for project %s", project)
	}
	for _, d := range export.Defects {
		if d.ID <= 0 || d.Issue == "" || d.RunEpoch < 0 || d.RecordedAt.IsZero() || strings.TrimSpace(d.Summary) == "" ||
			d.State != "open" && d.State != "withdrawn" && d.State != "merged" ||
			d.State == "open" && (d.WithdrawnAt != nil || d.MergedAt != nil) || d.State == "withdrawn" && d.WithdrawnAt == nil ||
			d.State == "merged" && d.MergedAt == nil {
			return export, fmt.Errorf("invalid legacy defect %d in project %s", d.ID, project)
		}
	}
	return export, nil
}

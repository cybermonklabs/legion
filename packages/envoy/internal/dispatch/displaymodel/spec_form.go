package displaymodel

import "github.com/sjawhar/envoy/internal/dispatch/specform"

type SpecFormFinding struct {
	Document   string `json:"document"`
	ArtifactID string `json:"artifact_id"`
	Version    int    `json:"version"`
	specform.Finding
}

type SpecFormError struct {
	Code          string            `json:"code"`
	Error         string            `json:"error"`
	Refusal       string            `json:"refusal"`
	NextStep      string            `json:"next_step"`
	ChangesReason string            `json:"changes_reason,omitempty"`
	Findings      []SpecFormFinding `json:"findings"`
	FindingsTotal int               `json:"findings_total"`
}

type SpecFormUnread struct {
	Document   string `json:"document"`
	ArtifactID string `json:"artifact_id"`
	Issue      string `json:"issue"`
	Version    int    `json:"version"`
	Line       string `json:"line"`
	Cause      string `json:"-" dispatch:"private"`
	Orders     bool   `json:"-" dispatch:"private"`
}

type SpecFormSummary struct {
	Root   string                `json:"root"`
	Texts  map[specform.Kind]int `json:"texts"`
	Terms  int                   `json:"terms"`
	Unread []SpecFormUnread      `json:"unread"`
}

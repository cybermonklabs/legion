package creationhold

import (
	"context"
	"log/slog"
	"time"
)

// The schemas of the two lines c-daemons-first reads from Dispatch's stderr, each in its line's
// schema field.
const (
	DeclarationSchema = "dispatch-daemon-declaration/v1"
	LandingSchema     = "dispatch-first-widened-content/v1"
)

const (
	declarationMessage = "dispatch_daemon_declaration"
	landingMessage     = "dispatch_first_widened_content"
)

// writeDeclaration writes the dispatch-daemon-declaration/v1 line of a change of project's daemon's
// recorded declaration from old to declared (each nil for none), at at.
func writeDeclaration(log *slog.Logger, revision, project string, old, declared *int, at time.Time) {
	at = at.UTC()
	line := slog.NewRecord(at, slog.LevelInfo, declarationMessage, 0)
	line.AddAttrs(
		slog.String("schema", DeclarationSchema),
		slog.String("project", project),
		slog.Any("old", contractValue(old)),
		slog.Any("new", contractValue(declared)),
		slog.String("revision", revision),
		slog.Time("at", at),
	)
	write(log, line)
}

// landingRow is one daemon of a landing line's rows: its number or "none", and whether it lapsed.
type landingRow struct {
	Project  string `json:"project"`
	Contract any    `json:"contract"`
	Lapsed   bool   `json:"lapsed"`
}

// landingDeclaration is one declaration of a landing line's declared.
type landingDeclaration struct {
	Project  string `json:"project"`
	Contract any    `json:"contract"`
}

// WriteLanding writes to log the dispatch-first-widened-content/v1 line of writer's commit of a
// document's first widened content, at at, a time taken after hold, the read that judged it: each
// named daemon that read saw and every declaration it saw, with revision, and no document id.
func WriteLanding(log *slog.Logger, revision, writer string, at time.Time, hold Hold) {
	rows := make([]landingRow, 0, len(hold.Rows))
	for _, row := range hold.Rows {
		rows = append(rows, landingRow{Project: row.Project, Contract: contractValue(row.Contract), Lapsed: row.Lapsed})
	}
	declared := make([]landingDeclaration, 0, len(hold.Declared))
	for _, d := range hold.Declared {
		declared = append(declared, landingDeclaration{Project: d.Project, Contract: contractValue(d.Contract)})
	}
	at = at.UTC()
	line := slog.NewRecord(at, slog.LevelInfo, landingMessage, 0)
	line.AddAttrs(
		slog.String("schema", LandingSchema),
		slog.String("writer", writer),
		slog.Any("rows", rows),
		slog.Any("declared", declared),
		slog.String("revision", revision),
		slog.Time("at", at),
	)
	write(log, line)
}

// write hands line to log's handler whatever its level, since c-daemons-first judges by the lines,
// as the native cost receipts are written (githubrate.ReceiptStream).
func write(log *slog.Logger, line slog.Record) {
	_ = log.Handler().Handle(context.Background(), line)
}

// contractValue is a declared number as a line writes it, or "none".
func contractValue(contract *int) any {
	if contract == nil {
		return "none"
	}
	return *contract
}

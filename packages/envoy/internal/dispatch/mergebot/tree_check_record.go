package mergebot

import (
	"time"

	"github.com/google/uuid"
)

type TreeCheck struct {
	Repo                      string
	ID                        uuid.UUID
	Kind                      TreeCheckKind
	HeadSHA, HeadRef, BaseSHA string
	Members                   []QueueEntry
	Verdict                   TreeCheckVerdict
	Staging                   uuid.UUID
	State                     TreeCheckState
	CheckRun                  int64
	CIRun                     int64
	CISends                   int
	Conclusion                string
	IntendedAt                time.Time
	SendingAt                 time.Time
}

type (
	TreeCheckState   string
	TreeCheckKind    string
	TreeCheckVerdict string
)

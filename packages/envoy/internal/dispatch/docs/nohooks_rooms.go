//go:build !testhooks

package docs

import (
	"context"
	"log/slog"
	"time"

	"github.com/reearth/ygo/crdt"
)

type testHooks struct{}

func (*testHooks) countRoomFailure(string) {}

func (*testHooks) countLockWaitingCompaction(string) {}

func (*testHooks) recordCaughtUpHead(*Service, string, catchUpCause, *crdt.Doc) {}

func (*testHooks) carryCatchUpCause(string, catchUpCause) {}

func (*testHooks) takeCatchUpCauses(string) catchUpCause { return catchUpAsked }

func (*testHooks) keepForLoadingRoom(*Service, string, catchUpCause) {}

func (*testHooks) takeKeptForLoad(*Service, string) catchUpCause { return catchUpAsked }

func (*testHooks) countListenStand() {}

func (*testHooks) countNotifiedIssueClose(string) {}

func (*testHooks) countRecheckedIssueClose(string) {}

func (*testHooks) countAwarenessChange(string, uint64, awarenessChange) {}

func (*testHooks) countSettlementResumption([]string, time.Time) {}

func (*testHooks) awaitPersistenceHold(context.Context, string) {}

func (*testHooks) awaitEvictionHold(string) {}

func (*testHooks) parkBeforeLock(*slog.Logger, string) {}

func (*testHooks) parkAfterFirstAppend(*slog.Logger, string) {}

func (*testHooks) parkAfterCommit(*slog.Logger, string) {}

func (*testHooks) loseAnswer(_ []string, commit func(context.Context) error) func(context.Context) error {
	return commit
}

type answerVerdict struct{}

func (*testHooks) offerAnswer(string, *schemaAdmission) *answerVerdict { return nil }

func (*answerVerdict) release() {}

func (*testHooks) endAnswers(string, *schemaAdmission) {}

type resolutionWaits struct{}

func (*resolutionWaits) begin() {}

func (*resolutionWaits) end() {}

type frameCount struct{}

func (*frameCount) admit() {}

func (*frameCount) keepAtEnd() {}

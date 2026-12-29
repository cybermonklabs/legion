package api

import (
	"context"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

func askRewriteBound() time.Duration {
	return 2*reviewer.DefaultTimeout + time.Minute
}

const runHeartbeat = 5 * time.Second

func (s *server) askReads() *asks.Reads {
	return asks.NewReads(s.deps.Store.Pool, asks.Settings{
		RewriteBound: askRewriteBound(), QuestionWait: sideQuestionWait, Now: s.clock().Now,
		Unread: s.logUnreadEdit, Kept: keptSentences, Named: s.namesSeen,
	})
}

func (s *server) logUnreadEdit(ctx context.Context, askID string, event int64, err error) {
	s.log().WarnContext(ctx, "dispatch: the rewording that an edit of an ask holds cannot be read",
		"ask", askID, "event_id", event, "error", docs.LoggedFault(err))
}

func stoppedRun(alias string, bound time.Duration) string {
	return askrows.StoppedRewrite(alias, askrows.Interval(bound))
}

func keptSentences(kept []string) string {
	sentences := make([]string, 0, len(kept))
	for _, name := range kept {
		if sentence := reviewer.Keep(name).Sentence(); sentence != "" {
			sentences = append(sentences, sentence)
		}
	}
	return strings.Join(sentences, " ")
}

func (s *server) namesSeen(ctx context.Context) func(project string) ([]string, error) {
	viewer, limited := restrictedPersonViewer(ctx)
	if !limited {
		return nil
	}
	filter := namedPeopleFilter{ctx: asof.WithoutCut(ctx), q: s.deps.Store.Pool, viewer: viewer}
	return filter.names
}

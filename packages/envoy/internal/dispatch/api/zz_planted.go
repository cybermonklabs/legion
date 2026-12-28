package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var plantedReply = contracts.ExpectsReplyNone

func plantedCut(body string) string { return text.HeadRunes(body, 3) }

func plantedBareWrite(ctx context.Context, s *server, body string) error {
	_, err := s.deps.Store.Pool.Exec(ctx, "update projects set name = $1 where key = $2", body, "PLANTED")
	return err
}

func (s *server) plantedCaller(r *http.Request) error {
	_, _, err := s.optionalActor(r)
	return err
}

func plantedItemWrite() string { return "update comments set body = $1 where id = $2" }

func plantedRowLock() string { return "select id from asks where id = $1 for update" }

func plantedReviewOrder() string {
	return "select id from artifact_reviews where artifact_id = $1 order by created_at desc, id desc"
}

func plantedLabelMove() string { return "update issues set project_key = $2 where key = $1" }

func plantedErase() string { return "delete from graph_tuples where object = $1" }

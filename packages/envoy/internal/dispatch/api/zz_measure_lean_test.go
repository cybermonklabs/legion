//go:build measure

package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() {
	leanSummary = func(s *server) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			issue := r.URL.Query().Get("issue")
			ctx := r.Context()
			who, err := s.graphReader(ctx, model.Actor{Kind: "user", ID: "alice", Credential: &model.Credential{Scopes: model.Scopes}})
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if r.URL.Query().Has("deliberate") {
				var sides [2][]model.ReferenceLink
				err = s.inClosureReadWith(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, q store.Queryer) error {
					var err error
					sides, err = refs.LeanDeliberate(ctx, q, who, issue, s.deps.Origins)
					return err
				})
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				encoded, _ := json.Marshal(sides)
				_, _ = w.Write(encoded)
				return
			}
			var sides [2]refs.LeanSide
			err = s.inClosureReadWith(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, q store.Queryer) error {
				var err error
				sides, err = refs.LeanSummary(ctx, q, who, issue, s.deps.Origins, summaryMentionRows)
				return err
			})
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			summary := referenceDisclosureSummary{Form: "summary"}
			for index, into := range []*referenceSummarySide{&summary.Out, &summary.In} {
				direction := []string{"out", "in"}[index]
				into.Deliberate = referenceDisclosureRows(refs.UnnamedReferences{}, direction, sides[index].Deliberate, false)
				into.Mentions = page[referenceDisclosureRow]{
					Items: referenceDisclosureRows(refs.UnnamedReferences{}, direction, sides[index].Mentions, false),
					Total: sides[index].Total, Limit: summaryMentionRows,
				}
			}
			encoded, err := json.Marshal(summary)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_, _ = w.Write(encoded)
		}
	}
}

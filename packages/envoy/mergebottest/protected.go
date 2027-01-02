// Package mergebottest exercises Dispatch's merge gate and GitHub landing adapter from other modules' live tests.
package mergebottest

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// ProtectedPull identifies the exact pull and base that the test repository has approved and tested.
type ProtectedPull struct {
	Issue, Repo, Head, HeadRef, Base, BaseSHA string
	Number                                    int
}

// CheckBearer and LandBearer identify the separate grants the GitHub stand-in accepts.
const (
	CheckBearer = "Bearer test-" + brokertokens.GITHUB_DISPATCH_CHECKS
	LandBearer  = "Bearer test-" + brokertokens.GITHUB_MERGE_BOT_LAND
)

type grants struct{}

func (grants) Grant(_ context.Context, profile string) (brokertokens.Grant, error) {
	return brokertokens.Grant{Profile: profile, Placeholder: "test-" + profile}, nil
}

// LandProtected reads the live Dispatch issue and applies the same readiness rule and GitHub
// adapter as a singleton protected landing. The fixture supplies the repository's approved
// GitHub inputs. The adapter can post success and squash only while the live issue gate agrees.
func LandProtected(t *testing.T, database, github string, pull ProtectedPull) (string, error) {
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, database)
	if err != nil {
		return "", err
	}
	defer pool.Close()
	db := &store.Store{Pool: store.NewPool(pool)}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: db, Events: broker})
	defer documents.Shutdown(context.Background())
	_, key := githubtest.Key(t)
	app, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.protected-merge-fixture", PEM: key}, github)
	if err != nil {
		return "", err
	}
	gate := apidelivery.NewGateReader(core.Deps{Store: db, Docs: documents, Events: broker, Attributor: delivery.NewAttributor(), GitHub: app}, nil)
	owner := deliveryrank.Base{Issue: pull.Issue, Board: "a"}
	pr := mergewindow.PullRequest{Number: pull.Number, Head: pull.Head, FactsHead: pull.Head, ChecksHead: pull.Head,
		HeadRef: pull.HeadRef, BaseRef: pull.Base, Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: pull.Issue,
			Priority: new(1), BoardRank: "a", Ranked: deliveryrank.Ranked{Own: owner, Effective: owner}}}
	mergewindowtest.SetGitHubInputs(&pr, pull.BaseSHA)
	admission := mergewindow.Admission{Number: pull.Number, Head: pull.Head, Kind: mergewindow.Free}
	authorize := func(ctx context.Context) error {
		result, err := gate.ResultsAt(ctx, pull.Issue, pull.Head, pull.Repo, pull.BaseSHA, pull.Number)
		if err != nil {
			return err
		}
		if answer := mergebot.Ready(pr, admission, result, pull.Base, pull.BaseSHA, 0); !answer.Ready {
			return fmt.Errorf("protected merge gate for %s#%d at %s: %+v, results %+v", pull.Repo, pull.Number, pull.Head, answer, result)
		}
		return nil
	}
	writer := mergebotgithub.NewLandWrites(app, db.Pool, grants{})
	ctx, err = writer.PrepareMerge(ctx, pull.Repo, false)
	if err != nil {
		return "", err
	}
	if _, err := writer.PostCheck(ctx, pull.Repo, githubapp.CheckRunPost{
		Name: mergebot.CheckProducer().Check, HeadSHA: pull.Head, Conclusion: "success",
		ExternalID: fmt.Sprintf("%s#%d@%s", pull.Repo, pull.Number, pull.Head),
	}, authorize); err != nil {
		return "", err
	}
	if err := authorize(ctx); err != nil {
		return "", err
	}
	return writer.SquashMerge(ctx, pull.Repo, pull.Number, pull.Head, fmt.Sprintf("Merge #%d", pull.Number), false)
}

package processor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/hooks"
)

// appGrantReason is the sentence each request for the App entry's grant carries.
const appGrantReason = "webhook intake's processor sweeps the configured App's webhook deliveries and asks GitHub again for each failed one"

// openGitHub registers the processor's metrics of its GitHub calls and its grants, makes the
// recorder each GitHub call goes through (github.Recorder), and, with Cipher (Config.Cipher), the
// reader of its live grants, the grant of the configured App's profile entry its sweep calls
// through (github.Keeper), and the read grants of ReadProfile over Covered (github.ReadGrants).
// Without Cipher the sweep calls through Config.GitHub, as a test that stands GitHub in does,
// recorded alike. It answers the transport of the sweep, nil where it has none.
func (p *Processor) openGitHub(planned []hooks.Hook) (http.RoundTripper, error) {
	p.github = github.NewMetrics(p.config.Metrics)
	var app hooks.Hook
	if len(planned) > 0 {
		app = planned[0]
	}
	p.recorder = github.NewRecorder(github.RecorderConfig{
		AppID: app.AppID, Installations: p.config.Installations, State: p.buckets.state, Clock: p.config.Clock,
		Logger: p.config.Logger.Slog(), Metrics: p.github, Process: github.ThisInstance().Pod,
	})
	if p.config.Cipher == nil {
		if p.config.GitHub == nil {
			return nil, nil
		}
		return p.recorder.Transport(p.config.GitHub, github.CallSweep, github.AuthAppJWT), nil
	}
	if p.config.GitHub != nil {
		return nil, errors.New("intake processor: GitHub is reached through Cipher's grants or through the transport a test gives, never both")
	}
	if p.config.GitHubAPI == "" {
		p.config.GitHubAPI = github.APIBase
	}
	p.live = github.NewLive(github.LiveConfig{Cipher: p.config.Cipher, Clock: p.config.Clock, Logger: p.config.Logger.Slog()})
	var transport http.RoundTripper
	if app.Profile != "" {
		keeper, err := github.NewKeeper(github.KeeperConfig{
			Cipher: p.config.Cipher, Entry: app.Profile, Reason: appGrantReason, Live: p.live,
			Clock: p.config.Clock, Logger: p.config.Logger.Slog(), Metrics: p.github,
		})
		if err != nil {
			return nil, fmt.Errorf("intake processor: the grant of %s's sweep: %w", app, err)
		}
		p.appGrant = keeper
		transport = p.recorder.Transport(keeper.Transport(), github.CallSweep, github.AuthAppJWT)
		p.adminGitHub = p.recorder.Transport(keeper.Transport(), github.CallAdmin, github.AuthAppJWT)
	}
	if p.config.ReadProfile != "" && p.config.Covered != nil {
		grants, err := github.NewReadGrants(github.ReadGrantsConfig{
			Cipher: p.config.Cipher, Entry: p.config.ReadProfile, Installations: p.config.Installations, Covered: p.config.Covered,
			Live: p.live, Clock: p.config.Clock, Logger: p.config.Logger.Slog(), Metrics: p.github,
		})
		if err != nil {
			return nil, fmt.Errorf("intake processor: %w", err)
		}
		p.readGrants = grants
	}
	return transport, nil
}

// runGrants runs the reader of the live grants, the App entry's grant and the read grants until
// ctx ends; none runs without Cipher.
func (p *Processor) runGrants(ctx context.Context) {
	if p.live == nil {
		return
	}
	var running sync.WaitGroup
	running.Go(func() { p.live.Run(ctx) })
	if p.appGrant != nil {
		running.Go(func() { p.appGrant.Run(ctx) })
	}
	if p.readGrants != nil {
		running.Go(func() { p.readGrants.Run(ctx) })
	}
	running.Wait()
}

// ReadGrants is the processor's read grants, nil where it asks for none: the reconcile and the
// reads call each repository through the transport of the grant that names it, and cover a
// repository only while that grant is live.
func (p *Processor) ReadGrants() *github.ReadGrants { return p.readGrants }

package main

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const (
	stubMergeWindowStagingRoute    = "/v1/staging"
	stubMergeWindowDeleteRefsRoute = "/v1/staging-refs/delete"
)

var (
	stubMergeWindowCommitRule = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	stubMergeWindowRefRule    = regexp.MustCompile(`^(` + regexp.QuoteMeta(conflicts.GitHubStagingRefs) + `|` + regexp.QuoteMeta(conflicts.BuildStagingRefs) + `|` +
		regexp.QuoteMeta(conflicts.ShadowStagingRefs) + `)[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}/[1-9][0-9]*$`)
)

type stubMergeWindowPush struct {
	answer conflicts.StageAnswer
	push   githubfake.Push
}

func (s *stubMergeWindow) stage(r *http.Request) (int, any, int) {
	var req conflicts.StageRequest
	if err := stubMergeWindowDecode(r, &req); err != nil {
		return http.StatusBadRequest, err.Error(), 0
	}
	if err := stubMergeWindowStageCheck(req); err != nil {
		return http.StatusBadRequest, err.Error(), len(req.Members)
	}
	answer := conflicts.StageAnswer{Method: conflicts.MethodVersion, SHA: req.Base}
	for _, member := range req.Members {
		merge := strings.Join([]string{req.Repo, answer.SHA, strconv.Itoa(member.Number), member.Head, member.Below}, "\n")
		answer.Tree = stubMergeWindowObject("tree\n" + merge)
		answer.SHA = stubMergeWindowObject("commit\n" + merge)
		answer.Commits = append(answer.Commits, answer.SHA)
	}
	switch {
	case !req.Push:
		return http.StatusOK, answer, len(req.Members)
	case answer.SHA != req.ExpectSHA:
		answer.Changed = true
		return http.StatusOK, answer, len(req.Members)
	}
	answer.Pushed = true
	return http.StatusOK, stubMergeWindowPush{answer: answer, push: githubfake.Push{
		Repository: req.Repo, Ref: req.Ref, SHA: answer.SHA, Actor: brokertokens.WriterAppSlug + "[bot]",
	}}, len(req.Members)
}

func (s *stubMergeWindow) tellPush(ctx context.Context, push githubfake.Push) error {
	if s.github == "" {
		return errors.New("the stand-in was given no GitHub fake to push to (-github-fake)")
	}
	return githubfake.TellPush(ctx, s.client, s.github, push)
}

func stubMergeWindowObject(from string) string {
	sum := sha256.Sum256([]byte(from))
	return hex.EncodeToString(sum[:20])
}

func stubMergeWindowDeleteRefs(r *http.Request) (int, any, int) {
	var req conflicts.DeleteRefsRequest
	if err := stubMergeWindowDecode(r, &req); err != nil {
		return http.StatusBadRequest, err.Error(), 0
	}
	if err := stubMergeWindowDeleteRefsCheck(req); err != nil {
		return http.StatusBadRequest, err.Error(), len(req.Refs)
	}
	return http.StatusOK, struct{}{}, len(req.Refs)
}

func stubMergeWindowStageCheck(req conflicts.StageRequest) error {
	if len(req.Members) == 0 || len(req.Members) > stubMergeWindowMaxQuestions {
		return fmt.Errorf("a staging request carries 1 to %d members", stubMergeWindowMaxQuestions)
	}
	if _, err := conflicts.ParseRepo(req.Repo); err != nil {
		return err
	}
	if err := stubMergeWindowCommit("base", req.Base); err != nil {
		return err
	}
	if err := stubMergeWindowProxy(req.Proxy); err != nil {
		return err
	}
	for i, member := range req.Members {
		if member.Number < 1 {
			return fmt.Errorf("members[%d].number must be positive", i)
		}
		if err := stubMergeWindowCommit(fmt.Sprintf("members[%d].head", i), member.Head); err != nil {
			return err
		}
		if member.Below != "" {
			if err := stubMergeWindowCommit(fmt.Sprintf("members[%d].below", i), member.Below); err != nil {
				return err
			}
		}
	}
	if !req.Push {
		return nil
	}
	if err := stubMergeWindowRef(req.Ref); err != nil {
		return err
	}
	return stubMergeWindowCommit("expect_sha", req.ExpectSHA)
}

func stubMergeWindowDeleteRefsCheck(req conflicts.DeleteRefsRequest) error {
	if _, err := conflicts.ParseRepo(req.Repo); err != nil {
		return err
	}
	if len(req.Refs) > stubMergeWindowMaxQuestions {
		return fmt.Errorf("a delete request carries at most %d refs", stubMergeWindowMaxQuestions)
	}
	if err := stubMergeWindowProxy(req.Proxy); err != nil {
		return err
	}
	for _, ref := range req.Refs {
		if err := stubMergeWindowRef(ref); err != nil {
			return err
		}
	}
	return nil
}

func stubMergeWindowCommit(field, sha string) error {
	if !stubMergeWindowCommitRule.MatchString(sha) {
		return fmt.Errorf("%s is not a whole commit id (40 lowercase hex digits, or 64 for a SHA-256 repository)", field)
	}
	return nil
}

func stubMergeWindowRef(ref string) error {
	if !stubMergeWindowRefRule.MatchString(ref) {
		return fmt.Errorf("ref must be %s, %s or %s, then <lowercase UUIDv7>/<positive push number>", conflicts.GitHubStagingRefs, conflicts.BuildStagingRefs, conflicts.ShadowStagingRefs)
	}
	return nil
}

func stubMergeWindowProxy(proxy *conflicts.Proxy) error {
	if proxy == nil {
		return nil
	}
	at, err := url.Parse(proxy.URL)
	if err != nil || (at.Scheme != "http" && at.Scheme != "https") || at.Host == "" || at.User == nil {
		return errors.New("proxy.url is no absolute http(s) URL with a host and a user (not echoed)")
	}
	if password, set := at.User.Password(); !set || password == "" {
		return errors.New("proxy.url names no password (not echoed)")
	}
	if !x509.NewCertPool().AppendCertsFromPEM([]byte(proxy.CA)) {
		return errors.New("proxy.ca holds no PEM certificate")
	}
	return nil
}

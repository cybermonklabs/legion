package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

var (
	errWindowQueryBudget   = errors.New("the queries of this pass are used up")
	errReadinessPageWanted = errors.New("this page is not read yet")
)

type windowQueryBudget struct{ left int }

type windowReadinessPage struct {
	commit string
	number int
	review string
	after  string
}

type windowReadinessPageAnswer struct {
	raw json.RawMessage
	err error
}

type windowReadinessPages struct {
	held   map[windowReadinessPage]windowReadinessPageAnswer
	wanted []windowReadinessPage
	missed bool
}

func (p *windowReadinessPages) next(page windowReadinessPage, dest any) error {
	answer, read := p.held[page]
	if !read {
		p.missed = true
		if !slices.Contains(p.wanted, page) {
			p.wanted = append(p.wanted, page)
		}
		return errReadinessPageWanted
	}
	return cmp.Or(answer.err, json.Unmarshal(answer.raw, dest))
}

func (p *windowReadinessPages) queries() int {
	return (len(p.wanted) + windowReadinessCheckBatch - 1) / windowReadinessCheckBatch
}

type windowReadinessPagesRead struct {
	answers map[string]json.RawMessage
	refused map[string]error
}

func (d *windowReadinessPagesRead) UnmarshalJSON(raw []byte) error {
	if err := json.Unmarshal(raw, &d.answers); err != nil {
		return err
	}
	repository := d.answers["repository"]
	delete(d.answers, "repository")
	if len(repository) == 0 {
		return nil
	}
	return json.Unmarshal(repository, &d.answers)
}

func (d *windowReadinessPagesRead) refuse(e windowGraphQLError) bool {
	at := 0
	if len(e.Path) > 1 && e.Path[0] == "repository" {
		at = 1
	}
	if len(e.Path) <= at {
		return false
	}
	alias, named := e.Path[at].(string)
	if !named || alias == "repository" {
		return false
	}
	if d.refused == nil {
		d.refused = make(map[string]error)
	}
	d.refused[alias] = cmp.Or(d.refused[alias], windowGraphQLRefusal(e))
	return true
}

func (r *WindowReconcile) readReadinessPages(ctx context.Context, repo windowReadinessRepo, pages *windowReadinessPages, cost *windowPassCost) error {
	asked := pages.wanted[:min(len(pages.wanted), windowReadinessCheckBatch)]
	vars := map[string]any{"owner": repo.owner, "name": repo.name}
	var declared, fields, nodes strings.Builder
	for i, page := range asked {
		n := strconv.Itoa(i)
		if page.review != "" {
			declared.WriteString(",$i" + n + ":ID!")
			vars["i"+n] = page.review
			nodes.WriteString(" a" + n + ":node(id:$i" + n + "){" + windowReadinessProofFields + "}")
			continue
		}
		declared.WriteString(",$c" + n + ":String!")
		vars["c"+n] = page.after
		if page.commit != "" {
			declared.WriteString(",$o" + n + ":GitObjectID!")
			vars["o"+n] = page.commit
			fields.WriteString(" a" + n + ":object(oid:$o" + n + "){... on Commit{statusCheckRollup{commit{oid} contexts(" +
				windowReadinessCheckArgs + ",after:$c" + n + "){" + windowReadinessRollupNodes + "}}}}")
			continue
		}
		declared.WriteString(",$r" + n + ":Int!")
		vars["r"+n] = page.number
		fields.WriteString(" a" + n + ":pullRequest(number:$r" + n + "){number headRefOid latestOpinionatedReviews(" +
			windowReviewArgs + ",after:$c" + n + "){" + windowReadinessReviewNodes + "}}")
	}
	var data windowReadinessPagesRead
	_, err := r.query(ctx, repo.windowRepo, `query readinessPages($owner:String!,$name:String!`+declared.String()+`){
		repository(owner:$owner,name:$name){nameWithOwner`+fields.String()+`}`+nodes.String()+` rateLimit{cost}}`, vars, &data, cost)
	if errors.Is(err, errWindowQueryBudget) || ctx.Err() != nil {
		return cmp.Or(err, ctx.Err())
	}
	if pages.held == nil {
		pages.held = make(map[windowReadinessPage]windowReadinessPageAnswer)
	}
	for i, page := range asked {
		alias := "a" + strconv.Itoa(i)
		answer := windowReadinessPageAnswer{raw: data.answers[alias], err: cmp.Or(err, data.refused[alias])}
		if answer.err == nil && (len(answer.raw) == 0 || string(answer.raw) == "null") {
			answer.err = errors.New("GitHub did not answer the page")
		}
		pages.held[page] = answer
	}
	return nil
}

const windowReadinessProofFields = `... on PullRequestReview{id state commit{oid}
	pullRequest{number headRefOid reviewDecision repository{nameWithOwner}}}`

func (p *windowReadinessPages) reviews(pull windowGitHubPull, cursor string) (*windowGitHubPull, error) {
	var next windowGitHubPull
	if err := p.next(windowReadinessPage{number: pull.Number, after: cursor}, &next); err != nil {
		return nil, err
	}
	if next.Head != pull.Head {
		return nil, fmt.Errorf("GitHub answered reviews at head %q, not %q", next.Head, pull.Head)
	}
	if next.Reviews.Nodes == nil {
		return nil, errors.New("GitHub answered no review nodes")
	}
	return &next, nil
}

func readinessVerifiedReviews(repo windowRepo, p windowGitHubPull, decision string, proofs []windowReadinessReviewProof,
	pages *windowReadinessPages, cost *windowPassCost) map[windowReadinessReviewProof]bool {
	var witnessed map[windowReadinessReviewProof]bool
	for _, d := range proofs {
		var n struct {
			ID     string             `json:"id"`
			State  string             `json:"state"`
			Commit windowReadinessOID `json:"commit"`
			Pull   struct {
				Number int             `json:"number"`
				Head   string          `json:"headRefOid"`
				Review json.RawMessage `json:"reviewDecision"`
				Repo   struct {
					Name string `json:"nameWithOwner"`
				} `json:"repository"`
			} `json:"pullRequest"`
		}
		if err := pages.next(windowReadinessPage{review: d.Node}, &n); err != nil {
			if !errors.Is(err, errReadinessPageWanted) {
				cost.leftUnreadError(repo.full, p.Number, "could not verify the readiness review", err, "github_readiness_review")
			}
			continue
		}
		if n.ID == d.Node && n.State == d.state &&
			n.Commit.OID == d.Commit && n.Pull.Number == p.Number && n.Pull.Head == p.Head &&
			strings.EqualFold(n.Pull.Repo.Name, repo.gitHubName()) && windowReviewDecision(n.Pull.Review) == decision {
			if witnessed == nil {
				witnessed = make(map[windowReadinessReviewProof]bool)
			}
			witnessed[d] = true
		}
	}
	return witnessed
}

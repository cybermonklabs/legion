package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	// membershipPath is the start of Dispatch's membership answer of a project,
	// <membershipPath><KEY>/membership, which with no person asked gives the project's visibility.
	membershipPath = "/api/v2/projects/"
	// dispatchAnswerMaxBytes bounds the body of one of Dispatch's membership answers, a handful of
	// short fields and the project's Slack channel ids: a longer one is no answer.
	dispatchAnswerMaxBytes = 64 << 10
	// dispatchErrorExcerpt bounds how much of a refused answer's body an error quotes.
	dispatchErrorExcerpt = 512
)

// DispatchVisibility reads each project's visibility from Dispatch's project record
// (protocol.VisibilityReader): Dispatch's membership answer, GET /api/v2/projects/{key}/membership
// asked with no person, which Dispatch serves to an account DISPATCH_ACCESS_ACCOUNTS lists,
// presenting fan-out's own Dispatch account as its bearer. Its caller bounds each read through its
// context.
type DispatchVisibility struct {
	baseURL string
	account ciphertoken.Account
	client  *http.Client
}

// NewDispatchVisibility reads Dispatch at baseURL as account, fan-out's projected ServiceAccount
// token, through client; a nil client is one with a transport of its own.
func NewDispatchVisibility(baseURL string, account ciphertoken.Account, client *http.Client) *DispatchVisibility {
	if client == nil {
		client = &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}
	}
	return &DispatchVisibility{baseURL: baseURL, account: account, client: client}
}

// membershipAnswer is what DispatchVisibility reads of Dispatch's membership answer: the project
// it answers for, its visibility, and the revision of the project record that set the visibility.
type membershipAnswer struct {
	Project            string `json:"project"`
	Visibility         string `json:"visibility"`
	VisibilityRevision uint64 `json:"visibility_revision"`
}

// Visibility answers project's visibility where Dispatch gave a whole answer about it: a 200 whose
// body is at most dispatchAnswerMaxBytes and decodes as a membership answer for that project that
// names a visibility. public is public; private, closing, which Dispatch names while a switch to
// private runs, and any other word are private, since a reader that does not know a visibility
// takes it as private. Every other outcome is its error.
func (d *DispatchVisibility) Visibility(ctx context.Context, project string) (protocol.ProjectVisibility, error) {
	bearer, err := d.account.Read()
	if err != nil {
		return protocol.ProjectVisibility{}, fmt.Errorf("read fan-out's own Dispatch account: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, d.baseURL+membershipPath+url.PathEscape(project)+"/membership", nil)
	if err != nil {
		return protocol.ProjectVisibility{}, err
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	response, err := d.client.Do(request)
	if err != nil {
		return protocol.ProjectVisibility{}, fmt.Errorf("ask Dispatch: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, dispatchAnswerMaxBytes+1))
	if err != nil {
		return protocol.ProjectVisibility{}, fmt.Errorf("read Dispatch's answer: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		excerpt := bytes.TrimSpace(body)
		if len(excerpt) > dispatchErrorExcerpt {
			excerpt = excerpt[:dispatchErrorExcerpt]
		}
		return protocol.ProjectVisibility{}, fmt.Errorf("Dispatch answered %d: %s", response.StatusCode, excerpt)
	}
	if len(body) > dispatchAnswerMaxBytes {
		return protocol.ProjectVisibility{}, fmt.Errorf("Dispatch's answer is longer than %d bytes", dispatchAnswerMaxBytes)
	}
	var answer membershipAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		return protocol.ProjectVisibility{}, fmt.Errorf("decode Dispatch's answer: %w", err)
	}
	if answer.Project != project || answer.Visibility == "" {
		return protocol.ProjectVisibility{}, fmt.Errorf("Dispatch answered for project %q with visibility %q, not a visibility of %s", answer.Project, answer.Visibility, project)
	}
	read := protocol.ProjectVisibility{Visibility: native.ProjectVisibilityPrivate, Revision: answer.VisibilityRevision}
	if answer.Visibility == string(native.ProjectVisibilityPublic) {
		read.Visibility = native.ProjectVisibilityPublic
	}
	return read, nil
}

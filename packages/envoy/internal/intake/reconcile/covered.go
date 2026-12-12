package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// CoveredRoute is Dispatch's route of the repositories it covers (cybermonklabs/legion#6989): the
// tracked repositories of its projects, paged by offset and limit, with their total.
const CoveredRoute = "/api/v2/covered-repositories"

const (
	// coveredPage is how many repositories each page of the route asks for.
	coveredPage = 100
	// coveredAnswer is the longest page the reader reads.
	coveredAnswer = 4 << 20
	// coveredTimeout bounds one page's request, its answer read whole.
	coveredTimeout = 30 * time.Second
	// coveredPages bounds one read's pages, so a total that never comes is no endless read.
	coveredPages = 1000
)

// Dispatch is the processor's reader of Dispatch's covered-repositories route.
type Dispatch struct {
	// URL is Dispatch's base URL, DISPATCH_URL.
	URL string
	// Transport presents the processor's Dispatch credential, the broker token of intake's account
	// entry (github.DispatchTransport); a machine login's token gets 403 SERVICE_CALLER_REQUIRED.
	Transport http.RoundTripper
}

// RefusedError is a page Dispatch answered with a status other than 200: Code is the answer's code
// (NO_IDENTITY at 401, SERVICE_CALLER_REQUIRED at 403), "" where its body names none.
type RefusedError struct {
	Status  int
	Code    string
	Message string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("Dispatch refused the covered repositories with %d %s: %s", e.Status, e.Code, e.Message)
}

// coveredAnswerBody is one page of the route, decoded with this struct of its own: no Dispatch
// package is imported for it.
type coveredAnswerBody struct {
	Items []struct {
		Repo string `json:"repo"`
	} `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

// Covered reads the route page by page, by offset, to its total, and answers each repository it
// names, "<owner>/<name>", in its order. A page refused, or one that does not decode, ends the read
// with its error and no list.
func (d Dispatch) Covered(ctx context.Context) ([]string, error) {
	base, err := url.Parse(strings.TrimRight(d.URL, "/"))
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("intake reconcile: Dispatch's address %q is no absolute URL", d.URL)
	}
	if d.Transport == nil {
		return nil, errors.New("intake reconcile: no transport to Dispatch")
	}
	client := &http.Client{Transport: d.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var repositories []string
	offset := 0
	for range coveredPages {
		page, err := d.page(ctx, client, base, offset)
		if err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			repositories = append(repositories, item.Repo)
		}
		offset += len(page.Items)
		if len(page.Items) == 0 || offset >= page.Total {
			return repositories, nil
		}
	}
	return nil, fmt.Errorf("intake reconcile: the covered repositories did not end within %d pages", coveredPages)
}

// page reads one page of the route at offset.
func (d Dispatch) page(ctx context.Context, client *http.Client, base *url.URL, offset int) (coveredAnswerBody, error) {
	ctx, cancel := context.WithTimeout(ctx, coveredTimeout)
	defer cancel()
	target := base.String() + CoveredRoute + "?limit=" + strconv.Itoa(coveredPage) + "&offset=" + strconv.Itoa(offset)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return coveredAnswerBody{}, err
	}
	request.Header.Set("Accept", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return coveredAnswerBody{}, fmt.Errorf("intake reconcile: read the covered repositories: %w", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, coveredAnswer+1))
	if err != nil {
		return coveredAnswerBody{}, fmt.Errorf("intake reconcile: read the covered repositories' answer: %w", err)
	}
	if len(body) > coveredAnswer {
		return coveredAnswerBody{}, fmt.Errorf("intake reconcile: the covered repositories' answer is longer than %d bytes", coveredAnswer)
	}
	if response.StatusCode != http.StatusOK {
		var refusal struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(body, &refusal)
		return coveredAnswerBody{}, &RefusedError{Status: response.StatusCode, Code: refusal.Code, Message: refusal.Error}
	}
	var page coveredAnswerBody
	if err := json.Unmarshal(body, &page); err != nil {
		return coveredAnswerBody{}, fmt.Errorf("intake reconcile: decode the covered repositories: %w", err)
	}
	return page, nil
}

package serviceend

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
)

const maxAnswerBytes = 64 << 10

// Cipher asks the secrets broker over HTTP.
type Cipher struct {
	url     string
	account ciphertoken.Account
	http    *http.Client
}

// NewCipher asks the broker at baseURL with account's token, over client, or over one of its own where client is
// nil. It follows no redirect, which would carry the token to another place.
func NewCipher(baseURL string, account ciphertoken.Account, client *http.Client) *Cipher {
	if client == nil {
		client = &http.Client{Transport: ciphertoken.NewTransport()}
	}
	return &Cipher{url: strings.TrimSuffix(baseURL, "/"), account: account, http: redirects.Refused(client)}
}

func (c *Cipher) Ask(ctx context.Context, about Service) (End, error) {
	token, err := c.token(ctx)
	if err != nil {
		return End{}, err
	}
	if about == (Service{}) {
		about = serviceOf(token)
	}
	query := url.Values{cipherwire.ServiceEndPod: {about.Pod}}
	if about.Pod == "" {
		query = url.Values{cipherwire.ServiceEndAccount: {about.Account}}
	}
	got, err := c.send(ctx, token, http.MethodGet, cipherwire.ServiceEndsPath+"?"+query.Encode(), nil)
	if err != nil {
		return End{}, err
	}
	switch {
	case got.status == http.StatusOK:
		return endOf(got.body, about)
	case got.status == http.StatusNotFound && got.byCipher && got.code == "" && c.introspects(ctx, token):
		return End{}, ErrTooOld
	case got.status == http.StatusUnauthorized, got.status == http.StatusForbidden:
		return End{}, fmt.Errorf("the secrets broker refuses this program's own token with %s: look for its account in BROKER_API_ACCOUNTS, and whether its own pod has ended", got)
	}
	return End{}, fmt.Errorf("the secrets broker answered %s", got)
}

func (c *Cipher) introspects(ctx context.Context, token string) bool {
	got, err := c.send(ctx, token, http.MethodPost, ciphertoken.IntrospectPath, strings.NewReader(""))
	return err == nil && got.byCipher && got.status == http.StatusBadRequest && got.code == "TOKEN_REQUIRED"
}

func (c *Cipher) token(ctx context.Context) (string, error) {
	if bounded, is := c.account.(interface {
		ReadContext(ctx context.Context) (string, error)
	}); is {
		return bounded.ReadContext(ctx)
	}
	return c.account.Read()
}

type answer struct {
	status   int
	code     string
	byCipher bool
	body     []byte
}

func (a answer) String() string {
	return strings.TrimSpace(fmt.Sprintf("%d %s", a.status, a.code))
}

func (c *Cipher) send(ctx context.Context, token, method, target string, form io.Reader) (answer, error) {
	request, err := http.NewRequestWithContext(ctx, method, c.url+target, form)
	if err != nil {
		return answer{}, redact.Error(err, c.url)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	if form != nil {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return answer{}, redact.Error(err, c.url)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxAnswerBytes))
	if err != nil {
		return answer{}, redact.Error(err, c.url)
	}
	got := answer{status: response.StatusCode, byCipher: response.Header.Get(cipherwire.HeaderAnswerID) != "", body: body}
	if refusal, err := cipherwire.DecodeRefusal(body); err == nil {
		got.code = refusal.Code
	}
	return got, nil
}

func endOf(body []byte, about Service) (End, error) {
	var said struct {
		Ended   *bool     `json:"ended"`
		EndedAt time.Time `json:"ended_at"`
	}
	if err := json.Unmarshal(body, &said); err != nil {
		return End{}, fmt.Errorf("decode the secrets broker's answer: %w", err)
	}
	if said.Ended == nil {
		return End{}, errors.New("the secrets broker's answer does not say whether the service has ended")
	}
	if *said.Ended && about.Pod == "" && said.EndedAt.IsZero() {
		return End{}, errors.New("the secrets broker's answer says that an account has ended, and not when")
	}
	return End{Ended: *said.Ended, At: said.EndedAt}, nil
}

func serviceOf(token string) Service {
	own := Service{Account: "a token that names no service"}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return own
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return own
	}
	var claims struct {
		Subject    string `json:"sub"`
		Email      string `json:"email"`
		Kubernetes struct {
			Pod struct {
				UID string `json:"uid"`
			} `json:"pod"`
		} `json:"kubernetes.io"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return own
	}
	switch {
	case claims.Kubernetes.Pod.UID != "":
		return Service{Pod: claims.Kubernetes.Pod.UID}
	case claims.Email != "":
		own.Account = claims.Email
	case claims.Subject != "":
		own.Account = claims.Subject
	}
	return own
}

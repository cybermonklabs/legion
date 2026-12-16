// Package tokens holds the gateway's GitHub tokens.
package tokens

import (
	"context"
	"crypto/cipher"
	"crypto/rsa"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/github/gateway/budget"
)

var ErrUnknownInstallation = errors.New("unknown installation")

type Installation struct {
	ID          int64
	Account     string
	Permissions map[string]string
}

type Token struct {
	Value      string
	Generation int64
	Expires    time.Time
}

type Scope struct {
	Account      string
	Repositories []string
	Permissions  map[string]string
}

type Config struct {
	AppID  string
	Key    *rsa.PrivateKey
	APIURL string
	HTTP   *http.Client
	Pool   *pgxpool.Pool
	Seal   cipher.AEAD
	Now    func() time.Time
	Budget *budget.Budget
}

type Installations interface {
	Has(account string) bool
	Permissions(account string) map[string]string
}

type Tokens struct{}

func New(ctx context.Context, cfg Config) (*Tokens, error) { return &Tokens{}, nil }

func (t *Tokens) Close() {}

func (t *Tokens) Installations() Installations { return none{} }

type none struct{}

func (none) Has(string) bool                         { return false }
func (none) Permissions(string) map[string]string     { return nil }

func (t *Tokens) Installation(ctx context.Context, account string) (Installation, error) {
	return Installation{}, nil
}

func (t *Tokens) Current(ctx context.Context, installation int64) (Token, error) {
	return Token{}, nil
}

func (t *Tokens) Scoped(ctx context.Context, s Scope) (Token, error) { return Token{}, nil }

func (t *Tokens) AppJWT() (string, error) { return "", nil }

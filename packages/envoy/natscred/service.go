package natscred

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/redact"
)

const ServiceUser = "service"

const StepDownUser = "stepdown"

// CaptureReadUser selects an account's capture-read entry and its natsgrant.CaptureRead grant,
// separately from the default entry.
const CaptureReadUser = "capture-read"

// RoleServiceUser is the CONNECT user of the role service, whose one connection holds the
// natsgrant.RoleService grant.
const RoleServiceUser = "role-service"

const ClickHouseUser = "clickhouse"

// HoldCensusUser is the CONNECT user of the writer hold's census reader, which the auth service
// admits only while the hold row reads held, in the system account.
const HoldCensusUser = "hold-census"

// OperatorUserPrefix begins the CONNECT user of the held operator's user in each store account
// of the account layout, operator-<account word>, which the auth service admits only while the
// hold row reads held, in that account.
const OperatorUserPrefix = "operator-"

// IsServiceUser reports whether user is a CONNECT user that a service presents beside its
// platform identity token: ServiceUser, StepDownUser, CaptureReadUser, RoleServiceUser,
// HoldCensusUser, or OperatorUserPrefix and one account word of lower-case letters, digits and '_'.
// Every other user is no service's, so the auth service reads no platform token beside it. Which
// entry a user asks for, and whether a step declares the store account an operator user names, is
// the auth service's to decide.
func IsServiceUser(user string) bool {
	switch user {
	case ServiceUser, StepDownUser, CaptureReadUser, RoleServiceUser, HoldCensusUser:
		return true
	}
	word, operator := strings.CutPrefix(user, OperatorUserPrefix)
	return operator && word != "" && !strings.ContainsFunc(word, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_'
	})
}

type TokenReader interface {
	Read() (string, error)
}

// Service is the connection credential of a service. It reads the token at each sign-in, and the auth
// service ends each login within 15 minutes, so a renewed token needs nothing more to reach the server.
func Service(reader TokenReader) nats.Option { return serviceCredential(reader, ServiceUser) }

// StepDown is the connection credential of the step-down service.
func StepDown(reader TokenReader) nats.Option { return serviceCredential(reader, StepDownUser) }

// RoleService is the connection credential of the role service.
func RoleService(reader TokenReader) nats.Option { return serviceCredential(reader, RoleServiceUser) }

func serviceCredential(reader TokenReader, user string) nats.Option {
	signIn := func() (string, string) {
		token, err := reader.Read()
		if err != nil {
			return user, ""
		}
		return user, token
	}
	return allOf(nats.UserInfoHandler(signIn), nats.IgnoreAuthErrorAbort())
}

func ServiceFile(path, setting string) TokenReader {
	return serviceFile{path: path, setting: setting}
}

type serviceFile struct {
	path, setting string
}

func (f serviceFile) Read() (string, error) {
	contents, err := os.ReadFile(f.path)
	if err != nil {
		return "", fmt.Errorf("natscred: %s names a service token file that could not be read: %w", f.setting, redact.File(err))
	}
	token := strings.TrimSpace(string(contents))
	if token == "" {
		return "", fmt.Errorf("natscred: the service token file %s, which %s names, is empty", f.path, f.setting)
	}
	return token, nil
}

const googleReadTimeout = 10 * time.Second

func ServiceGoogle(audience, setting string) TokenReader {
	return serviceGoogle{audience: audience, setting: setting}
}

type serviceGoogle struct {
	audience, setting string
}

func (g serviceGoogle) Read() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), googleReadTimeout)
	defer cancel()
	token, err := googleidentity.Token(ctx, g.audience)
	if err != nil {
		return "", fmt.Errorf("natscred: read %s: %w", g.describe(), err)
	}
	return token, nil
}

func (g serviceGoogle) describe() string {
	audience := "the audience " + g.setting + " names"
	if redact.Clean(g.audience) {
		audience = g.audience + " (" + g.setting + ")"
	}
	return "this machine's Google identity token for " + audience + " (" + googleidentity.MetadataHostVar + " names the metadata server)"
}

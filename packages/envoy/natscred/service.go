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

// CatchupStoreUser and CatchupAnswerUser are the two CONNECT users of the read service, which signs in
// with one token as both: its storage login holds the natsgrant.CatchupStore grant and its answering
// login the natsgrant.CatchupAnswer grant.
const (
	CatchupStoreUser  = "catchup-store"
	CatchupAnswerUser = "catchup-answer"
)

// CaptureReadUser selects an account's capture-read entry and its natsgrant.CaptureRead grant,
// separately from the default entry.
const CaptureReadUser = "capture-read"

// RoleServiceUser is the CONNECT user of the role service, whose one connection holds the
// natsgrant.RoleService grant.
const RoleServiceUser = "role-service"

// RoleStorageUser is the CONNECT user of the role service's storage identity. It selects an
// account's role-storage entry, so that one account can also hold the entry of the role service's
// other sign-in.
const RoleStorageUser = "role-storage"

// AuditDrillUser and AuditDrillControlUser select an account's audit-drill and audit-drill-control
// entries, so one account can hold both beside its default entry.
const (
	AuditDrillUser        = "audit-drill"
	AuditDrillControlUser = "audit-drill-control"
)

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
// RoleStorageUser, AuditDrillUser, AuditDrillControlUser, CatchupStoreUser, CatchupAnswerUser,
// HoldCensusUser, or OperatorUserPrefix and one account word of lower-case letters, digits and '_'. Every other user is
// no service's, so the auth service reads no platform token beside it. Which entry a user asks for,
// and whether a step declares the store account an operator user names, is the auth service's to
// decide.
func IsServiceUser(user string) bool {
	switch user {
	case ServiceUser, StepDownUser, CaptureReadUser, RoleServiceUser, RoleStorageUser, AuditDrillUser,
		AuditDrillControlUser, CatchupStoreUser, CatchupAnswerUser, HoldCensusUser:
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

// Service is the connection credential of a service. Each dial, a redial too, reads the token from
// reader again and presents it as the password of ServiceUser.
func Service(reader TokenReader) nats.Option {
	return serviceCredentialOf(reader, ServiceUser)
}

// CatchupStore is the connection credential of the read service's storage login.
func CatchupStore(reader TokenReader) nats.Option {
	return serviceCredentialOf(reader, CatchupStoreUser)
}

// CatchupAnswer is the connection credential of the read service's answering login.
func CatchupAnswer(reader TokenReader) nats.Option {
	return serviceCredentialOf(reader, CatchupAnswerUser)
}

func StepDown(reader TokenReader) nats.Option {
	return serviceCredentialOf(reader, StepDownUser)
}

// RoleService is the connection credential of the role service.
func RoleService(reader TokenReader) nats.Option {
	return serviceCredentialOf(reader, RoleServiceUser)
}

func RoleStorage(reader TokenReader) nats.Option {
	return serviceCredentialOf(reader, RoleStorageUser)
}

func serviceCredentialOf(reader TokenReader, user string) nats.Option {
	return allOf(nats.UserInfoHandler(func() (string, string) {
		token, err := reader.Read()
		if err != nil {
			return user, ""
		}
		return user, token
	}), nats.IgnoreAuthErrorAbort())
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
	return ReadServiceGoogle(context.Background(), g.audience, g.setting)
}

// ReadServiceGoogle reads this machine's Google service identity token within ctx.
func ReadServiceGoogle(ctx context.Context, audience, setting string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, googleReadTimeout)
	defer cancel()
	token, err := googleidentity.Token(ctx, audience)
	if err != nil {
		g := serviceGoogle{audience: audience, setting: setting}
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

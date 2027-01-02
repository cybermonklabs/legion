// Package program says who a program is that follows topics on Envoy with its own service account: its name,
// which stands where an agent has its session id, and the rights that it states. Both follow from its token
// alone, so its sign-in and the program itself work them out without asking each other.
package program

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// NamePrefix begins the name of every program.
const NamePrefix = "program_"

// Named reports whether name could be a program's.
func Named(name string) bool { return strings.HasPrefix(name, NamePrefix) }

// ErrSharedAccount is the refusal of an account that several programs run as, or Google's own services, which
// would share one name and one list of topics.
var ErrSharedAccount = errors.New("several programs can run as this account, so it names none of them; give the program a service account of its own")

const (
	accountNameMax  = 63
	accountHashSize = 16
)

var googleAccount = regexp.MustCompile(`^([a-z][a-z0-9-]{4,28}[a-z0-9])@([a-z][a-z0-9-]{4,28}[a-z0-9])\.iam\.gserviceaccount\.com$`)

// Name is the name of the program whose verified token is of account and was signed by issuer:
// program_<namespace or Google project>_<account>_<hash>. The issuer is the token's own iss, never the name
// that a deployment's settings give it. The account is the subject of a Kubernetes token
// (system:serviceaccount:<namespace>:<name>) or the email of a Google service account.
//
// The hash alone keeps two programs apart, since the readable part is cut and has no dot. It has 128 bits
// because whoever can make accounts in another cluster can search for one whose name is that of a program.
func Name(issuer, account string) (string, error) {
	if issuer == "" {
		return "", errors.New("program: the token names no issuer")
	}
	home, own, err := parts(account)
	if err != nil {
		return "", fmt.Errorf("program: %q: %w", account, err)
	}
	own = strings.ReplaceAll(own[:min(len(own), accountNameMax)], ".", "-")
	sum := sha256.Sum256([]byte(oidc.CanonicalIssuer(issuer) + "\x00" + account))
	return NamePrefix + home + "_" + own + "_" + hex.EncodeToString(sum[:accountHashSize]), nil
}

func parts(account string) (home, own string, err error) {
	if oauthwire.AccountSubject.MatchString(account) {
		home, own, _ = strings.Cut(strings.TrimPrefix(account, oauthwire.AccountSubjectPrefix), ":")
		if own == "default" {
			return "", "", ErrSharedAccount
		}
		return home, own, nil
	}
	if oidc.IsGoogleDefaultAccount(account) || oidc.IsGoogleServiceAgent(account) {
		return "", "", ErrSharedAccount
	}
	if google := googleAccount.FindStringSubmatch(account); google != nil {
		return google[2], google[1], nil
	}
	return "", "", errors.New("this is no service account of Kubernetes or of a Google Cloud project")
}

// Rights are the rights that the program name states with each request, the same for every program but for
// its name: those of an agent that sees every public project. They name no project, so no private project is
// open to a program. They do not say read_only, since the read service gives no mail to such rights. What a
// program may send is bounded by its grant (natsgrant.Program).
func Rights(name string) native.TokenAnswer {
	return native.TokenAnswer{
		Scope: native.RoleScopePublic, Projects: []string{}, OnBehalfOf: oauthwire.OnBehalfOf("", name, false, ""), Member: native.TokenMemberFull,
	}
}

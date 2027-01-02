// Package workloadsession is a service's own sign-in of workload sessions: a workload of an OIDC
// issuer that the service lists, such as an Agent Substrate actor, signs in as a session with its
// own token and a proof of the session's key, and the service admits it only where its own record
// of the session's assignment says the session runs. The session's owner registers that
// assignment at each service apart (Routes), and each service fences a move on its own record
// (Store). No path of it asks the secrets broker anything.
//
// Envoy's listener, Envoy's NATS auth service and Dispatch each read their own two settings, of
// the forms LoadConfig reads. The contract of the path is
// docs/site/src/content/docs/dispatch/server/workload-sessions.md.
package workloadsession

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/identity/oidcissuer"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	// PersonPrefix opens the principal of an account whose sessions act for one person.
	PersonPrefix = "person:"
	// ProjectPrefix opens the principal of an account whose sessions are held to one project.
	ProjectPrefix = "project:"
)

// Account is one entry of a service's accounts setting,
// oidc:<issuer name>:<account>=<principal>=<owner>.
type Account struct {
	// Issuer is the listed issuer the account is of.
	Issuer oidcissuer.Issuer
	// Name is the value of the issuer's account claim: for an actor, its atespace.
	Name string
	// Principal is person:<login> or project:<KEY>, whom each session of the account acts as.
	Principal string
	// Owner is the identity that alone registers the account's sessions: a Kubernetes service
	// account's subject, or where the service takes one, a Google service account's address.
	Owner string
}

// Person is the login of the account's person, and "" for a project's account.
func (a Account) Person() string {
	person, _ := strings.CutPrefix(a.Principal, PersonPrefix)
	if person == a.Principal {
		return ""
	}
	return person
}

// Project is the key of the account's project, and "" for a person's account.
func (a Account) Project() string {
	project, _ := strings.CutPrefix(a.Principal, ProjectPrefix)
	if project == a.Principal {
		return ""
	}
	return project
}

// Config is the issuers and the accounts a service takes workload sessions of. A Config that lists
// no issuer takes none.
type Config struct {
	Issuers  []oidcissuer.Issuer
	Accounts []Account
}

// Enabled reports whether the service lists any issuer.
func (c Config) Enabled() bool { return len(c.Issuers) > 0 }

// Account is the entry of the account named name under the issuer at issuerURL.
func (c Config) Account(issuerURL, name string) (Account, bool) {
	for _, account := range c.Accounts {
		if account.Issuer.URL == issuerURL && account.Name == name {
			return account, true
		}
	}
	return Account{}, false
}

// Issuer is the listed issuer at url.
func (c Config) Issuer(url string) (oidcissuer.Issuer, bool) {
	for _, issuer := range c.Issuers {
		if issuer.URL == url {
			return issuer, true
		}
	}
	return oidcissuer.Issuer{}, false
}

// Settings names a service's two settings and the owners it takes.
type Settings struct {
	// Issuers and Accounts are the settings' names.
	Issuers, Accounts string
	// Owner reports whether an owner is an identity the service can verify as a caller of its
	// registration routes.
	Owner func(owner string) bool
	// OwnerForm says in words what Owner takes, for a refusal.
	OwnerForm string
}

type SettingError struct {
	Setting string
	Err     error
}

func (e *SettingError) Error() string { return e.Err.Error() }

func (e *SettingError) Unwrap() error { return e.Err }

// KubernetesOwner reports whether owner is a Kubernetes service account's subject,
// system:serviceaccount:<namespace>:<name>.
func KubernetesOwner(owner string) bool { return oauthwire.AccountSubject.MatchString(owner) }

// KubernetesOwnerForm is KubernetesOwner's rule in words.
const KubernetesOwnerForm = "a Kubernetes service account's subject, " + oauthwire.AccountSubjectPrefix + "<namespace>:<name>"

// EnvoyOwner reports whether owner is one Envoy's listener verifies as a caller of its API: a
// Kubernetes service account's subject, which ENVOY_OIDC_ISSUER's tokens name, or a Google account's
// address, which ENVOY_OIDC_GOOGLE_AUDIENCE's tokens name. The NATS auth service takes the same
// values as the listener.
func EnvoyOwner(owner string) bool {
	return KubernetesOwner(owner) || oidc.EmailShape.MatchString(owner)
}

// EnvoyOwnerForm is EnvoyOwner's rule in words.
const EnvoyOwnerForm = KubernetesOwnerForm + ", or a Google account's address"

// LoadConfig reads the issuers setting, in the form of the broker's BROKER_OIDC_ISSUERS
// (oidcissuer.ParseIssuers), and the accounts setting: whitespace-separated
// oidc:<issuer name>:<account>=<principal>=<owner>. Both unset is a service that takes no
// workload session. It refuses, naming the setting and the entry: accounts while no issuer is
// listed, an entry not of that form, an account that names an unlisted issuer or that two entries
// list, a principal that is not person:<login> or project:<KEY>, and an owner settings.Owner does
// not take.
func LoadConfig(getenv func(string) string, settings Settings) (Config, error) {
	issuers, err := oidcissuer.ParseIssuers(settings.Issuers, getenv(settings.Issuers))
	if err != nil {
		return Config{}, &SettingError{Setting: settings.Issuers, Err: err}
	}
	value := getenv(settings.Accounts)
	if len(issuers) == 0 {
		if strings.TrimSpace(value) != "" {
			return Config{}, &SettingError{Setting: settings.Accounts, Err: fmt.Errorf("%s names accounts, and %s names no issuer whose tokens could name them; set %s too, or unset %s",
				settings.Accounts, settings.Issuers, settings.Issuers, settings.Accounts)}
		}
		return Config{}, nil
	}
	config := Config{Issuers: issuers}
	for place, entry := range strings.Fields(value) {
		account, err := parseAccount(settings, issuers, entry)
		if err != nil {
			return Config{}, &SettingError{Setting: settings.Accounts, Err: fmt.Errorf("%s entry %d: %w", settings.Accounts, place+1, err)}
		}
		if _, listed := config.Account(account.Issuer.URL, account.Name); listed {
			return Config{}, &SettingError{Setting: settings.Accounts, Err: fmt.Errorf("%s entry %d: the account %s%s:%s is listed twice; list each account once",
				settings.Accounts, place+1, oidcissuer.AccountPrefix, account.Issuer.Name, account.Name)}
		}
		config.Accounts = append(config.Accounts, account)
	}
	return config, nil
}

func parseAccount(settings Settings, issuers []oidcissuer.Issuer, entry string) (Account, error) {
	fields := strings.Split(entry, "=")
	if len(fields) != 3 {
		return Account{}, fmt.Errorf("an entry is %s<issuer name>:<account>=<principal>=<owner>, got %q", oidcissuer.AccountPrefix, entry)
	}
	named, principal, owner := fields[0], fields[1], fields[2]
	rest, _ := strings.CutPrefix(named, oidcissuer.AccountPrefix)
	if name, _, _ := strings.Cut(rest, ":"); name != "" && rest != named {
		listed := false
		for _, issuer := range issuers {
			listed = listed || issuer.Name == name
		}
		if !listed {
			return Account{}, fmt.Errorf("the account %q names the issuer %s, which %s does not name", named, name, settings.Issuers)
		}
	}
	issuer, value, err := oidcissuer.ParseAccount(named, issuers)
	if err != nil {
		return Account{}, err
	}
	if err := checkPrincipal(principal); err != nil {
		return Account{}, fmt.Errorf("the account %q: %w", named, err)
	}
	if settings.Owner == nil || !settings.Owner(owner) {
		return Account{}, fmt.Errorf("the account %q names the owner %q, and an owner is %s", named, owner, settings.OwnerForm)
	}
	return Account{Issuer: issuer, Name: value, Principal: principal, Owner: owner}, nil
}

// checkPrincipal refuses a principal that is not person:<login>, with a login in its canonical
// form (lowercase, no white space and no ':'), or project:<KEY> of one project key.
func checkPrincipal(principal string) error {
	if person, ok := strings.CutPrefix(principal, PersonPrefix); ok {
		if person == "" || person != strings.ToLower(person) || strings.ContainsAny(person, ": \t\r\n") || strings.ContainsFunc(person, nonPrintable) {
			return fmt.Errorf("the principal %q names no login: %s<login>, lowercase, with no white space or ':'", principal, PersonPrefix)
		}
		return nil
	}
	if project, ok := strings.CutPrefix(principal, ProjectPrefix); ok {
		if err := oauthwire.ValidProjects([]string{project}); err != nil {
			return fmt.Errorf("the principal %q: %w", principal, err)
		}
		return nil
	}
	return fmt.Errorf("the principal %q is neither %s<login> nor %s<KEY>: each account acts as exactly one person or one project", principal, PersonPrefix, ProjectPrefix)
}

func nonPrintable(r rune) bool { return r < 0x21 || r == 0x7f }

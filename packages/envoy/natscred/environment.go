package natscred

import (
	"fmt"
	"os"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/redact"
)

// The variables a process names its NATS credential with: its user's nkey seed, as a file holding
// the seed or as the seed itself, or a service's platform identity token for a hub whose
// connections the auth service admits (internal/cipher/natscallout), as a file holding the token
// (a projected Kubernetes ServiceAccount token) or as the audience this VM's Google identity token
// is minted for. They are exported for what writes or checks a process's environment.
const (
	NkeySeedFileEnvVar          = "NATS_NKEY_SEED_FILE"
	NkeySeedEnvVar              = "NATS_NKEY_SEED"
	ServiceTokenFileEnvVar      = "NATS_SERVICE_TOKEN_FILE"
	ServiceGoogleAudienceEnvVar = "NATS_SERVICE_GOOGLE_AUDIENCE"
)

type Option func(*fromEnvironment)

type fromEnvironment struct {
	keeperClock clock.Clock
}

// KeepingOn has a service credential's Keeper read the time from c and wait on c: its wait for a
// token's renewal and its waits between tries. It is for a test, which hands it a fake
// (clocktest), reads what the Keeper has armed on it and moves the fake past a wait rather than
// wait it out. nil, like no KeepingOn, is the process's clock (clock.Real). No deployment sets it.
func KeepingOn(c clock.Clock) Option {
	return func(e *fromEnvironment) { e.keeperClock = c }
}

// FromEnvironment is the NATS credential the environment names, and its keeper when it is a
// service credential. It reads credential files but never connects, starts a keeper or asks an
// issuer for a token. A service variable beside any other credential is an error naming both;
// the two seed variables keep their file-first rule. Neither set is no credential.
func FromEnvironment(lookup func(string) (string, bool), options ...Option) (nats.Option, Keeper, error) {
	var with fromEnvironment
	for _, option := range options {
		option(&with)
	}
	set := func(names ...string) []string {
		var named []string
		for _, name := range names {
			if _, ok := lookup(name); ok {
				named = append(named, name)
			}
		}
		return named
	}
	services, seeds := set(ServiceTokenFileEnvVar, ServiceGoogleAudienceEnvVar), set(NkeySeedFileEnvVar, NkeySeedEnvVar)
	switch {
	case len(services) == 2:
		return nil, nil, fmt.Errorf("%s and %s are both set; a process connects to NATS as one identity, so set one", services[0], services[1])
	case len(services) == 1 && len(seeds) > 0:
		return nil, nil, fmt.Errorf("%s and %s are both set; a process connects to NATS as one identity, so set one", services[0], seeds[0])
	}
	if file, ok := lookup(ServiceTokenFileEnvVar); ok {
		if file == "" {
			return nil, nil, fmt.Errorf("%s is set but empty", ServiceTokenFileEnvVar)
		}
		reader := ServiceFile(file, ServiceTokenFileEnvVar)
		if _, err := reader.Read(); err != nil {
			return nil, nil, err
		}
		option, keeper := serviceCredentialOf(reader, ServiceUser, with.keeperClock)
		return option, keeper, nil
	}
	if audience, ok := lookup(ServiceGoogleAudienceEnvVar); ok {
		if strings.TrimSpace(audience) == "" {
			return nil, nil, fmt.Errorf("%s is set but empty", ServiceGoogleAudienceEnvVar)
		}
		option, keeper := serviceCredentialOf(ServiceGoogle(strings.TrimSpace(audience), ServiceGoogleAudienceEnvVar), ServiceUser, with.keeperClock)
		return option, keeper, nil
	}
	option, err := nkeyCredential(lookup)
	return option, nil, err
}

// nkeyCredential is the nkey user FromEnvironment names when no service token is set: the trimmed
// contents of the file NATS_NKEY_SEED_FILE names, else NATS_NKEY_SEED. A set variable is
// authoritative, and the file pointer wins over the seed: an empty pointer, or a missing,
// unreadable or blank file, is an error naming the variable, never a fallback to NATS_NKEY_SEED or
// to no credential (Legion's X_FILE rule, the Legion daemon's config.ReadSecretPointer); so is a
// blank NATS_NKEY_SEED, and a seed that is not a user nkey seed. A file that could not be read is
// named by the variable and the system's reason alone (redact.File), never by its path or the
// error's own text, which repeats it: the path is where a person who pasted the seed itself put
// it. A file that was read is named by its path too. Neither set is a nil option. No error carries
// the seed.
// Deploy order: a process gets a seed only after its server has nkey users (the SRE's stage 1, with
// the no_auth_user fallback); a server with no users sends no nonce, and nats.go then refuses the
// nkey ("nats: nkeys not supported by the server") rather than connecting without it.
func nkeyCredential(lookup func(string) (string, bool)) (nats.Option, error) {
	var seed, source string
	if file, set := lookup(NkeySeedFileEnvVar); set {
		if file == "" {
			return nil, fmt.Errorf("%s is set but empty", NkeySeedFileEnvVar)
		}
		contents, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("%s names a file that could not be read: %w", NkeySeedFileEnvVar, redact.File(err))
		}
		seed = strings.TrimSpace(string(contents))
		if seed == "" {
			return nil, fmt.Errorf("%s names %s, which is empty", NkeySeedFileEnvVar, file)
		}
		source = fmt.Sprintf("%s (%s)", NkeySeedFileEnvVar, file)
	} else if value, set := lookup(NkeySeedEnvVar); set {
		seed = strings.TrimSpace(value)
		if seed == "" {
			return nil, fmt.Errorf("%s is set but empty", NkeySeedEnvVar)
		}
		source = NkeySeedEnvVar
	} else {
		return nil, nil
	}
	user, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		return nil, fmt.Errorf("%s does not hold a valid nkey seed: %w", source, err)
	}
	public, err := user.PublicKey()
	if err != nil {
		return nil, fmt.Errorf("%s does not hold a valid nkey seed: %w", source, err)
	}
	if !nkeys.IsValidPublicUserKey(public) {
		return nil, fmt.Errorf("%s holds an nkey seed that is not a user's (public key %s)", source, public)
	}
	return nats.Nkey(public, user.Sign), nil
}

// CredentialName names the NATS user the environment names its credential as (FromEnvironment), for
// the line an operator reads to find the user a server refused: "nkey user" and the public key of
// a seed (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED), the variable that names a service's token, "no
// credential" when none is set, and the reason a credential is unusable. It never carries a seed
// or a token: nats.Nkey keeps the public key in the options it sets, which is all this reads of
// the seed's option.
func CredentialName(environment func(string) (string, bool)) string {
	option, _, err := FromEnvironment(environment)
	switch {
	case err != nil:
		return "an unusable credential (" + err.Error() + ")"
	case option == nil:
		return "no credential"
	}
	if file, set := environment(ServiceTokenFileEnvVar); set {
		return "the service token " + ServiceTokenFileEnvVar + " names (" + file + ")"
	}
	if audience, set := environment(ServiceGoogleAudienceEnvVar); set {
		return "the Google identity token for the audience " + strings.TrimSpace(audience)
	}
	var options nats.Options
	if err := option(&options); err != nil || options.Nkey == "" {
		return "an nkey user whose public key could not be read"
	}
	return "nkey user " + options.Nkey
}

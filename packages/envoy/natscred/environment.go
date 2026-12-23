package natscred

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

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

// FromEnvironment is the NATS credential the environment names, and its keeper when it is a
// service credential. It reads credential files but never connects, starts a keeper or asks an
// issuer for a token. It judges each credential's own value first (Credentials): a refused one is
// the error, naming its variable alone, since unsetting it may leave one credential. A service
// credential beside any other credential it takes is an error naming both. Neither set is no
// credential.
func FromEnvironment(lookup func(string) (string, bool)) (nats.Option, Keeper, error) {
	credentials := Credentials(lookup)
	for _, credential := range credentials {
		if credential.Err != nil {
			return nil, nil, credential.Err
		}
	}
	switch len(credentials) {
	case 0:
		return nil, nil, nil
	case 1:
		option, keeper := credentials[0].build()
		return option, keeper, nil
	}
	return nil, nil, fmt.Errorf("%s and %s are both set; a process connects to NATS as one identity, so set one", credentials[0].Variables[0], credentials[1].Variables[0])
}

// Credential is one NATS credential the environment sets, judged on its own value as
// FromEnvironment reads it.
type Credential struct {
	// Variables are the variables that set it: one, or for the nkey seed both seed variables
	// where both are set and the file is taken, NkeySeedFileEnvVar first, since the file wins.
	Variables []string
	// Err is why its own value is refused, naming its variable; nil where it is taken.
	Err   error
	build func() (nats.Option, Keeper)
}

// ErrEmptyFile is the refusal of a seed file that was read and holds nothing, so a caller can
// class it as an empty file.
var ErrEmptyFile = errors.New("empty")

// Credentials is each NATS credential the environment sets, judged on its own value, in the
// order FromEnvironment names them: the service token file, the Google audience, then the nkey
// seed, which NkeySeedFileEnvVar names or else NkeySeedEnvVar holds (nkeyCredential). Beside a
// refused seed file, whose fix to unset leaves NkeySeedEnvVar's own value, that value is judged as
// a credential of its own where it is taken; a refused one is not named, since a seed file that
// is fixed wins over it. Two or more whose own values are taken are a conflict, since a service
// credential is one identity of its own and the seed variables name one user. It reads the token
// file and the seed file each once, and builds nothing.
func Credentials(lookup func(string) (string, bool)) []Credential {
	var credentials []Credential
	if file, ok := lookup(ServiceTokenFileEnvVar); ok {
		credential := Credential{Variables: []string{ServiceTokenFileEnvVar}}
		reader := ServiceFile(file, ServiceTokenFileEnvVar)
		if file == "" {
			credential.Err = fmt.Errorf("%s is set but empty", ServiceTokenFileEnvVar)
		} else if _, err := reader.Read(); err != nil {
			credential.Err = err
		}
		credential.build = func() (nats.Option, Keeper) { return Service(reader) }
		credentials = append(credentials, credential)
	}
	if audience, ok := lookup(ServiceGoogleAudienceEnvVar); ok {
		credential := Credential{Variables: []string{ServiceGoogleAudienceEnvVar}}
		audience = strings.TrimSpace(audience)
		if audience == "" {
			credential.Err = fmt.Errorf("%s is set but empty", ServiceGoogleAudienceEnvVar)
		}
		credential.build = func() (nats.Option, Keeper) {
			return Service(ServiceGoogle(audience, ServiceGoogleAudienceEnvVar))
		}
		credentials = append(credentials, credential)
	}
	var seeds []string
	for _, name := range []string{NkeySeedFileEnvVar, NkeySeedEnvVar} {
		if _, ok := lookup(name); ok {
			seeds = append(seeds, name)
		}
	}
	if len(seeds) > 0 {
		option, err := nkeyCredential(lookup)
		if err != nil && len(seeds) == 2 {
			credentials = append(credentials, Credential{Variables: seeds[:1], Err: err})
			withoutFile := func(name string) (string, bool) {
				if name == NkeySeedFileEnvVar {
					return "", false
				}
				return lookup(name)
			}
			if option, err = nkeyCredential(withoutFile); err != nil {
				return credentials
			}
			seeds = seeds[1:]
		}
		credentials = append(credentials, Credential{Variables: seeds, Err: err, build: func() (nats.Option, Keeper) { return option, nil }})
	}
	return credentials
}

// nkeyCredential is the nkey user the seed variables name: the trimmed contents of the file
// NATS_NKEY_SEED_FILE names, else NATS_NKEY_SEED. A set variable is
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
			return nil, fmt.Errorf("%s names %s, which is %w", NkeySeedFileEnvVar, file, ErrEmptyFile)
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

package natscred

import (
	"encoding/json"
	"fmt"
	"log/slog"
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
// is minted for. They are exported for what writes or checks a process's environment, and for a
// caller that reads them into a Credential itself.
const (
	NkeySeedFileEnvVar          = "NATS_NKEY_SEED_FILE"
	NkeySeedEnvVar              = "NATS_NKEY_SEED"
	ServiceTokenFileEnvVar      = "NATS_SERVICE_TOKEN_FILE"
	ServiceGoogleAudienceEnvVar = "NATS_SERVICE_GOOGLE_AUDIENCE"
)

// Credential is a NATS credential as the four credential variables (NATS_NKEY_SEED_FILE,
// NATS_NKEY_SEED, NATS_SERVICE_TOKEN_FILE, NATS_SERVICE_GOOGLE_AUDIENCE) name it. A caller that
// read them itself, as envoy-dispatch's settings do, builds one and hands it to its connections,
// which then read none of them; FromEnvironment reads the environment into one
// (EnvironmentCredential). Either goes through the one rule of Option. The zero value names no
// credential. fmt and slog print it as the variables it was read from alone (String), never the
// seed or a file's path.
type Credential struct {
	// Seed is the nkey seed the caller read, SeedVariable is the variable it came from
	// (NkeySeedFileEnvVar or NkeySeedEnvVar), and SeedSet reports whether a seed variable was set.
	Seed         string
	SeedVariable string
	SeedSet      bool

	// ServiceTokenFile is the path from NATS_SERVICE_TOKEN_FILE, and ServiceTokenFileSet reports
	// whether that variable was set.
	ServiceTokenFile    string
	ServiceTokenFileSet bool

	// ServiceGoogleAudience is the value from NATS_SERVICE_GOOGLE_AUDIENCE, and
	// ServiceGoogleAudienceSet reports whether that variable was set.
	ServiceGoogleAudience    string
	ServiceGoogleAudienceSet bool

	// seedFile is the file the environment's NATS_NKEY_SEED_FILE names (EnvironmentCredential),
	// which Option reads the seed from only once it has refused a second identity, and names in a
	// refusal of what the file holds. Empty, Seed is the seed itself, as a caller hands it; so an
	// empty NATS_NKEY_SEED_FILE is a seed variable set but empty.
	seedFile string
}

// FromEnvironment is the NATS credential the environment names, and its keeper when it is a
// service credential: Option of the Credential lookup's credential variables name.
func FromEnvironment(lookup func(string) (string, bool)) (nats.Option, Keeper, error) {
	return EnvironmentCredential(lookup).Option()
}

// EnvironmentCredential is the Credential that lookup's four credential variables name: the seed's
// variable is NATS_NKEY_SEED_FILE when it is set, the file winning over NATS_NKEY_SEED as it
// always has. It opens no file.
func EnvironmentCredential(lookup func(string) (string, bool)) Credential {
	var c Credential
	c.ServiceTokenFile, c.ServiceTokenFileSet = lookup(ServiceTokenFileEnvVar)
	c.ServiceGoogleAudience, c.ServiceGoogleAudienceSet = lookup(ServiceGoogleAudienceEnvVar)
	if file, set := lookup(NkeySeedFileEnvVar); set {
		c.SeedVariable, c.SeedSet, c.seedFile = NkeySeedFileEnvVar, true, file
	} else if seed, set := lookup(NkeySeedEnvVar); set {
		c.Seed, c.SeedVariable, c.SeedSet = seed, NkeySeedEnvVar, true
	}
	return c
}

// Option is the nats.Option a connection presents c with, nil for no credential, and the Keeper a
// service credential runs beside each connection, which its caller starts. A service token
// (ServiceTokenFileEnvVar, ServiceGoogleAudienceEnvVar) is presented through Service; a seed as an
// nkey user (nkey). A process connects as one identity, so a service variable set beside any other
// credential variable is an error naming both, never a choice between them. The service token's
// path is read as it is set, as the environment has always given it, so only an empty one is
// refused as set but empty; the audience and the seed are trimmed, and white space alone is
// refused as set but empty. Neither set is no credential, as every connection was before servers
// required one. It reads credential files but never connects, starts a keeper or asks an issuer
// for a token. No error carries a seed or a token.
func (c Credential) Option() (nats.Option, Keeper, error) {
	if named := c.variables(); len(named) > 1 {
		return nil, nil, fmt.Errorf("%s and %s are both set; a process connects to NATS as one identity, so set one", named[0], named[1])
	}
	switch {
	case c.ServiceTokenFileSet:
		if c.ServiceTokenFile == "" {
			return nil, nil, fmt.Errorf("%s is set but empty", ServiceTokenFileEnvVar)
		}
		reader := ServiceFile(c.ServiceTokenFile, ServiceTokenFileEnvVar)
		if _, err := reader.Read(); err != nil {
			return nil, nil, err
		}
		option, keeper := Service(reader)
		return option, keeper, nil
	case c.ServiceGoogleAudienceSet:
		audience := strings.TrimSpace(c.ServiceGoogleAudience)
		if audience == "" {
			return nil, nil, fmt.Errorf("%s is set but empty", ServiceGoogleAudienceEnvVar)
		}
		option, keeper := Service(ServiceGoogle(audience, ServiceGoogleAudienceEnvVar))
		return option, keeper, nil
	case c.SeedSet:
		option, err := c.nkey()
		return option, nil, err
	}
	return nil, nil, nil
}

// StaticUser reports whether c connects to NATS as an nkey user, a seed with no service token: a
// user whose grant is the hub's own configuration, not the auth service's answer
// (internal/cipher/natscallout). Such a grant holds no call the auth service alone grants, the
// private-projects bucket's among them, so a caller that would make one asks nothing.
func (c Credential) StaticUser() bool {
	return c.SeedSet && !c.ServiceTokenFileSet && !c.ServiceGoogleAudienceSet
}

// variables are the credential variables set where c was read: the service token's, the
// audience's, then the seed's (seedVariable). Only the seed's is not a service's, so two or more
// are two identities.
func (c Credential) variables() []string {
	var named []string
	if c.ServiceTokenFileSet {
		named = append(named, ServiceTokenFileEnvVar)
	}
	if c.ServiceGoogleAudienceSet {
		named = append(named, ServiceGoogleAudienceEnvVar)
	}
	if c.SeedSet {
		named = append(named, c.seedVariable())
	}
	return named
}

// seedVariable is the variable c's seed came from, NATS_NKEY_SEED where a caller named none.
func (c Credential) seedVariable() string {
	if c.SeedVariable == "" {
		return NkeySeedEnvVar
	}
	return c.SeedVariable
}

// String names the variables c was read from, as "NATS credential from NATS_NKEY_SEED_FILE", or
// "no NATS credential", and never a value: a %v or %+v of c, or of a value that holds it, prints
// neither the seed nor a file's path.
func (c Credential) String() string {
	named := c.variables()
	if len(named) == 0 {
		return "no NATS credential"
	}
	return "NATS credential from " + strings.Join(named, " and ")
}

// GoString is String, so a %#v of c, or of a value that holds it, prints neither the seed nor a
// file's path either.
func (c Credential) GoString() string {
	return c.String()
}

// LogValue is String, so slog.Any of c writes neither the seed nor a file's path.
func (c Credential) LogValue() slog.Value {
	return slog.StringValue(c.String())
}

// MarshalJSON is String as a JSON string: slog's JSON handler, the one logging.NewCloudHandler
// makes, writes a value that holds c, as envoy-dispatch's boot settings hold theirs, through
// encoding/json, which reads no LogValue inside it.
func (c Credential) MarshalJSON() ([]byte, error) {
	return json.Marshal(c.String())
}

// nkey is the nkey user c's seed names: the trimmed contents of the file the environment's
// NATS_NKEY_SEED_FILE names (seedFile), else the trimmed seed a caller handed or NATS_NKEY_SEED
// holds. A set variable is authoritative: an empty pointer, a missing, unreadable or blank file,
// or a blank seed is an error naming the variable, never a fallback to NATS_NKEY_SEED or to no
// credential (Legion's X_FILE rule, the Legion daemon's config.ReadSecretPointer); so is a seed
// that is not a user nkey seed. A file that could not be read is named by the variable and the
// system's reason alone (redact.File), never by its path or the error's own text, which repeats
// it: the path is where a person who pasted the seed itself put it. A file that was read is named
// by its path too, and a handed seed by its variable alone. No error carries the seed.
// Deploy order: a process gets a seed only after its server has nkey users (the SRE's stage 1, with
// the no_auth_user fallback); a server with no users sends no nonce, and nats.go then refuses the
// nkey ("nats: nkeys not supported by the server") rather than connecting without it.
func (c Credential) nkey() (nats.Option, error) {
	variable := c.seedVariable()
	if c.seedFile == "" {
		seed := strings.TrimSpace(c.Seed)
		if seed == "" {
			return nil, fmt.Errorf("%s is set but empty", variable)
		}
		return nkeyOption(seed, variable)
	}
	contents, err := os.ReadFile(c.seedFile)
	if err != nil {
		return nil, fmt.Errorf("%s names a file that could not be read: %w", variable, redact.File(err))
	}
	seed := strings.TrimSpace(string(contents))
	if seed == "" {
		return nil, fmt.Errorf("%s names %s, which is empty", variable, c.seedFile)
	}
	return nkeyOption(seed, fmt.Sprintf("%s (%s)", variable, c.seedFile))
}

// nkeyOption parses seed as a user nkey seed and returns its nats.Option, naming source and never
// the seed when it is invalid or not a user's.
func nkeyOption(seed, source string) (nats.Option, error) {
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

// CredentialName names the NATS user the environment names its credential as
// (EnvironmentCredential), for the line an operator reads to find the user a server refused: "nkey
// user" and the public key of a seed (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED), the variable that
// names a service's token, "no credential" when none is set, and the reason a credential is
// unusable. It never carries a seed or a token: nats.Nkey keeps the public key in the options it
// sets, which is all this reads of the seed's option.
func CredentialName(environment func(string) (string, bool)) string {
	c := EnvironmentCredential(environment)
	option, _, err := c.Option()
	switch {
	case err != nil:
		return "an unusable credential (" + err.Error() + ")"
	case option == nil:
		return "no credential"
	case c.ServiceTokenFileSet:
		return "the service token " + ServiceTokenFileEnvVar + " names (" + c.ServiceTokenFile + ")"
	case c.ServiceGoogleAudienceSet:
		return "the Google identity token for the audience " + strings.TrimSpace(c.ServiceGoogleAudience)
	}
	var options nats.Options
	if err := option(&options); err != nil || options.Nkey == "" {
		return "an nkey user whose public key could not be read"
	}
	return "nkey user " + options.Nkey
}

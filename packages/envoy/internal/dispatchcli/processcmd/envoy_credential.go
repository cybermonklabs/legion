package processcmd

import (
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

const credentialPrefix = "dispatch envoy-credential: "

var credentialHelp = strings.Join([]string{
	"Usage: dispatch envoy-credential --method <method> --url <url> [--session <id>]",
	"",
	"Print the authentication headers for one request to the Envoy listener.",
	"",
	"Run this command for each request. Save its output to a private file and pass it to curl with -H @<file>.",
	"Each line has the form Name: value. For a broker token, the output includes Authorization and DPoP headers.",
	"The DPoP proof is valid for the given method and URL.",
	"",
	"Flags:",
	"  --method <method>",
	"      Give the request method, such as GET or POST.",
	"  --url <url>",
	"      Give the full request URL. Match the configured Envoy listener's origin (scheme, host and port).",
	"  --session <id>",
	"      Give the session ID the request acts for, such as source_session when sending a message.",
	"      Omit it if the request acts for no session.",
	"",
	"The command uses Envoy's shell settings. Set ENVOY_CONFIG_FILE to select an envoy.json file.",
	"ENVOY_URL overrides envoy.url for the listener address.",
	"Bearer lookup order: ENVOY_TOKEN_FILE, ENVOY_TOKEN, then envoy.token for the configured listener.",
	"AGENT_SECRETS_MACHINE_IDENTITY=token-file skips bearer lookup.",
	"Without a bearer, the command uses the secrets broker if it can use the machine identity or a person's sign-in.",
	"No Dispatch host or session is required.",
	"",
	"Exit codes:",
	"  0  The command printed the headers.",
	"  1  The command could not mint a credential. Read the error on standard error.",
	"  3  No bearer or broker route is available. Standard output is empty. Read the reason on standard error.",
	"  2  Invalid arguments, Envoy is off, or the request URL has a different origin from the listener.",
	"",
	"Example: dispatch envoy-credential --method POST --url http://127.0.0.1:9020/v1/messages/send",
	"",
}, "\n")

func addEnvoyCredential(r dispatchcli.Registrar) {
	cmd := &cobra.Command{
		Use:                "envoy-credential",
		Short:              "Print the authentication headers for one request to the Envoy listener",
		Hidden:             true,
		DisableFlagParsing: true,
	}
	r.Add(r.Root(), cmd, dispatchcli.Command{
		Declaration: clikit.Declaration{
			Kind:        clikit.Protocol,
			Source:      "local: today's envoy-credential, kept for the Bash envoy until that script is gone",
			Description: "Print the authentication headers for one request to the Envoy listener. The old form of dispatch envoy-request sign, which runs as today.",
			Input:       "--method and --url are required; --session is optional.",
			Output:      "One Name: value line for each header on stdout.",
			Errors:      "The credential could not be minted.",
			ExitCodes:   []clikit.Exit{{Code: noCredentialExit, Meaning: "No bearer or broker route is available."}},
			Authority:   "Local: it asks no Dispatch server.",
			Right:       clikit.NoRight,
			Examples: []clikit.Example{
				{Command: "dispatch envoy-credential --method POST --url http://127.0.0.1:9020/v1/messages/send", Class: "fake"},
			},
		},
		Run: runEnvoyCredential,
	})
}

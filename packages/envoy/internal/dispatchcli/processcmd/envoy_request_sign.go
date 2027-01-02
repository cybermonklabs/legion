package processcmd

import (
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/spf13/cobra"
)

const signPrefix = "dispatch envoy-request sign: "

func addEnvoyRequestSign(r dispatchcli.Registrar) {
	group := r.Group("envoy-request", "Sign requests to the Envoy listener")
	cmd := &cobra.Command{
		Use:   "sign --method M --url U [--session S]",
		Short: "Print the authentication headers for one request to the Envoy listener",
	}
	cmd.Flags().String("method", "", "The request method, such as GET or POST")
	cmd.Flags().String("url", "", "The full request URL, at the origin (scheme, host and port) of the configured Envoy listener")
	cmd.Flags().String("session", "", "The session the request acts for, such as source_session when sending a message; omit it for a request that acts for no session")
	r.Add(group, cmd, dispatchcli.Command{
		Declaration: clikit.Declaration{
			Kind:   clikit.Protocol,
			Source: "local: the new form of envoy-credential (packages/envoy-client/src/dispatch-commands/envoy-credential.ts)",
			Description: "Print the authentication headers for one request to the Envoy listener. " +
				"It replaces dispatch envoy-credential, with the same flags, output lines, exit codes and 20-second mint deadline. " +
				"Run it for each request, save its output to a private file and pass it to curl with -H @<file>. " +
				"Each line has the form Name: value: Authorization: Bearer TOKEN alone, or Authorization: DPoP TOKEN and then DPoP: PROOF, a proof valid for the given method and URL. " +
				"It uses Envoy's shell settings: ENVOY_CONFIG_FILE selects an envoy.json file, and ENVOY_URL overrides envoy.url for the listener address. " +
				"Bearer lookup order: ENVOY_TOKEN_FILE, ENVOY_TOKEN, then envoy.token for the configured listener; AGENT_SECRETS_MACHINE_IDENTITY=token-file skips bearer lookup. " +
				"Without a bearer, it trades at the secrets broker with the machine identity. No Dispatch host or session is required.",
			Input:  "--method and --url are required, each as --flag value or --flag=value; a repeated flag keeps its last value, and an empty value is refused. No stdin, no -file twin and no --dry-run.",
			Output: "One Name: value line for each header on stdout. Standard output is empty on every exit but 0.",
			Errors: "The credential could not be minted; the reason is on stderr, after the prefix dispatch envoy-request sign: .",
			ExitCodes: []clikit.Exit{
				{Code: noCredentialExit, Meaning: "No bearer and no broker route is available. Standard output is empty; the reason is on stderr."},
			},
			Authority: "Local: it reads Envoy's settings and the machine identity and asks no Dispatch server. Exit 2 also covers Envoy being off and a --url at another origin than the listener.",
			Right:     clikit.NoRight,
			Examples: []clikit.Example{
				{Command: "dispatch envoy-request sign --method POST --url http://127.0.0.1:9020/v1/messages/send", Class: "fake"},
			},
		},
		Run: runEnvoyRequestSign,
	})
}

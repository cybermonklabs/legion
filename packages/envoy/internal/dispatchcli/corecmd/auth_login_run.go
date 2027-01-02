package corecmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatchcli"
	"github.com/sjawhar/envoy/internal/redact"
)

type authLoginOutput struct {
	CredentialID string   `json:"credential_id"`
	ExpiresAt    string   `json:"expires_at"`
	Scopes       []string `json:"scopes"`
}

func runAuthLogin(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	for _, name := range []string{"DISPATCH_BROKER_TOKEN_FILE", "DISPATCH_BROKER_DPOP_KEY_FILE"} {
		if strings.TrimSpace(x.Getenv(name)) != "" {
			return clikit.Usage("Unset " + name + " before running dispatch auth login. That file selects a credential for this shell.")
		}
	}
	cmd := x.Command()
	flags := cmd.Flags()
	device, _ := flags.GetBool("device")
	if !device {
		return clikit.Usage("Use --device to sign in through the broker.")
	}
	person, _ := flags.GetString("person")
	if !flags.Changed("person") {
		person = x.Getenv("AGENT_SECRETS_PERSON")
	}
	var scopes []string
	if flags.Changed("scope") {
		word, _ := flags.GetString("scope")
		if strings.TrimSpace(word) == "none" {
			scopes = []string{}
		} else {
			scopes = strings.Split(word, ",")
			for i := range scopes {
				scopes[i] = strings.TrimSpace(scopes[i])
			}
		}
	}
	reason, _ := flags.GetString("reason")
	path, err := cipherclient.DeviceLoginFile(x.Getenv)
	if err != nil {
		return clikit.Usage(err.Error())
	}
	host, err := os.Hostname()
	if err != nil {
		return clikit.Failure(clikit.Problem{Code: "DEVICE_LOGIN_FAILED", Detail: "Could not read the name of this machine."})
	}
	started, err := cipherclient.StartBrokerDeviceLogin(ctx, cipherclient.BrokerDeviceLoginOptions{
		Broker: cipheraddr.New(x.Getenv(cipherclient.BrokerURLVar)), Path: path, Person: person, Host: host,
		Scopes: scopes, Reason: reason, Clock: x.Clock(), UserAgent: cmd.Root().Name() + "/" + cmd.Root().Version + " auth login",
	})
	if err != nil {
		var usage *cipherclient.DeviceLoginUsageError
		if errors.As(err, &usage) {
			return clikit.Usage(usage.Error())
		}
		return clikit.Failure(clikit.Problem{Code: "DEVICE_LOGIN_FAILED", Detail: err.Error()})
	}
	page := started.VerificationURI
	if started.VerificationURIComplete != "" {
		page = started.VerificationURIComplete
	}
	progress := cmd.ErrOrStderr()
	if _, err := fmt.Fprintf(progress, "Open %s and enter code %s. The code expires at %s.\n",
		redact.URL(page), started.UserCode, started.ExpiresAt.UTC().Format(time.RFC3339)); err != nil {
		return clikit.Failure(clikit.Problem{Code: "DEVICE_LOGIN_FAILED", Detail: "Could not print the device verification instructions."})
	}
	approved, err := started.Finish(ctx)
	if err != nil {
		return clikit.Failure(clikit.Problem{Code: "DEVICE_LOGIN_FAILED", Detail: err.Error()})
	}
	if err := x.State().SaveRights(heldScopeRights(approved.Scopes, false)); err != nil {
		return clikit.Failure(clikit.Problem{Code: "SAVE_RIGHTS_FAILED", Detail: fmt.Sprintf("Credential %s was saved, but its rights could not be saved: %v", approved.CredentialID, err)})
	}
	if approved.LockWarning != "" {
		fmt.Fprintln(progress, approved.LockWarning)
	}
	if approved.Replaced != "" && approved.Replaced != approved.CredentialID {
		fmt.Fprintf(progress, "The earlier credential %s remains live until it expires or is revoked in Machine logins.\n", approved.Replaced)
	}
	if strings.TrimSpace(x.Getenv(cipherclient.IdentityVar)) != cipherclient.IdentityDeviceLogin {
		fmt.Fprintf(progress, "Set %s=%s in the sessions that should use this login.\n", cipherclient.IdentityVar, cipherclient.IdentityDeviceLogin)
	}
	result := authLoginOutput{
		CredentialID: approved.CredentialID, ExpiresAt: approved.ExpiresAt.UTC().Format(time.RFC3339), Scopes: approved.Scopes,
	}
	body, err := json.Marshal(result)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("Approved. Saved device credential %s, which expires at %s.\n", result.CredentialID, result.ExpiresAt)
	if approved.Scopes != nil {
		names := strings.Join(approved.Scopes, ", ")
		if names == "" {
			names = "none"
		}
		text += "Approved Dispatch scopes: " + names + ".\n"
	}
	return x.Print(clikit.Interactive, append(body, '\n'), text)
}

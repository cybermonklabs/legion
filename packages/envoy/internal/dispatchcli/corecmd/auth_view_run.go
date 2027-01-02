package corecmd

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/access"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runAuthView(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	identity, err := x.Session(ctx)
	if err != nil {
		return err
	}
	var me access.MeV2
	answer, err := x.Step(ctx, "read-identity", dispatchcli.StepInput{}, &me)
	if err != nil {
		return err
	}
	if (me.Kind != "user" && me.Kind != "agent") || me.Scopes == nil {
		return clikit.Failure(clikit.Problem{Code: "INVALID_IDENTITY", Detail: "Dispatch sent no usable caller identity and scopes."})
	}
	rights := heldScopeRights(me.Scopes, me.SignInRequired)
	if err := x.State().SaveRights(rights); err != nil {
		return clikit.Failure(clikit.Problem{Code: "SAVE_RIGHTS_FAILED", Detail: fmt.Sprintf("Could not save the Dispatch credential's rights: %v", err)})
	}
	session := identity.Session
	if me.Session != nil {
		session = *me.Session
	}
	if session == "" {
		session = "none"
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Session: %s\n", session)
	if me.Person != nil {
		fmt.Fprintf(&text, "Person: %s\n", *me.Person)
	}
	if me.Service != nil {
		fmt.Fprintf(&text, "Service: %s\n", *me.Service)
	}
	if me.Project != nil {
		fmt.Fprintf(&text, "Project: %s\n", *me.Project)
	}
	scopes := strings.Join(me.Scopes, ", ")
	if scopes == "" {
		scopes = "none"
	}
	fmt.Fprintf(&text, "Scopes: %s\n", scopes)
	if me.SignInRequired {
		text.WriteString("Sign in with dispatch auth login --device before writing.\n")
	} else if me.Cut != nil {
		fmt.Fprintf(&text, "Read cut: %s\n", *me.Cut)
	}
	return x.Print(clikit.Resource, answer.Body, text.String())
}

func heldScopeRights(scopes []string, signInRequired bool) []clikit.Right {
	rights := make([]clikit.Right, 0, len(scopes))
	readOnly := signInRequired || slices.Contains(scopes, "read")
	for _, scope := range scopes {
		if !readOnly || scope == "read" {
			rights = append(rights, clikit.Right(scope))
		}
	}
	return rights
}

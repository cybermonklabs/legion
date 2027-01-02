// Package callers decides who may call the listener's /v1 routes: it reads the credentials that a
// listener takes from its settings, admits or refuses each request, and keeps with an admitted request
// what its credential proved.
package callers

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// Admission is what the credential of an admitted request proved. A route reads from it who calls;
// the headers that the caller sent are not proof.
type Admission struct {
	// Credential is one of the Credential constants.
	Credential string
	// Broker is whom a broker token acts as, and nil where another credential admitted the request.
	Broker *ciphertoken.Caller
	// Principal is the address or the service-account subject that an identity token proved.
	Principal string
	// Expires is zero for a credential that shows no end.
	Expires time.Time
	// Recheck asks the broker again about the token of a check wait, which outlives the answer that
	// admitted it. No other request has one.
	Recheck func(context.Context) error
}

type admittedKey struct{}

// WithAdmission returns ctx with the admission that AdmissionOf reads.
func WithAdmission(ctx context.Context, admission Admission) context.Context {
	return context.WithValue(ctx, admittedKey{}, admission)
}

// AdmissionOf returns the zero Admission for a request that did not come through Admit.
func AdmissionOf(r *http.Request) Admission {
	admission, _ := r.Context().Value(admittedKey{}).(Admission)
	return admission
}

// StillAuthorized returns an error that wraps ErrNoLongerAuthorized where the broker no longer admits
// the token as it did, another error where it could not tell, and ctx's cause once ctx has ended.
func (a Admission) StillAuthorized(ctx context.Context) error {
	if a.Recheck != nil {
		return waitForCheckAuthorization(ctx, func() error { return a.Recheck(ctx) })
	}
	if a.Broker != nil {
		return errors.New("the admitted broker credential has no refresh check")
	}
	return nil
}

func waitForCheckAuthorization(ctx context.Context, check func() error) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	checked := make(chan error, 1)
	go func() {
		if ctx.Err() == nil {
			checked <- check()
		}
	}()
	select {
	case err := <-checked:
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func daemonCaller(r *http.Request) bool {
	return DaemonProject(r) != ""
}

// DaemonProject returns the one project whose Legion daemon the request's broker token proves its
// caller to be, and "" for every other caller.
func DaemonProject(r *http.Request) string {
	caller := AdmissionOf(r).Broker
	if caller == nil || !caller.LegionStatus || caller.ProjectScope != ciphertoken.ProjectScopeNamed || len(caller.Projects) != 1 {
		return ""
	}
	project := caller.Projects[0]
	if project == "" || caller.Session != ciphertoken.LegionDaemonSessionPrefix+project {
		return ""
	}
	return project
}

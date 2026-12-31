package apiform

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type loneCRKey struct{}

// WithLoneCRs makes WarnLoneCR call warn in the request that ctx serves.
func WithLoneCRs(ctx context.Context, warn func(field string)) context.Context {
	return context.WithValue(ctx, loneCRKey{}, warn)
}

// WarnLoneCR warns that a field of a request holds a carriage return that no line feed follows.
func WarnLoneCR(ctx context.Context, field string, values ...string) {
	if warn, ok := ctx.Value(loneCRKey{}).(func(string)); ok && slices.ContainsFunc(values, pmdoc.HoldsALoneCR) {
		warn(field)
	}
}

// LoneCRWarner is WarnLoneCR of ctx, for a reader of fields that takes no request.
func LoneCRWarner(ctx context.Context) func(field string, values ...string) {
	return func(field string, values ...string) { WarnLoneCR(ctx, field, values...) }
}

// RefuseLongWriter refuses a session as the writer where its id is longer than the graph can name.
func RefuseLongWriter(writer model.Actor) error {
	if writer.Kind != "session" || graphstore.AddressFits(writer.ID) {
		return nil
	}
	return apicode.Refuse(apicode.ActorKind,
		"actor.id is %d bytes, past the %d bytes the id of a session that writes in its own name may hold",
		len(writer.ID), graphstore.MaxAddressBytes)
}

// ActingSession is a person who acts through the session that a body names in supplied. It refuses a
// body that names another session than the credential proved. Where the credential proved none, the
// session is the person's word, and mayName refuses one that they may not name. session is the one it
// accepted, or "" where the body names none.
func ActingSession(ctx context.Context, person model.Actor, supplied *model.Actor, mayName func(ctx context.Context, person model.Actor, session string) error) (acting model.Actor, session string, err error) {
	WarnActingSession(ctx, person, supplied)
	named := NamedSession(supplied)
	if person.Act == nil || named == "" {
		return person, "", nil
	}
	if person.Act.Session != "" && person.Act.Session != named {
		return model.Actor{}, "", apicode.Refuse(apicode.ActorSessionMismatch,
			"this request acts for a session of its own, and its actor names another session; GET /api/v1/whoami names the session its credential proved, and otherwise its session parameter names it")
	}
	if person.Act.Session == "" {
		if err := mayName(ctx, person, named); err != nil {
			return model.Actor{}, "", err
		}
	}
	act := *person.Act
	act.SessionProven = act.SessionProven && act.Session == named
	act.Session = named
	person.Act = &act
	return person, named, nil
}

// UnchangedActingSession is the session that a write which changes nothing names in supplied and acts
// through, or "" for none. mayName refuses it as in ActingSession. Such a write records no act, so a body
// that names another session than the credential proved is no refusal: it names none.
func UnchangedActingSession(ctx context.Context, person model.Actor, supplied *model.Actor, mayName func(ctx context.Context, person model.Actor, session string) error) (string, error) {
	named := NamedSession(supplied)
	if person.Act == nil || named == "" || person.Act.Session != "" && person.Act.Session != named {
		return "", nil
	}
	if person.Act.Session == "" {
		if err := mayName(ctx, person, named); err != nil {
			return "", err
		}
	}
	return named, nil
}

// NamedSession is the session that a body names in supplied, or "" where it names none.
func NamedSession(supplied *model.Actor) string {
	if supplied == nil || supplied.Kind != "session" {
		return ""
	}
	return strings.TrimSpace(supplied.ID)
}

// WarnActingSession is the warning of ActingSession alone, for a write that changes nothing.
func WarnActingSession(ctx context.Context, person model.Actor, supplied *model.Actor) {
	if person.Act != nil && supplied != nil && supplied.Kind == "session" {
		WarnLoneCR(ctx, "actor.id", supplied.ID)
	}
}

// PersonLogin is the person a credential acts for, as actingPerson records them: the cookie
// caller's own login, else the owner the credential names, in canonical form
// (model.CanonicalLogin); false for a credential that does not hold the person scope.
func PersonLogin(actor model.Actor) (string, bool) {
	if !actor.Credential.Holds(model.ScopePerson) {
		return "", false
	}
	person := actor.ID
	if actor.Owner != nil {
		person = *actor.Owner
	}
	return model.CanonicalLogin(person), true
}

// PersonPodRefusal is why a request of a person's pod is refused for that person.
func PersonPodRefusal(why string) string {
	return "this request's credential is a person's pod's token, which acts for its person but is not that person, and " +
		why + ": nothing was recorded"
}

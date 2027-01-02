package redact

import (
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const (
	projectKey    = `[A-Z][A-Z0-9]{1,15}`
	sessionName   = `[a-z0-9][a-z0-9/_=,-]{0,63}`
	fixedName     = `[^\s*>]{1,200}`
	brokerSession = `legion-daemon:(?:` + projectKey + `|[a-z0-9_-]{1,39}/[a-z0-9_-]{1,40})|ci-results:` + repository + `/` + workflow
	fixedSession  = `(?:` + sessionName + `|` + brokerSession + `)`
	orSession     = " or "
	repository    = `[A-Za-z0-9._-]{1,39}/[A-Za-z0-9._-]{1,40}`
	workflow      = `\.github/workflows/[A-Za-z0-9._-]{1,40}`
	webAddress    = `https?://[A-Za-z0-9.-]{1,100}(?::[0-9]{1,5})?(?:/[A-Za-z0-9._~/-]{0,100})?`
	kubeAccount   = `system:serviceaccount:[a-z0-9.-]{1,63}:[a-z0-9.-]{1,63}`
	emailAddress  = `[A-Za-z0-9._+-]{1,32}@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+`
	issuerName    = `'[a-z0-9-]{1,64}'`
	scopeName     = `[a-z][a-z0-9_-]{0,63}`
)

var refusalSlots = map[string]string{
	"account":      kubeAccount,
	"audience":     webAddress + `|[a-z0-9][a-z0-9-]{0,62}`,
	"bytes":        `[0-9]{1,6}`,
	"days":         `[0-9]{1,4}`,
	"duration":     `[0-9]{1,7}h[0-5]?[0-9]m[0-5]?[0-9](?:\.[0-9]{1,9})?s`,
	"fixedSession": fixedSession,
	"identity":     kubeAccount + `|` + repository + `/` + workflow + `|` + emailAddress,
	"key":          projectKey,
	"keys":         projectKey + `(?: ` + projectKey + `){0,16}`,
	"list":         projectKey + `|public(?:,` + projectKey + `){0,16}`,
	"machine":      `[a-z0-9][a-z0-9-]{0,62}`,
	"machines":     `[a-z0-9*\[\]-]{1,63}`,
	"mailbox":      emailAddress,
	"person":       emailAddress,
	"project":      `[a-z][a-z0-9-]{4,29}`,
	"ref":          `refs/[A-Za-z0-9._/-]{1,60}`,
	"refs":         `refs/[A-Za-z0-9._/*-]{1,60}(?:, refs/[A-Za-z0-9._/*-]{1,60}){0,9}`,
	"repository":   repository,
	"session":      fixedSession,
	"sessions":     fixedSession + `(?:` + orSession + fixedSession + `){0,14}`,
	"tokenRole":    `subject|actor`,
	"url":          webAddress,
	"workflow":     workflow,
}

var brokerRefusalSlots = map[string]string{
	"claim":        `[A-Za-z0-9_.:-]{1,64}`,
	"issuer":       issuerName,
	"issuers":      `\[` + issuerName + `(?: ` + issuerName + `)*\]`,
	"scope":        scopeName,
	"scopes":       scopeName + `(?:, ` + scopeName + `){0,7}`,
	"service":      `[A-Za-z0-9._-]{1,100}`,
	"session":      `[^'\s\p{Z}\p{C}]{1,200}`,
	"fixedSession": fixedName,
	"sessions":     fixedName + `(?: or ` + fixedName + `)*`,
}

const (
	sessionHeld      = "The session name '{session}' belongs to another identity"
	untilExpiry      = " it until {days} days after the last token minted under it expires"
	ownName          = ". Ask under a name of your own."
	orOwnName        = ", or ask under a name of your own."
	noEntry          = "The subject token was refused: exchange: no entry lists this identity: "
	claimAbsent      = "The subject token was refused: exchange: the subject token carries no such claim: "
	badSession       = "The subject token was refused: exchange: the request names an unusable session: "
	otherProjects    = "The subject token was refused: exchange: the request names projects other than the one its entry gives: "
	daemonOnly       = " a session that opens legion-daemon:, which only a Legion daemon's own entry fixes, so no request names one for itself."
	machineBad       = "The subject token was refused: exchange: the machine is not one the entry allows: {mailbox} presented a token minted "
	jobRun           = "a run of {repository} on {ref} ran a job written in {repository}/{workflow}@{ref}, "
	subjectRefusal   = "The subject token was refused: "
	policyRefusal    = subjectRefusal + "exchange: "
	needSession      = policyRefusal + "the request names no session and the entry fixes none: "
	entrySession     = policyRefusal + "the request names a session the entry does not fix: "
	tokensSession    = "'s tokens name the session "
	badSessionLength = " named a session of {bytes} bytes; " + sessionRule + "."
	sessionRule      = "a session name is printable, carries no whitespace, '*' or '>', and is at most {bytes} bytes"
	personPodRule    = "a session that opens pod/, which the broker gives a person's pod alone, named for that pod's UID, so no caller states one for itself."
	missingRequest   = "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed."
	invalidGrant     = "The provided authorization grant (e.g., authorization code, resource owner credentials) or refresh token is invalid, expired, revoked, does not match the redirection URI used in the authorization request, or was issued to another client."
	brokerBusy       = "The authorization server is currently unable to handle the request due to a temporary overloading or maintenance of the server."
	brokerFailed     = "The authorization server encountered an unexpected condition that prevented it from fulfilling the request."
	invalidScope     = "The requested scope is invalid, unknown, or malformed."
)

type refusalTemplate struct {
	text        string
	general     bool
	code        string
	olderBroker bool
}

var refusalTemplates = []refusalTemplate{
	{text: "The Google account this token was minted for no longer holds {person}: another account holds that address now, and the broker takes no sign-in of the account it replaced.", general: true},
	{text: sessionHeld + ": the one the broker's configuration fixes it for" + ownName, general: true},
	{text: sessionHeld + ": one the broker's configuration fixes it for, or one that has written under it within the last {days} days" + ownName, general: true, olderBroker: true},
	{text: sessionHeld + " of {person}: one of their Dispatch sign-ins, which holds" + untilExpiry + ". Trade under it with that sign-in" + orOwnName, general: true},
	{text: sessionHeld + " of {person}: their sign-in on a machine or their machine login, which holds" + untilExpiry + ". Trade under it as that identity" + orOwnName, general: true},
	{text: sessionHeld + ": another person, who holds" + untilExpiry + ownName, general: true},
	{text: sessionHeld + ": a machine's own Google identity, which holds" + untilExpiry + ". Trade under it as that machine, or as a person signed in on that machine with `agent-secrets login`" + orOwnName, general: true},
	{text: sessionHeld + ": a machine's own Google identity, which holds" + untilExpiry + " and may not trade under it now" + ownName, general: true},
	{text: sessionHeld + ": a Kubernetes service account's pods, which hold" + untilExpiry + ownName, general: true},
	{text: sessionHeld + ": the instances of an OIDC issuer's workload account, which hold" + untilExpiry + ownName, general: true},
	{text: sessionHeld + ": a GitHub Actions workflow, which holds" + untilExpiry + ownName, general: true},
	{text: sessionHeld + ", which holds" + untilExpiry + ownName, general: true},
	{text: "The session name '{session}' belongs to another daemon: a pod trades only under a session name the daemon that registered it holds.", general: true, code: "session_name_not_this_registrars"},
	{text: "The session name '{session}' is bound to no daemon: a pod trades only under a session name the daemon that registered it holds.", general: true, code: "session_name_not_this_registrars"},
	{text: "No registration says this pod may write under the session name '{session}'. A pod writes under a session name its deployment registered for it.", general: true, code: "pod_session_not_registered"},
	{text: "Refused: this pod's registration for session '{session}' is bound to another key; a role trades only for its own session.", general: true},
	{text: "Refused: this pod's registration for session '{session}' was released; a pod trades only under a registration its registrar has not released.", general: true},
	{text: "A read trade makes or moves no launcher credential, so it cannot send launcher_credential=true. Trade for read without the parameter.", general: true},
	{text: "Send envoy_member=true exactly once to ask for the word member of the token's rights.", general: true},
	{text: policyRefusal + "the entry fixes the session name its tokens carry: {account}'s tokens all name the session {sessions}, which every pod of it may use, so its pods are registered for no name.", general: true},
	{text: entrySession + "{account}" + tokensSession + "{sessions}.", general: true},
	{text: policyRefusal + "the request names no session and the entry fixes several: {account}" + tokensSession + "{sessions}.", general: true},
	{text: entrySession + "{mailbox}" + tokensSession + "{fixedSession}.", general: true},
	{text: entrySession + "{repository}/{workflow}" + tokensSession + "{fixedSession}.", general: true},
	{text: needSession + "{repository}/{workflow} is listed with no session of its own, so the request names one.", general: true},
	{text: otherProjects + "{repository}/{workflow} writes the project {key} that its entry names, and the request named {keys}.", general: true},
	{text: otherProjects + "{repository}/{workflow}'s entry gives its token the projects {list}, and the request named {key}, which that list does not name.", general: true},
	{text: badSession + "the registration of {account} names" + daemonOnly, general: true},
	{text: badSession + "{account} named" + daemonOnly, general: true},
	{text: badSession + "{mailbox} named" + daemonOnly, general: true},
	{text: badSession + "{repository}/{workflow} named" + daemonOnly, general: true},
	{text: badSession + "{repository}/{workflow}" + badSessionLength, general: true},
	{text: noEntry + "{repository} ran {repository}/{workflow}@{ref}, whose job is written in {repository}/{workflow}@{ref}; an entry lists the workflow a job runs in.", general: true},
	{text: noEntry + "no entry lists the workflow {workflow} of {repository} on {ref}.", general: true},
	{text: noEntry + jobRun + "and the result entry of that workflow takes it at {ref}: a copy at any other ref, the branch's own among them, is not the entry's workflow, since a push to that ref can change it.", general: true},
	{text: noEntry + jobRun + "the workflow of a result entry of {repository}, and a result entry takes the runs of its own repository alone.", general: true},
	{text: noEntry + "the deploy entry of {repository}/{workflow}@{ref} requires job_workflow_ref {repository}/{workflow}@{ref}.", general: true},
	{text: policyRefusal + "two entries list this identity: the result entries of the workflow {workflow} of {repository} under the ref patterns {refs} all match {ref}; list the workflow under patterns no ref matches two of.", general: true},
	{text: claimAbsent + "the subject token's workflow_ref {repository}/{workflow}@{ref} is not {repository}/<path>@{ref}: its repository, the path of its workflow file and its ref.", general: true},
	{text: claimAbsent + "the subject token carries no email claim, so it names no account (ask for it with format=full).", general: true},
	{text: claimAbsent + "the actor token carries no email claim, so it names no machine (ask for it with format=full).", general: true},
	{text: policyRefusal + "the subject token carries no Compute Engine claims: {mailbox} presented a token carrying no Compute Engine identity, and its entry takes machines of the project {project} named {machines}.", general: true},
	{text: machineBad + "in the project {project}, and its entry takes machines of {project}.", general: true},
	{text: machineBad + "on the instance {machine}, and its entry takes the names {machines}.", general: true},
	{text: policyRefusal + "the person's token came with no machine acting for them: a person signs in on a machine, so the machine's own Google identity token is presented as the actor token (urn:envoy:params:oauth:token-type:machine-google-identity).", general: true},
	{text: subjectRefusal + "the subject token was not minted for {audience}, which is the audience this broker accepts from {url}.", general: true},
	{text: missingRequest},
	{text: invalidGrant},
	{text: brokerBusy},
	{text: brokerFailed},
	{text: invalidScope},
	{text: "too many token requests; try again later", code: "RATE_LIMITED"},
	{text: "Token is not valid or has expired."},
	{text: "No live pane session registration admits this trade's session for this machine and the key this trade proved: a pane trades only under the session its box's daemon registered for its key."},
	{text: "{person}'s sign-in on this machine was revoked, so the key this proof was signed with trades nothing. Sign in again with `agent-secrets login`."},
	{text: "{person} revoked this machine's sign-in, so the key this proof was signed with trades nothing. Sign in again with `agent-secrets login`.", olderBroker: true},
	{text: "{person}'s sign-in on this box key was made on another machine, and a sign-in belongs to the machine it was made on. Sign in again with `agent-secrets login`."},
	{text: "{person}'s sign-in on this box key was made by another Google account, and a sign-in belongs to the account that made it. Sign in again with `agent-secrets login`."},
	{text: "The machine login the subject token belongs to has ended."},
	{text: "The machine login has ended."},
	{text: "The operator has ended the pod or the account that this trade comes from: trade from another pod, or with a token that was made since."},
	{text: "The {tokenRole} token was refused: the Google token names no issue time (iat)."},
	{text: "The {tokenRole} token was refused: the Google token names no expiry (exp)."},
	{text: "The {tokenRole} token was refused: the Google token's issue time (iat) is still to come."},
	{text: "The {tokenRole} token was refused: the Google token lives {duration} from its issue, and Google issues tokens for {duration} at most."},
	{text: "Another live machine login holds the key this proof was signed with. A machine makes a key of its own."},
	{text: "Another live machine login holds the key this proof was signed with. A sign-in makes a box key of its own."},
	{text: "A live read token is bound to the key this proof was signed with. Make a new key."},
	{text: "The token names a project its person cannot see: {keys}."},
	{text: subjectRefusal + "its entry names the project {keys}, which its person {person} cannot see."},
	{text: subjectRefusal + "its entry names no project, and its person {person} is a restricted member, who sees only the projects that name them."},
	{text: "Dispatch could not be asked whether the token's person sees the projects it names; try again."},
	{text: "Dispatch could not be asked whether the token's person sees every public project; try again."},
	{text: "Access to a project was lost while this request was decided; try again."},
	{text: "Dispatch refused the broker's own account token (BROKER_PROJECT_ACCESS_TOKEN_FILE), or the broker could not read that file, so this broker cannot check the token's projects: its operator mounts the file and lists the broker's account as one Dispatch answers.", general: true},
	{text: "Dispatch answered a member kind this broker does not know for the token's person, so this broker cannot tell whether the token must name its projects: its operator runs a broker that knows that kind."},
	{text: "The sign-in names no project, and its person {person} is a restricted member, who sees only the projects that name them: set AGENT_SECRETS_PROJECTS to those that this session works on, or send them as 'projects'."},
	{text: "Claim 'iss' from token names no issuer this broker's exchange takes."},
	{text: "Dispatch could not be asked what kind of member the machine login's approver is, so this broker cannot tell whether the token is held to one project; try again."},
	{text: "Dispatch could not be asked what kind of member the person who signs in is, so this broker cannot tell whether the token must name its projects; try again."},
	{text: subjectRefusal + "the pod acts for {person}, a restricted member, and a person's pod's token acts as its person, which a restricted member's token never does; run the restricted member's agents on their own machine login, held to one project."},
	{text: "The person pods' cluster could not be asked whom this pod acts for; try again."},
	{text: "The pod's roster is unavailable; try again."},
	{text: "Dispatch could not be asked what kind of member the person this pod acts for is, so this broker cannot tell whether a token acting as them may be minted; try again."},
	{text: "Whether the machine this sign-in acts through may write under the session name could not be decided; try again."},
	{text: "Only a person's sign-in is traded for the approve capability's proxy placeholder, on a broker that serves it."},
	{text: "A trade for the approve capability's proxy placeholder asks for the scope read, and a trade narrowed to reading approves nothing: trade for the placeholder without the scope, a cut or a DPoP-Holder proof."},
	{text: "{person}'s credentials are held by Dispatch; they work again when {person} signs in to Dispatch, or when Dispatch can confirm {person} with Google again"},
	{text: "Google's Workspace Directory no longer confirms {person}; their credentials work again once it does"},
	{text: "The 'as_of' parameter names a cut, and only a trade that asks for the scope read may name one."},
	{text: "The 'as_of' parameter is not an RFC 3339 time with at most six fractional digits."},
	{text: "The 'as_of' parameter names the zero time, which is no cut: a trade that reads the present names no cut."},
	{text: "The 'as_of' parameter names a time later than this trade, and a cut is a time that has passed."},
	{text: "The scope 'read' narrows a token to reading, and a job entry's token is minted whole, with no scope: ask for it without that scope."},
	{text: "A Dispatch sign-in is minted whole with its approved scopes and cannot trade for 'read'."},
	{text: "A result entry's run is granted the scope results alone, and its trade may not ask for the scope read."},
	{text: "A deploy entry's run is granted the scope deploys alone, and its trade may not ask for the scope read."},
	{text: "{person}'s sign-in on this machine holds no launcher credential yet, and a read trade makes none. Sign in with `agent-secrets login` first."},
	{text: "{person}'s sign-in on this machine holds a launcher credential that has lapsed, and a read trade renews none. One ordinary trade of the sign-in renews it, as `agent-secrets` makes; then trade for read again."},
	{text: "A person's read trade sends a DPoP-Holder proof: the box key proves the sign-in and is bound to no read token, so the token is bound to a key made for its holder."},
	{text: "The DPoP-Holder header binds a read token to its holder's key, and this trade does not ask for the scope read. Ask for it, or send no DPoP-Holder header."},
	{text: "The DPoP-Holder proof was refused: a trade sends one, a DPoP proof of this request signed with the key it embeds, spent nowhere before."},
	{text: "The DPoP-Holder proof is signed with the key the DPoP proof is signed with, and the holder's key is a key of its own."},
	{text: "The key this read token would be bound to signs launcher proofs: a live launcher credential is bound to it, and no read token is bound to such a key. Send a DPoP-Holder proof by a key made for the token's holder, and the token is bound to that key."},
	{text: "The key this proof was signed with signs launcher proofs: a live launcher credential is bound to it, and no read token is bound to such a key. Ask for the scope read with a DPoP-Holder proof by a key made for the token's holder, or trade with a key that holds no launcher credential."},
	{text: "this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off", code: "DISPATCH_SIGNIN_OFF"},
	{text: `the scope "{scope}" is not consentable; a Dispatch sign-in may approve only {scopes}`, code: "SCOPE_NOT_CONSENTABLE"},
	{text: "a machine login's launcher_credential detail carries no actions member, not even an empty list", code: "ACTIONS_ON_MACHINE_LOGIN"},
	{text: "a device login names exactly one scope, machine or dispatch", code: "SCOPE_INVALID"},
	{text: policyRefusal + "the subject token is bound to no pod: {account} presented a token bound to no pod, which proves only that the account exists."},
	{text: noEntry + "no entry lists the service account {account}."},
	{text: policyRefusal + "the identity's entry does not name the issuer of its token: the entry of {account} names the issuers {issuers}, and its token is of {issuer}."},
	{text: badSession + "the registration of {account} names a session of {bytes} bytes; " + sessionRule + "."},
	{text: badSession + "the registration of {account} names " + personPodRule, general: true},
	{text: badSession + "{identity} named " + personPodRule, general: true},
	{text: badSession + "{account}" + badSessionLength},
	{text: badSession + "{mailbox}" + badSessionLength},
	{text: claimAbsent + "the subject token's repository_id claim is not a canonical positive decimal string."},
	{text: noEntry + "the subject token's repository_id does not match the deploy entry."},
	{text: noEntry + "the deploy entry of {repository}/{workflow}@{ref} requires job_workflow_ref {repository}/{workflow}."},
	{text: noEntry + "no entry lists the Google account {mailbox}."},
	{text: policyRefusal + "the subject token's email address is not verified: {mailbox} presented a token whose email_verified is not true."},
	{text: policyRefusal + "a token that names no person names no project: {mailbox} is the service {service} and names no person, and the request named {keys}."},
	{text: policyRefusal + "a token that names no person names no project: {account} reads as the service {service} and names no person, and the request named {keys}."},
	{text: noEntry + "no entry lists the Google account {mailbox}, which the actor token names as the machine."},
	{text: policyRefusal + "the subject token's email address is not verified: the machine {mailbox} presented an actor token whose email_verified is not true."},
	{text: claimAbsent + "the subject token carries no sub claim, so it names no person."},
	{text: claimAbsent + "the subject token carries no email claim of an address's shape, so it names no person."},
	{text: policyRefusal + "the person's Google account is not in the sign-in domain: {person} signed in, and this broker takes the Google Workspace domain BROKER_SIGNIN_DOMAIN names; sign in again with `agent-secrets login` as an account of that domain."},
	{text: claimAbsent + "the subject token names no machine credential id, so it is not a machine login's token."},
	{text: claimAbsent + "the machine credential records no approver to act for."},
	{text: needSession + "{account} is listed with no session of its own, so the request names one."},
	{text: needSession + "{mailbox} is listed with no session of its own, so the request names one."},
	{text: needSession + "{identity} is the account of a person's pod, whose token writes under the session its trade names, and this trade names none."},
	{text: claimAbsent + "the subject token carries no {claim} claim."},
	{text: claimAbsent + "the subject token's {claim} claim is not a non-empty string."},
	{text: claimAbsent + "the subject token's {claim} claim is not 40 lowercase hex characters, or 64 for a SHA-256 repository."},
	{text: claimAbsent + "the subject token's {claim} claim is not a positive decimal number a signed 64-bit integer holds."},
	{text: otherProjects + "{identity}'s entry names no project, and the request named {keys}."},
	{text: otherProjects + "{account}'s entry gives its token the projects {list}, and the request named {key}, which that list does not name."},
	{text: policyRefusal + "a restricted member's machine login names exactly one project: {person} is a restricted member, who sees only the projects that name them, and the trade asked for {bytes}; set AGENT_SECRETS_PROJECTS to the one project this session works on."},
	{text: policyRefusal + "the machine login's approver is of no member kind the decision was told: {person}'s machine login was decided with member kind {bytes}."},
	{text: policyRefusal + "a restricted member's Dispatch sign-in is given no token: {person} is a restricted member, whose machine's token is held to one project, and a Dispatch sign-in acts in every project its person may reach; sign in to Dispatch in a browser instead."},
}

var refusalForms = sync.OnceValue(func() []*regexp.Regexp {
	before := `[A-Za-z_]{1,32}: `
	for _, library := range [...]string{missingRequest, invalidGrant, brokerBusy, brokerFailed, invalidScope} {
		before += "|" + regexp.QuoteMeta(library+" ")
	}
	var forms []*regexp.Regexp
	for _, template := range refusalTemplates {
		if template.general {
			forms = append(forms, compileRefusalForm(template.text, "(?:"+before+")?", false))
		}
	}
	return forms
})

var brokerRefusalForms = sync.OnceValue(func() []*regexp.Regexp {
	forms := make([]*regexp.Regexp, 0, len(refusalTemplates))
	for _, template := range refusalTemplates {
		var before string
		if template.code != "" {
			before = "(?:" + regexp.QuoteMeta(template.code+": ") + ")?"
		}
		forms = append(forms, compileRefusalForm(template.text, before, true))
	}
	return forms
})

var refusalSlot = regexp.MustCompile(`\\\{([a-zA-Z]+)\\\}`)

func compileRefusalForm(template, before string, broker bool) *regexp.Regexp {
	form := refusalSlot.ReplaceAllStringFunc(regexp.QuoteMeta(template), func(placeholder string) string {
		name := placeholder[2 : len(placeholder)-2]
		slot := refusalSlots[name]
		if broker && brokerRefusalSlots[name] != "" {
			slot = brokerRefusalSlots[name]
		}
		if slot == "" {
			panic("unknown refusal slot: " + name)
		}
		return "(?P<" + name + ">" + slot + ")"
	})
	return regexp.MustCompile("^" + before + form + "$")
}

// BrokerDescription returns a recognized broker refusal or the fixed withheld description.
// An echoed session must equal sentSession. An echoed person must match sentPerson where supplied.
func BrokerDescription(text, sentSession, sentPerson string) string {
	if text == "" {
		return ""
	}
	hint := text
	for _, prefix := range [...]string{missingRequest, invalidGrant, brokerBusy, brokerFailed, invalidScope} {
		if rest, ok := strings.CutPrefix(text, prefix+" "); ok {
			hint = rest
			break
		}
	}
	for _, form := range brokerRefusalForms() {
		values := form.FindStringSubmatch(hint)
		if values == nil {
			continue
		}
		if brokerRefusalSlotsMatch(form.SubexpNames()[1:], values[1:], sentSession, sentPerson) {
			return text
		}
		break
	}
	return descriptionNotPrinted
}

func brokerRefusalSlotsMatch(names, values []string, sentSession, sentPerson string) bool {
	var namedPerson string
	for i, name := range names {
		value := values[i]
		if name == "fixedSession" || name == "sessions" {
			fixed := strings.Split(value, " or ")
			if len(fixed) > 32 || slices.ContainsFunc(fixed, func(name string) bool { return !printableFixedSession(name) }) {
				return false
			}
			continue
		}
		if slices.ContainsFunc(strings.Split(value, " or "), valueHoldsToken) {
			return false
		}
		switch name {
		case "issuers":
			if strings.Count(value, " ") >= 32 {
				return false
			}
		case "session":
			if value != sentSession {
				return false
			}
		case "person":
			if sentPerson != "" && !strings.EqualFold(value, sentPerson) || namedPerson != "" && value != namedPerson {
				return false
			}
			namedPerson = value
		}
	}
	return true
}

var fixedSessionCredentials = regexp.MustCompile(
	`(?i)://[^/?#]*@|(?:^|[?&])(?:access_token|refresh_token|id_token|token|password|client_secret|api_key)=`)
var fixedSessionUserPassword = regexp.MustCompile(`^[^:/@?#]+:([\pL\pN._-]*\pN[\pL\pN._-]*)$`)
var daemonProjectSession = regexp.MustCompile(`^legion-daemon:` + projectKey + `$`)

func printableFixedSession(value string) bool {
	if value == "" || len(value) > 200 || !utf8.ValidString(value) ||
		strings.HasPrefix(value, "pod/") || strings.ContainsAny(value, "*>") ||
		strings.ContainsFunc(value, func(r rune) bool { return !unicode.IsPrint(r) || unicode.IsSpace(r) }) {
		return false
	}
	return !valueHoldsToken(value) && !fixedSessionCredentials.MatchString(value) &&
		(!fixedSessionUserPassword.MatchString(value) || daemonProjectSession.MatchString(value))
}

func refusalPrints(text string) bool {
	for _, form := range refusalForms() {
		slots := form.FindStringSubmatch(text)
		if slots == nil {
			continue
		}
		for _, value := range slots[1:] {
			names := strings.Split(value, orSession)
			if slices.ContainsFunc(names, valueHoldsToken) {
				return (len(names) > 1 || plainNames.MatchString(value)) && plainWords(text)
			}
		}
		return true
	}
	return plainWords(text)
}

var plainNames = regexp.MustCompile(`^[a-z0-9/_-]+(?:,[a-z0-9/_-]+)+$`)

var uuidOrIPv4Host = regexp.MustCompile(`[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}|^https?://[0-9]{1,3}(?:\.[0-9]{1,3}){3}(?::[0-9]{1,5})?`)

var clusterIssuer = regexp.MustCompile(`^https://container\.googleapis\.com/v1/projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/locations/[a-z][a-z0-9-]{0,28}[a-z0-9]/clusters/[a-z](?:[a-z0-9-]{0,38}[a-z0-9])?[.,;)]*$`)

func valueHoldsToken(value string) bool {
	rest, digits := uuidOrIPv4Host.ReplaceAllString(value, ""), 0
	for _, r := range rest {
		if unicode.IsNumber(r) {
			digits++
		}
	}
	return digits > 8 || (len(rest) > 100 && !clusterIssuer.MatchString(value)) || holdsToken(value)
}

func holdsToken(text string) bool {
	for run := range strings.FieldsFuncSeq(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
		if tokenSized(run) {
			return true
		}
	}
	return false
}

func tokenSized(word string) bool {
	return len(word) > 32 || len(word) > 12 && strings.ContainsFunc(word, unicode.IsLetter) && strings.ContainsFunc(word, unicode.IsNumber)
}

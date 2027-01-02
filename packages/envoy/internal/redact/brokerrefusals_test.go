package redact

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

func TestDescriptionPrintsTheBrokersOwnRefusals(t *testing.T) {
	for _, before := range []string{"", "LOGIN_REFUSED: ", "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. ", "The provided authorization grant (e.g., authorization code, resource owner credentials) or refresh token is invalid, expired, revoked, does not match the redirection URI used in the authorization request, or was issued to another client. "} {
		for _, refusal := range brokerRefusals {
			if got := Description(before + refusal); got != before+refusal {
				t.Errorf("Description(%q) = %q, want it as it came", before+refusal, got)
			}
		}
	}
	for _, description := range brokerRefusalCorpus(t) {
		if got := Description(description); got != description {
			t.Errorf("Description(%q) = %q, want it as the broker sends it", description, got)
		}
	}
}

const (
	corpusSession = "ses_corpus"
	corpusPerson  = "ada@example.com"
)

func TestBrokerDescriptionAcceptsTheGeneratedRefusals(t *testing.T) {
	for i, description := range brokerRefusalCorpus(t) {
		if BrokerDescription(description, corpusSession, corpusPerson) != description {
			t.Errorf("broker refusal %d was withheld", i+1)
		}
	}
}

func TestBrokerDescriptionWithholdsAnotherSessionOrPerson(t *testing.T) {
	var sessions, people int
	for i, description := range brokerRefusalCorpus(t) {
		if strings.Contains(description, "'"+corpusSession+"'") {
			sessions++
			if got := BrokerDescription(description, "other-session", corpusPerson); got == "" || got == description {
				t.Errorf("broker refusal %d did not replace the description naming another session", i+1)
			}
		}
		if strings.Contains(description, corpusPerson) {
			people++
			if got := BrokerDescription(description, corpusSession, "other@example.com"); got == "" || got == description {
				t.Errorf("broker refusal %d did not replace the description naming another person", i+1)
			}
		}
	}
	if sessions == 0 || people == 0 {
		t.Fatalf("expected corpus entries to name the sent session and person, found %d and %d", sessions, people)
	}
}

func brokerRefusalCorpus(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("../cipher/oauth/testdata/refusal-descriptions.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus []string
	if err := json.Unmarshal(raw, &corpus); err != nil || len(corpus) < 114 {
		t.Fatalf("expected at least 114 generated broker refusals, found %d: %v", len(corpus), err)
	}
	return corpus
}

func olderBrokerRefusals(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("testdata/older-broker-refusals.json")
	if err != nil {
		t.Fatal(err)
	}
	var older []string
	if err := json.Unmarshal(raw, &older); err != nil || len(older) == 0 {
		t.Fatalf("expected an older broker's refusals, found %d: %v", len(older), err)
	}
	current := brokerRefusalCorpus(t)
	for i, row := range older {
		if slices.Contains(current, row) {
			t.Errorf("older broker refusal %d is in the current corpus too; remove it from testdata/older-broker-refusals.json", i+1)
		}
	}
	return older
}

func TestBrokerDescriptionPrintsAnOlderBrokersRefusals(t *testing.T) {
	for i, description := range olderBrokerRefusals(t) {
		if BrokerDescription(description, corpusSession, corpusPerson) != description {
			t.Errorf("older broker refusal %d was withheld", i+1)
		}
		if strings.Contains(description, "'"+corpusSession+"'") {
			if got := BrokerDescription(description, "other-session", corpusPerson); got == "" || got == description {
				t.Errorf("older broker refusal %d did not replace the description naming another session", i+1)
			}
		}
		if strings.Contains(description, corpusPerson) {
			if got := BrokerDescription(description, corpusSession, "other@example.com"); got == "" || got == description {
				t.Errorf("older broker refusal %d did not replace the description naming another person", i+1)
			}
		}
	}
}

func corpusRow(corpus []string, text string, form, codePrefix *regexp.Regexp) (string, string, string) {
	for _, candidate := range corpus {
		if candidate == text || strings.HasPrefix(candidate, text+" ") {
			return candidate, "", ""
		}
		prefix, rest := oauthPrefixed(candidate)
		if code, after, ok := strings.Cut(rest, ": "); ok && !form.MatchString(rest) && codePrefix.MatchString(code) && form.MatchString(after) {
			prefix, rest = prefix+code+": ", after
		}
		if form.MatchString(rest) {
			return candidate, prefix, rest
		}
	}
	return "", "", ""
}

func TestARefusalsSlotPrintsNoCredential(t *testing.T) {
	jwt := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"demo"}`)) + "."
	const split = "abc123def456.ghi789jkl012.mno345pqr678"
	credentials := []string{
		"https://demouser7q:demopass9z@id.example.test", "https://id.example.test/?access_token=demo", "?access_token=demo", "https://id.example.test/" + jwt,
		jwt, "ops/" + jwt, ".github/workflows/" + jwt, "refs/heads/" + jwt, "system:serviceaccount:legion:" + strings.ToLower(jwt), strings.Repeat("a1", 20), strings.Repeat("a", 33),
		"alice:hunter2", "xoxb-" + strings.Repeat("1", 12) + "-" + strings.Repeat("2", 12) + "-abcdefghijklmnopqrstuvwx",
		"access_token=" + strings.Repeat("a1", 20), split, "refs/heads/" + split, "ops/" + split, "https://id.example/reset/" + split,
	}
	printed := func(description string) string {
		return Error(&oauth2.RetrieveError{Response: &http.Response{StatusCode: http.StatusBadRequest}, ErrorCode: "invalid_request", ErrorDescription: description}, "http://127.0.0.1:1").Error()
	}
	withheld := printed("a description\nwith a line break")
	if strings.Contains(withheld, "line break") || !strings.Contains(withheld, "invalid_request") {
		t.Fatalf("a description with a line break prints as %q, want it withheld and the code named", withheld)
	}
	current, older := brokerRefusalCorpus(t), olderBrokerRefusals(t)
	codePrefix := regexp.MustCompile(`^[A-Za-z_]{1,32}$`)
	for i, template := range refusalTemplates {
		form := templateForm(template.text)
		corpus, other := current, older
		if template.olderBroker {
			corpus, other = older, current
		}
		row, before, body := corpusRow(corpus, template.text, form, codePrefix)
		if row == "" {
			t.Errorf("refusal template %d, %.80q (older broker %t), matches no row of its broker's generated refusal corpus", i, template.text, template.olderBroker)
			continue
		}
		if template.olderBroker {
			if now, _, _ := corpusRow(other, template.text, form, codePrefix); now != "" {
				t.Errorf("refusal template %d, %.80q, is marked as an older broker's and matches the current corpus", i, template.text)
			}
		}
		if !template.general {
			continue
		}
		if Description(row) != row {
			t.Errorf("Description(%q) does not print the broker's refusal", row)
		}
		slots := form.FindStringSubmatchIndex(body)
		for k := 1; k < len(slots)/2; k++ {
			for _, credential := range credentials {
				injected := before + body[:slots[2*k]] + credential + body[slots[2*k+1]:]
				if got := printed(injected); got != withheld || strings.Contains(got, credential) || !strings.Contains(got, "invalid_request") {
					t.Errorf("the refusal %q prints %q, want the code alone, as a withheld description %q prints", injected, got, withheld)
				}
			}
		}
		for _, around := range []string{"DEMO=1 " + row, row + " DEMO=1", strings.Repeat("a", 40) + ": " + row} {
			if Description(around) == around {
				t.Errorf("Description(%q) prints it, want the words beside the refusal to withhold it", around)
			}
		}
	}
}

func templateForm(text string) *regexp.Regexp {
	slot := regexp.MustCompile(`\\\{[a-zA-Z]+\\\}`)
	return regexp.MustCompile("^" + slot.ReplaceAllString(regexp.QuoteMeta(text), "(.+?)") + "$")
}

func oauthPrefixed(row string) (string, string) {
	for _, prefix := range []string{missingRequest, invalidGrant, brokerBusy, brokerFailed, invalidScope} {
		if rest, ok := strings.CutPrefix(row, prefix+" "); ok {
			return prefix + " ", rest
		}
	}
	return "", row
}

func TestARefusalsLimitsOnEachSide(t *testing.T) {
	const (
		unregistered = "No registration says this pod may write under the session name '"
		registered   = "'. A pod writes under a session name its deployment registered for it."
		audience     = "The subject token was refused: the subject token was not minted for https://broker.example.test, which is the audience this broker accepts from "
		fixed        = "The subject token was refused: exchange: the request names a session the entry does not fix: system:serviceaccount:legion:daemon's tokens name the session "
		notChosen    = "The subject token was refused: exchange: the request names no session and the entry fixes several: system:serviceaccount:legion:daemon's tokens name the session "
		allName      = "The subject token was refused: exchange: the entry fixes the session name its tokens carry: system:serviceaccount:legion:daemon's tokens all name the session "
		anyPod       = ", which every pod of it may use, so its pods are registered for no name."
		otherProject = "The subject token was refused: exchange: the request names projects other than the one its entry gives: ops/fleet/.github/workflows/deploy.yaml"
		ownProject   = " that its entry names, and the request named FLEET OPS."
		notListed    = ", which that list does not name."
		uuid         = "0190aaaa-bbbb-7ccc-8ddd-eeeeffff0000"
		read         = "A read trade makes or moves no launcher credential, so it cannot send launcher_credential=true. Trade for read without the parameter."
	)
	long := "https://broker.example.test/" + strings.Repeat("ab/", 24)
	for refusal, prints := range map[string]bool{
		unregistered + "word-1234-5678" + registered:                                 true,
		unregistered + "word-1234-56789" + registered:                                false,
		unregistered + "word-0190aaaa-bbbb-7ccc-8ddd-eeeeffff0000" + registered:      true,
		unregistered + "word-0190aaaa-bbbb-7ccc-8ddd-eeeeffff000g-1" + registered:    false,
		unregistered + "legion-daemon:OPS" + registered:                              true,
		unregistered + "legion-daemon:ops/fleet" + registered:                        true,
		unregistered + "legion-daemon:hunter2" + registered:                          false,
		unregistered + "123456789012-123456789012" + registered:                      false,
		fixed + "example=probe,1.":                                                   true,
		fixed + "example=probe-123456789.":                                           false,
		fixed + "ci-results:ops/fleet/.github/workflows/ci.yaml.":                    true,
		fixed + "ci-results:hunter2.":                                                false,
		fixed + "example-probe or example=probe.":                                    true,
		fixed + uuid + " or " + uuid + ".":                                           true,
		notChosen + "example-probe or example=probe.":                                true,
		allName + "example-probe or example=probe" + anyPod:                          true,
		notChosen + strings.Repeat("example=probe-sender or ", 5) + "example-probe.": true,
		notChosen + "probe-2026 or probe=2027 or probe-2028.":                        true,
		notChosen + "1234567890 or example-probe.":                                   true,
		notChosen + "example-probe or example=" + strings.Repeat("a1", 20) + ".":     false,
		fixed + "a,123456789.":                                                       true,
		notChosen + "example-probe or legion-daemon:ops/fleet.":                      true,
		notChosen + "example-probe or legion-daemon:hunter2.":                        false,
		audience + "https://127.0.0.1:8080.":                                         true,
		audience + "https://127.0.0.1:8080/123456789.":                               false,
		audience + "https://id.example//123.123.123.123.":                            false,
		audience + long + ".":                                                        true,
		audience + long + "a.":                                                       false,
		strings.Repeat("a", 32) + ": " + read:                                        true,
		strings.Repeat("a", 33) + ": " + read:                                        false,

		otherProject + " writes the project OPS" + ownProject:                                                            true,
		otherProject + " writes the project BEARER DEMO" + ownProject:                                                    false,
		otherProject + "'s entry gives its token the projects public,OPS, and the request named FLEET" + notListed:       true,
		otherProject + "'s entry gives its token the projects public,OPS, and the request named BEARER DEMO" + notListed: false,
	} {
		if got := Description(refusal) == refusal; got != prints {
			t.Errorf("Description prints %q: %t, want %t", refusal, got, prints)
		}
	}
}

func TestAnAudienceRefusalPrintsAClustersIssuerAndNoCredential(t *testing.T) {
	const (
		refused  = "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. The subject token was refused: the subject token was not minted for legion-broker-exchange, which is the audience this broker accepts from "
		issuer   = "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-cluster"
		longest  = "https://container.googleapis.com/v1/projects/example-project-aaaaaaaaaaaaaa/locations/example-location-bbbbbbbbbbbbb/clusters/example-cluster-cccccccccccccccccccccccc"
		unsigned = "eyJhbGciOiJcdTAwNmVvbmUifQ.e30."
	)
	jwt := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`)) + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"demo"}`)) + "."
	for refusal, prints := range map[string]bool{
		refused + issuer + ".":   true,
		refused + longest + ".":  true,
		refused + longest + "c.": false,
		refused + strings.Replace(issuer, "https://", "https://demouser7q:demopass9z@", 1) + ".": false,
		refused + issuer + "?access_token=demo7q.":                                               false,
		refused + issuer + "/" + jwt + ".":                                                       false,
		refused + strings.Replace(issuer, "example-cluster", "cluster-123456789", 1) + ".":       false,
		refused + issuer + ". Bearer demo7q":                                                     false,
		refused + issuer + ". Basic ZGVtbzpkZW1v":                                                false,
		refused + issuer + ". " + jwt:                                                            false,
		refused + "https://" + strings.Repeat("issuer.", 11) + "test/" + unsigned + ".":          false,
		refused + strings.Replace(issuer, "example-cluster", strings.Repeat("k", 40), 1) + ".":   false,
	} {
		printed := Error(&oauth2.RetrieveError{Response: &http.Response{StatusCode: http.StatusBadRequest}, ErrorCode: "invalid_request", ErrorDescription: refusal}, "http://127.0.0.1:1").Error()
		switch {
		case prints && (Description(refusal) != refusal || !strings.Contains(printed, refusal)):
			t.Errorf("the refusal prints %q, want the code and the description %q", printed, refusal)
		case !prints && (Description(refusal) != descriptionNotPrinted || printed != `oauth2: "invalid_request" `+descriptionNotPrinted):
			t.Errorf("the refusal prints %q, want the code alone for the description %q", printed, refusal)
		}
	}
}

var brokerRefusals = []string{
	"The provided authorization grant (e.g., authorization code, resource owner credentials) or refresh token is invalid, expired, revoked, does not match the redirection URI used in the authorization request, or was issued to another client.",
	"The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed.",
	"The authorization server is currently unable to handle the request due to a temporary overloading or maintenance of the server.",
	"The authorization server encountered an unexpected condition that prevented it from fulfilling the request.",
	"The requested scope is invalid, unknown, or malformed.",
	"ada@example.test's sign-in on this machine was revoked, so the key this proof was signed with trades nothing. Sign in again with `agent-secrets login`.",
	"ada@example.test's sign-in on this box key was made on another machine, and a sign-in belongs to the machine it was made on. Sign in again with `agent-secrets login`.",
	"ada@example.test's sign-in on this box key was made by another Google account, and a sign-in belongs to the account that made it. Sign in again with `agent-secrets login`.",
	"The token names a project its person cannot see: OPS.",
	"The token names the private project OPS, and a restricted member's machine login names a public one; set AGENT_SECRETS_PROJECTS to a public project this session works on.",
	"The subject token was refused: its entry names the project OPS, which its person ada@example.test cannot see.",
	"The subject token was refused: its entry names no project, and its person ada@example.test is a restricted member, who sees only the projects that name them.",
	"The subject token was refused: the pod acts for ada@example.test, a restricted member, and a person's pod's token acts as its person, which a restricted member's token never does; run the restricted member's agents on their own machine login, held to one project.",
	"The session name '0190aaaa-demo' belongs to another identity: the one the broker's configuration fixes it for. Ask under a name of your own.",
	"The session name '0190aaaa-demo' belongs to another identity: another person, who holds it until 30 days after the last token minted under it expires. Ask under a name of your own.",
	"The session name '0190aaaa-demo' belongs to another identity: a machine's own Google identity, which holds it until 30 days after the last token minted under it expires. Trade under it as that machine, or as a person signed in on that machine with `agent-secrets login`, or ask under a name of your own.",
	"The session name '0190aaaa-demo' belongs to another identity: a machine's own Google identity, which holds it until 30 days after the last token minted under it expires and may not trade under it now. Ask under a name of your own.",
	"The session name '0190aaaa-demo' belongs to another identity: a Kubernetes service account's pods, which hold it until 30 days after the last token minted under it expires. Ask under a name of your own.",
	"The session name '0190aaaa-demo' belongs to another identity: the instances of an OIDC issuer's workload account, which hold it until 30 days after the last token minted under it expires. Ask under a name of your own.",
	"No registration says this pod may write under the session name '0190aaaa-demo'. A pod writes under a session name its deployment registered for it.",
	"Refused: this pod's registration for session '0190aaaa-demo' is bound to another key; a role trades only for its own session.",
	"Refused: this pod's registration for session '0190aaaa-demo' was released; a pod trades only under a registration its registrar has not released.",
	"The session name '0190aaaa-demo' belongs to another daemon: a pod trades only under a session name the daemon that registered it holds.",
	"The session name '0190aaaa-demo' is bound to no daemon: a pod trades only under a session name the daemon that registered it holds.",
	"ada@example.test's credentials are held by Dispatch; they work again when ada@example.test signs in to Dispatch, or when Dispatch can confirm ada@example.test with Google again",
	"Google's Workspace Directory no longer confirms ada@example.test; their credentials work again once it does",
	"ada@example.test's sign-in on this machine holds no launcher credential yet, and a read trade makes none. Sign in with `agent-secrets login` first.",
	"ada@example.test's sign-in on this machine holds a launcher credential that has lapsed, and a read trade renews none. One ordinary trade of the sign-in renews it, as `agent-secrets` makes; then trade for read again.",
	"the scope \"machine\" is not consentable; a Dispatch sign-in may approve only machine, dispatch",
	"The subject token was refused: exchange: the subject token is bound to no pod: system:serviceaccount:legion:daemon presented a token bound to no pod, which proves only that the account exists.",
	"The subject token was refused: exchange: no entry lists this identity: no entry lists the service account system:serviceaccount:legion:daemon.",
	"The subject token was refused: exchange: the identity's entry does not name the issuer of its token: the entry of system:serviceaccount:legion:daemon names the issuers ['gke-one' 'gke-two'], and its token is of 'gke-one'.",
	"The subject token was refused: exchange: the request names an unusable session: the registration of system:serviceaccount:legion:daemon names a session of 129 bytes; a session name is printable, carries no whitespace, '*' or '>', and is at most 30 bytes.",
	"The subject token was refused: exchange: no entry lists this identity: no entry lists the Google account box@fleet.iam.gserviceaccount.com.",
	"The subject token was refused: exchange: the subject token's email address is not verified: box@fleet.iam.gserviceaccount.com presented a token whose email_verified is not true.",
	"The subject token was refused: exchange: a token that names no person names no project: box@fleet.iam.gserviceaccount.com is the service fleet-reader and names no person, and the request named OPS FLEET.",
	"The subject token was refused: exchange: a token that names no person names no project: system:serviceaccount:legion:daemon reads as the service fleet-reader and names no person, and the request named OPS FLEET.",
	"The subject token was refused: exchange: the machine is not one the entry allows: box@fleet.iam.gserviceaccount.com presented a token minted in the project fleet-prod-1, and its entry takes machines of fleet-prod-1.",
	"The subject token was refused: exchange: no entry lists this identity: no entry lists the Google account box@fleet.iam.gserviceaccount.com, which the actor token names as the machine.",
	"The subject token was refused: exchange: the subject token's email address is not verified: the machine box@fleet.iam.gserviceaccount.com presented an actor token whose email_verified is not true.",
	"The subject token was refused: exchange: the person's Google account is not in the sign-in domain: ada@example.test signed in, and this broker takes the Google Workspace domain BROKER_SIGNIN_DOMAIN names; sign in again with `agent-secrets login` as an account of that domain.",
	"The subject token was refused: exchange: the request names no session and the entry fixes none: box@fleet.iam.gserviceaccount.com is listed with no session of its own, so the request names one.",
	"The subject token was refused: exchange: the request names no session and the entry fixes none: box@fleet.iam.gserviceaccount.com is the account of a person's pod, whose token writes under the session its trade names, and this trade names none.",
	"The subject token was refused: exchange: the request names an unusable session: box@fleet.iam.gserviceaccount.com named a session of 129 bytes; a session name is printable, carries no whitespace, '*' or '>', and is at most 30 bytes.",
	"The subject token was refused: exchange: the subject token carries no such claim: the subject token carries no email_verified claim.",
	"The subject token was refused: exchange: the subject token carries no such claim: the subject token's email_verified claim is not a non-empty string.",
	"The subject token was refused: exchange: the subject token carries no such claim: the subject token's email_verified claim is not 40 lowercase hex digits.",
	"The subject token was refused: exchange: the request names projects other than the one its entry gives: box@fleet.iam.gserviceaccount.com's entry names no project, and the request named OPS FLEET.",
	"The subject token was refused: exchange: the request names projects other than the one its entry gives: box@fleet.iam.gserviceaccount.com writes the project OPS that its entry names, and the request named OPS FLEET.",
	"The subject token was refused: exchange: the request names projects other than the one its entry gives: box@fleet.iam.gserviceaccount.com's entry gives its token the projects public,OPS, and the request named OPS, which that list does not name.",
	"The subject token was refused: exchange: a restricted member's machine login names exactly one project: ada@example.test is a restricted member, who sees only the projects that name them, and the trade asked for 129; set AGENT_SECRETS_PROJECTS to the one project this session works on.",
	"The subject token was refused: exchange: the machine login's approver is of no member kind the decision was told: ada@example.test's machine login was decided with member kind 129.",
	"The subject token was refused: exchange: a restricted member's Dispatch sign-in is given no token: ada@example.test is a restricted member, whose machine's token is held to one project, and a Dispatch sign-in acts in every project its person may reach; sign in to Dispatch in a browser instead.",
	"The Google account this token was minted for no longer holds ada@example.test: another account holds that address now, and the broker takes no sign-in of the account it replaced.",
	"The session name '0190aaaa-demo' belongs to another identity of ada@example.test: one of their Dispatch sign-ins, which holds it until 30 days after the last token minted under it expires. Trade under it with that sign-in, or ask under a name of your own.",
	"The subject token was refused: exchange: the entry fixes the session name its tokens carry: system:serviceaccount:legion:daemon's tokens all name the session legion-daemon:ops/fleet, which every pod of it may use, so its pods are registered for no name.",
	"The subject token was refused: exchange: the request names an unusable session: the registration of system:serviceaccount:legion:daemon names a session that opens legion-daemon:, which only a Legion daemon's own entry fixes, so no request names one for itself.",
	"The subject token was refused: exchange: no entry lists this identity: ops/fleet ran ops/fleet/.github/workflows/deploy.yaml@refs/heads/main, whose job is written in ops/fleet/.github/workflows/deploy.yaml@refs/heads/main; an entry lists the workflow a job runs in.",
	"The subject token was refused: exchange: the subject token carries no such claim: the subject token's workflow_ref ops/fleet/.github/workflows/deploy.yaml@refs/heads/main is not ops/fleet/<path>@refs/heads/main: its repository, the path of its workflow file and its ref.",
	"The subject token was refused: exchange: no entry lists this identity: no entry lists the workflow .github/workflows/deploy.yaml of ops/fleet on refs/heads/main.",
	"The subject token was refused: exchange: no entry lists this identity: a run of ops/fleet on refs/heads/main ran a job written in ops/fleet/.github/workflows/deploy.yaml@refs/heads/main, and the result entry of that workflow takes it at refs/heads/main: a copy at any other ref, the branch's own among them, is not the entry's workflow, since a push to that ref can change it.",
	"The subject token was refused: exchange: no entry lists this identity: a run of ops/fleet on refs/heads/main ran a job written in ops/fleet/.github/workflows/deploy.yaml@refs/heads/main, the workflow of a result entry of ops/fleet, and a result entry takes the runs of its own repository alone.",
	"The subject token was refused: exchange: no entry lists this identity: the deploy entry of ops/fleet/.github/workflows/deploy.yaml@refs/heads/main requires job_workflow_ref ops/fleet/.github/workflows/deploy.yaml@refs/heads/main.",
	"The subject token was refused: exchange: two entries list this identity: the result entries of the workflow .github/workflows/deploy.yaml of ops/fleet under the ref patterns refs/heads/release-*, refs/tags/v* all match refs/heads/main; list the workflow under patterns no ref matches two of.",
	"The subject token was refused: exchange: the subject token carries no Compute Engine claims: box@fleet.iam.gserviceaccount.com presented a token carrying no Compute Engine identity, and its entry takes machines of the project fleet-prod-1 named node-[0-9]*.",
	"The subject token was refused: exchange: the machine is not one the entry allows: box@fleet.iam.gserviceaccount.com presented a token minted on the instance node-12, and its entry takes the names node-[0-9]*.",
	"The subject token was refused: exchange: the request names a session the entry does not fix: box@fleet.iam.gserviceaccount.com's tokens name the session legion-daemon:ops/fleet.",
	"The subject token was refused: exchange: the request names an unusable session: box@fleet.iam.gserviceaccount.com named a session that opens legion-daemon:, which only a Legion daemon's own entry fixes, so no request names one for itself.",
	"The subject token was refused: the subject token was not minted for https://broker.example.test/v1, which is the audience this broker accepts from https://broker.example.test/v1.",
}

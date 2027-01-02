package rolefront

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func settings(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestLoadReadsTheModeTheGroupFormAndThePrincipalPrefix(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		mode, form, principal string
		enforced              bool
		group                 string
		workload              bool
		refusal               string
	}{
		"unset is off":                     {enforced: false},
		"off is off":                       {mode: "off", enforced: false},
		"off keeps a form":                 {mode: "off", form: "access-dispatch-{role}@example.com", group: "access-dispatch-admin@example.com"},
		"off keeps a principal prefix":     {mode: "off", principal: "wp-", workload: true},
		"enforce with a form and a prefix": {mode: "enforce", form: "access-dispatch-{role}@example.com", principal: "wp-", enforced: true, group: "access-dispatch-admin@example.com", workload: true},
		"spaces around":                    {mode: " enforce ", form: " access-{role}@example.com ", principal: " wp- ", enforced: true, group: "access-admin@example.com", workload: true},
		"enforce needs a form":             {mode: "enforce", principal: "wp-", refusal: "SERVER_ROLE_GROUP is required when SERVER_ROLE_FRONT is enforce"},
		"enforce needs a principal prefix": {mode: "enforce", form: "access-{role}@example.com", refusal: "SERVER_ROLE_PRINCIPAL_PREFIX is required when SERVER_ROLE_FRONT is enforce"},
		"a capital prefix":                 {mode: "enforce", form: "access-{role}@example.com", principal: "WP-", refusal: "SERVER_ROLE_PRINCIPAL_PREFIX must be the lowercase start"},
		"a prefix with an @":               {mode: "enforce", form: "access-{role}@example.com", principal: "wp-@", refusal: "SERVER_ROLE_PRINCIPAL_PREFIX must be the lowercase start"},
		"a prefix with a space":            {mode: "enforce", form: "access-{role}@example.com", principal: "w p-", refusal: "SERVER_ROLE_PRINCIPAL_PREFIX must be the lowercase start"},
		"a malformed prefix while off":     {mode: "off", principal: "wp_", refusal: "SERVER_ROLE_PRINCIPAL_PREFIX must be the lowercase start"},
		"another mode":                     {mode: "on", refusal: "SERVER_ROLE_FRONT must be off or enforce"},
		"a capital mode":                   {mode: "Enforce", refusal: "SERVER_ROLE_FRONT must be off or enforce"},
		"no role place":                    {mode: "enforce", form: "access-dispatch@example.com", principal: "wp-", refusal: "SERVER_ROLE_GROUP must be one lowercase group address"},
		"two role places":                  {mode: "enforce", form: "{role}-{role}@example.com", principal: "wp-", refusal: "SERVER_ROLE_GROUP must be one lowercase group address"},
		"the role in the domain":           {mode: "enforce", form: "access@{role}.example.com", principal: "wp-", refusal: "SERVER_ROLE_GROUP must be one lowercase group address"},
		"no domain":                        {mode: "enforce", form: "access-{role}", principal: "wp-", refusal: "SERVER_ROLE_GROUP must be one lowercase group address"},
		"a capital letter":                 {mode: "enforce", form: "Access-{role}@example.com", principal: "wp-", refusal: "SERVER_ROLE_GROUP must be one lowercase group address"},
		"two addresses":                    {mode: "enforce", form: "a-{role}@example.com,b@example.com", principal: "wp-", refusal: "SERVER_ROLE_GROUP must be one lowercase group address"},
		"a malformed form while off":       {mode: "off", form: "nothing", refusal: "SERVER_ROLE_GROUP must be one lowercase group address"},
		"the role alone before the @":      {mode: "enforce", form: "{role}@example.com", principal: "wp-", enforced: true, group: "admin@example.com", workload: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			front, err := Load(settings(map[string]string{"SERVER_ROLE_FRONT": tc.mode, "SERVER_ROLE_GROUP": tc.form, "SERVER_ROLE_PRINCIPAL_PREFIX": tc.principal}),
				"SERVER_ROLE_FRONT", "SERVER_ROLE_GROUP", "SERVER_ROLE_PRINCIPAL_PREFIX")
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("Load = %v, want a refusal containing %q", err, tc.refusal)
				}
				for _, value := range []string{tc.form, tc.principal} {
					if value != "" && strings.Contains(err.Error(), value) {
						t.Fatalf("the refusal %q repeats a setting's value", err)
					}
				}
				var refused *SettingError
				if !errors.As(err, &refused) || !strings.HasPrefix(tc.refusal, refused.Setting+" ") {
					t.Fatalf("Load = %#v, want a *SettingError naming the setting that %q names first", err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if front.Enforced() != tc.enforced {
				t.Fatalf("Enforced = %v, want %v", front.Enforced(), tc.enforced)
			}
			if got := front.Group("admin"); got != tc.group {
				t.Fatalf("Group(admin) = %q, want %q", got, tc.group)
			}
			if _, got := front.WorkloadPrincipal("wp-a@p.iam.gserviceaccount.com"); got != tc.workload {
				t.Fatalf("WorkloadPrincipal(wp-a@...) = %v, want %v", got, tc.workload)
			}
		})
	}
}

func TestTheZeroFrontIsOffAndNamesNoRole(t *testing.T) {
	t.Parallel()
	var front Front
	if front.Enforced() {
		t.Fatal("the zero front enforces")
	}
	roles, err := front.Roles(http.Header{Header: {"access-admin@example.com"}})
	if err != nil {
		t.Fatalf("Roles: %v", err)
	}
	if len(roles.All()) != 0 || front.Group("admin") != "" {
		t.Fatalf("the zero front names roles %v and group %q", roles.All(), front.Group("admin"))
	}
}

func TestRolesReadsTheGroupsOfTheFrontsForm(t *testing.T) {
	t.Parallel()
	front, err := Enforce("access-dispatch-{role}@example.com", "wp-")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		values []string
		roles  []string
		err    error
	}{
		"no header":      {err: ErrMissing},
		"two headers":    {values: []string{"access-dispatch-admin@example.com", "access-dispatch-group-set@example.com"}, err: ErrRepeated},
		"an empty value": {values: []string{""}, roles: nil},
		"one group":      {values: []string{"access-dispatch-access-read@example.com"}, roles: []string{"access-read"}},
		"several groups, sorted": {
			values: []string{"access-dispatch-access-read@example.com,access-dispatch-session-move@example.com"},
			roles:  []string{"access-read", "session-move"},
		},
		"several groups, in another order": {
			values: []string{"access-dispatch-session-move@example.com,access-dispatch-access-read@example.com"},
			roles:  []string{"access-read", "session-move"},
		},
		"another front's group":  {values: []string{"access-broker-admin@example.com,access-dispatch-admin@example.com"}, roles: []string{"admin"}},
		"another domain":         {values: []string{"access-dispatch-admin@example.org"}, roles: nil},
		"the form with no role":  {values: []string{"access-dispatch-@example.com"}, roles: nil},
		"a role that is no name": {values: []string{"access-dispatch--admin@example.com"}, roles: nil},
		"only commas":            {values: []string{","}, err: ErrMalformed},
		"an empty entry":         {values: []string{"access-dispatch-admin@example.com,,access-dispatch-group-set@example.com"}, err: ErrMalformed},
		"a trailing comma":       {values: []string{"access-dispatch-admin@example.com,"}, err: ErrMalformed},
		"a leading comma":        {values: []string{",access-dispatch-admin@example.com"}, err: ErrMalformed},
		"a space after a comma":  {values: []string{"access-dispatch-admin@example.com, access-dispatch-group-set@example.com"}, err: ErrMalformed},
		"a space around a group": {values: []string{" access-dispatch-admin@example.com"}, err: ErrMalformed},
		"a capital letter":       {values: []string{"Access-Dispatch-Admin@Example.com"}, err: ErrMalformed},
		"a group named twice":    {values: []string{"access-dispatch-admin@example.com,access-dispatch-admin@example.com"}, err: ErrMalformed},
		"no address":             {values: []string{"access-dispatch-admin"}, err: ErrMalformed},
		"an address among junk":  {values: []string{"access-dispatch-admin@example.com,not-an-address"}, err: ErrMalformed},
		"a semicolon list":       {values: []string{"access-dispatch-admin@example.com;access-dispatch-group-set@example.com"}, err: ErrMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			header := http.Header{}
			for _, value := range tc.values {
				header.Add(Header, value)
			}
			roles, err := front.Roles(header)
			if !errors.Is(err, tc.err) {
				t.Fatalf("Roles error = %v, want %v", err, tc.err)
			}
			if err != nil {
				return
			}
			if got := roles.All(); !slices.Equal(got, tc.roles) {
				t.Fatalf("roles = %q, want %q", got, tc.roles)
			}
			for _, role := range tc.roles {
				if !roles.Holds(role) {
					t.Fatalf("Holds(%q) = false", role)
				}
			}
			if roles.Holds("group-set") && !slices.Contains(tc.roles, "group-set") {
				t.Fatal("Holds(group-set) = true for a header that names no group-set group")
			}
		})
	}
}

func TestRolesReadsTheHeaderInAnyCase(t *testing.T) {
	t.Parallel()
	front, err := Enforce("access-{role}@example.com", "wp-")
	if err != nil {
		t.Fatal(err)
	}
	header := http.Header{}
	header.Set("x-theorem-roles", "access-admin@example.com")
	roles, err := front.Roles(header)
	if err != nil || !roles.Holds("admin") {
		t.Fatalf("Roles = %v, %v; want admin", roles.All(), err)
	}
}

func TestNamedCutsThePrefixOfTheRolesThatHaveIt(t *testing.T) {
	t.Parallel()
	front, err := Enforce("access-broker-{role}@example.com", "wp-")
	if err != nil {
		t.Fatal(err)
	}
	roles, err := front.Roles(http.Header{Header: {"access-broker-service-legion-daemon@example.com,access-broker-service@example.com,access-broker-exchange-infra@example.com,access-broker-service-dispatch@example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := roles.Named("service-"); !slices.Equal(got, []string{"dispatch", "legion-daemon"}) {
		t.Fatalf("Named(service-) = %q", got)
	}
	if got := roles.Named("exchange-"); !slices.Equal(got, []string{"infra"}) {
		t.Fatalf("Named(exchange-) = %q", got)
	}
	if got := roles.Named("jobs-"); got != nil {
		t.Fatalf("Named(jobs-) = %q", got)
	}
}

func TestRolesFromReadsTheNamedHeaderAlone(t *testing.T) {
	t.Parallel()
	front, err := Enforce("access-broker-{role}@example.com", "wp-")
	if err != nil {
		t.Fatal(err)
	}
	header := http.Header{}
	header.Set(Header, "access-broker-introspect@example.com")
	header.Set(SubjectRolesHeader, "access-broker-exchange-infra@example.com")
	subject, err := front.RolesFrom(header, SubjectRolesHeader)
	if err != nil || !slices.Equal(subject.All(), []string{"exchange-infra"}) {
		t.Fatalf("RolesFrom(%s) = %q, %v; want exchange-infra", SubjectRolesHeader, subject.All(), err)
	}
	caller, err := front.Roles(header)
	if err != nil || !slices.Equal(caller.All(), []string{"introspect"}) {
		t.Fatalf("Roles = %q, %v; want introspect", caller.All(), err)
	}
	header.Del(SubjectRolesHeader)
	if _, err := front.RolesFrom(header, SubjectRolesHeader); !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), SubjectRolesHeader) {
		t.Fatalf("RolesFrom without %s = %v, want ErrMissing naming it", SubjectRolesHeader, err)
	}
}

func TestEachRefusalNamesItsHeader(t *testing.T) {
	t.Parallel()
	front, err := Enforce("access-broker-{role}@example.com", "wp-")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{Header, SubjectRolesHeader} {
		for want, values := range map[error][]string{ErrMissing: nil, ErrRepeated: {"", ""}, ErrMalformed: {"nothing"}} {
			header := http.Header{}
			for _, value := range values {
				header.Add(name, value)
			}
			_, err := front.RolesFrom(header, name)
			if !errors.Is(err, want) || !strings.Contains(err.Error(), name) {
				t.Fatalf("RolesFrom(%s) = %v, want %v naming the header", name, err, want)
			}
		}
	}
	if _, err := front.Roles(http.Header{}); err.Error() != "the request carries no X-Theorem-Roles header, which the role front sets on every request it passes" {
		t.Fatalf("Roles without the header = %q", err)
	}
}

func TestPrincipalReadsOneServiceAccountAddress(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		values    []string
		principal string
		err       error
	}{
		"no header":              {err: ErrMissing},
		"two headers":            {values: []string{"wp-a@p.iam.gserviceaccount.com", "wp-a@p.iam.gserviceaccount.com"}, err: ErrRepeated},
		"a workload principal":   {values: []string{"wp-legion-infra-daemon@theorem-agent-infra.iam.gserviceaccount.com"}, principal: "wp-legion-infra-daemon@theorem-agent-infra.iam.gserviceaccount.com"},
		"a compute account":      {values: []string{"123-compute@developer.gserviceaccount.com"}, principal: "123-compute@developer.gserviceaccount.com"},
		"an empty value":         {values: []string{""}, err: ErrMalformed},
		"two addresses":          {values: []string{"wp-a@p.iam.gserviceaccount.com,wp-b@p.iam.gserviceaccount.com"}, err: ErrMalformed},
		"a capital letter":       {values: []string{"WP-a@p.iam.gserviceaccount.com"}, err: ErrMalformed},
		"a space":                {values: []string{" wp-a@p.iam.gserviceaccount.com"}, err: ErrMalformed},
		"a person":               {values: []string{"ada@example.com"}, err: ErrMalformed},
		"a lookalike domain":     {values: []string{"wp-a@p.iam.gserviceaccount.com.example.com"}, err: ErrMalformed},
		"the domain without one": {values: []string{"wp-a@gserviceaccount.com"}, err: ErrMalformed},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, header := range []string{PrincipalHeader, SubjectPrincipalHeader} {
				h := http.Header{}
				for _, value := range tc.values {
					h.Add(header, value)
				}
				got, err := Principal(h, header)
				if !errors.Is(err, tc.err) || got != tc.principal {
					t.Fatalf("Principal(%s) = %q, %v; want %q, %v", header, got, err, tc.principal, tc.err)
				}
				if err != nil && !strings.Contains(err.Error(), header) {
					t.Fatalf("the refusal %q does not name %s", err, header)
				}
			}
		})
	}
}

func TestWorkloadPrincipalNamesTheServiceAccountsOfThePrefix(t *testing.T) {
	t.Parallel()
	front, err := Enforce("access-broker-{role}@example.com", "wp-")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		address  string
		workload string
		ok       bool
	}{
		"a workload principal":         {address: "wp-legion-infra-daemon@theorem-agent-infra.iam.gserviceaccount.com", workload: "legion-infra-daemon", ok: true},
		"one in another project":       {address: "wp-cipherd@theorem-app-cipher.iam.gserviceaccount.com", workload: "cipherd", ok: true},
		"one in capitals":              {address: "WP-Legion-Worker@Theorem-Agent-Infra.iam.gserviceaccount.com", workload: "legion-worker", ok: true},
		"another service account":      {address: "dispatch-cipher@theorem-agent-infra.iam.gserviceaccount.com"},
		"the prefix later in the name": {address: "legion-wp-worker@theorem-agent-infra.iam.gserviceaccount.com"},
		"the prefix alone":             {address: "wp-@theorem-agent-infra.iam.gserviceaccount.com"},
		"a person of the prefix":       {address: "wp-ada@example.com"},
		"a lookalike domain":           {address: "wp-a@p.iam.gserviceaccount.com.example.com"},
		"a compute account":            {address: "123-compute@developer.gserviceaccount.com"},
		"an empty address":             {address: ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			workload, ok := front.WorkloadPrincipal(tc.address)
			if ok != tc.ok || workload != tc.workload {
				t.Fatalf("WorkloadPrincipal(%q) = %q, %v; want %q, %v", tc.address, workload, ok, tc.workload, tc.ok)
			}
		})
	}
	var off Front
	if _, ok := off.WorkloadPrincipal("wp-a@p.iam.gserviceaccount.com"); ok {
		t.Fatal("a front with no principal prefix names a workload principal")
	}
}

package rolebootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

var buildCommit string

// The proof builds this small executable against each retained source. It calls
// that source's actual storetest, not a copy of the template/bootstrap SQL.
func TestRoleStoretestBootstrap(t *testing.T) {
	// Not parallel: the external driver starts two independent executables.
	if os.Getenv(storetest.DatabaseURLEnv) == "" || buildCommit == "" {
		t.Fatal("the separate bootstrap process requires its server and build stamp")
	}
	serving := storetest.URL(t)
	fmt.Println("role-storetest-returned: authenticated capability returned")
	admin := storetest.AdminURL(t, serving)
	conn, err := pgx.Connect(t.Context(), serving)
	if err != nil {
		t.Fatal("the storetest serving LOGIN did not authenticate")
	}
	defer conn.Close(context.Background())
	var session, current string
	var create, owner bool
	var version int
	if err := conn.QueryRow(t.Context(), `select session_user::text,current_user::text,
		pg_catalog.has_schema_privilege(current_user,'broker_test','CREATE'),
		exists(select from pg_catalog.pg_class c where c.relnamespace='broker_test'::regnamespace and pg_catalog.pg_get_userbyid(c.relowner)=current_user),
		current_setting('server_version_num')::integer`).Scan(&session, &current, &create, &owner, &version); err != nil {
		t.Fatal(err)
	}
	if version/10000 != 18 || session != current || session == "postgres" || session == "cipher_migrate" || create || owner {
		t.Fatal("storetest did not return an authenticated restricted serving LOGIN")
	}
	observer, err := pgx.Connect(t.Context(), admin)
	if err != nil {
		t.Fatal("storetest administrator capability did not authenticate")
	}
	defer observer.Close(context.Background())
	var safe bool
	if err := observer.QueryRow(t.Context(), `select count(*)=2 and bool_and(not(rolcanlogin or rolsuper or rolcreatedb or rolcreaterole or rolreplication or rolbypassrls))
		and not exists(select from pg_catalog.pg_auth_members m join pg_catalog.pg_roles r on r.oid=m.member where r.rolname in('cipher_migrate','cipher_serving'))
		from pg_catalog.pg_roles where rolname in('cipher_migrate','cipher_serving')`).Scan(&safe); err != nil || !safe {
		t.Fatal("storetest accepted unsafe fixed role attributes or memberships")
	}
	data, err := json.Marshal(map[string]any{"head": buildCommit, "server_version_num": version, "authenticated_login": session, "current_user": current, "schema_create": create, "owns_object": owner, "fixed_roles_safe": safe})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("role-storetest-observation: %s\n", data)
}

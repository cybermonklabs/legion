package testnats

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
)

// StorePlaces are the places from which a program signs in to the hub that holds its stores: a hub
// without accounts, the account that holds the stores, and an account of clients beside it. Each
// starts such a hub and answers a login of the stores' account and the program's. A message that a
// push consumer sends reaches the account of the clients only at an address in delivered. The
// account of the stores has a name of its own, because NATS refuses a configuration that names $G.
func StorePlaces(delivered ...string) map[string]func(testing.TB) (stores, program string) {
	return map[string]func(testing.TB) (string, string){
		"on-a-hub-without-accounts": func(t testing.TB) (string, string) {
			t.Helper()
			_, uri := Start(t)
			return uri, uri
		},
		"beside-its-stores": func(t testing.TB) (string, string) {
			t.Helper()
			stores, _ := startStoreAccounts(t, delivered)
			return stores, stores
		},
		"in-the-account-of-the-clients": func(t testing.TB) (string, string) {
			t.Helper()
			return startStoreAccounts(t, delivered)
		},
	}
}

func startStoreAccounts(t testing.TB, delivered []string) (storesURL, clientsURL string) {
	t.Helper()
	const stores, clients = "STORES", "CLIENTS"
	exports := []string{`{ service: "$JS.API.>", response_type: stream }`}
	imports := []string{fmt.Sprintf(`{ service: { account: %s, subject: "$JS.API.>" } }`, stores)}
	for _, service := range []string{"$JS.ACK.>", "$JS.FC.>", "$KV.>", "notifications.>"} {
		exports = append(exports, fmt.Sprintf("{ service: %q }", service))
		imports = append(imports, fmt.Sprintf("{ service: { account: %s, subject: %q } }", stores, service))
	}
	for _, address := range delivered {
		exports = append(exports, fmt.Sprintf("{ stream: %q }", address))
		imports = append(imports, fmt.Sprintf("{ stream: { account: %s, subject: %q } }", stores, address))
	}
	_, uri := StartConfig(t, fmt.Sprintf(`jetstream {}
accounts {
  %[1]s {
    jetstream: enabled
    users: [ { user: %[1]q, password: %[1]q } ]
    exports: [ %[3]s ]
  }
  %[2]s {
    users: [ { user: %[2]q, password: %[2]q } ]
    imports: [ %[4]s ]
  }
}
`, stores, clients, strings.Join(exports, ", "), strings.Join(imports, ", ")), []string{"-js"}, false)
	as := func(account string) string {
		login, err := url.Parse(uri)
		if err != nil {
			t.Fatalf("parse the server's URL %s: %v", uri, err)
		}
		login.User = url.UserPassword(account, account)
		return login.String()
	}
	return as(stores), as(clients)
}

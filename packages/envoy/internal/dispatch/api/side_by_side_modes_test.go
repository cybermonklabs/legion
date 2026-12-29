package api

import (
	"crypto/ecdsa"
	"encoding/base64"
	"flag"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

var (
	sideBySideList = flag.String(sidebyside.ListFlag, "",
		"write every mount, and whether a drive holds a request for it, to this file, for cmd/dispatch-side-by-side")
	sideBySideRecord = flag.String(sidebyside.RecordFlag, "",
		"record the drives' requests of the world and the mounts this directory's selection names, then serve the world's fakes until standard input closes, for cmd/dispatch-side-by-side")
	sideBySideServe = flag.String(sidebyside.ServeFlag, "",
		"serve the world this file names on the database it names until standard input closes, for cmd/dispatch-side-by-side")
)

// sideBySideKeys holds the key of each broker caller the process made, by its JWK coordinates, so
// that the recorder can hand the run the key a recorded DPoP proof was signed with.
var sideBySideKeys = struct {
	sync.Mutex
	byID map[string]*ecdsa.PrivateKey
}{byID: map[string]*ecdsa.PrivateKey{}}

func keepSideBySideKey(key *ecdsa.PrivateKey) {
	sideBySideKeys.Lock()
	defer sideBySideKeys.Unlock()
	sideBySideKeys.byID[sideBySideKeyID(key.X.FillBytes(make([]byte, 32)), key.Y.FillBytes(make([]byte, 32)))] = key
}

func sideBySideKeyID(x, y []byte) string {
	return base64.RawURLEncoding.EncodeToString(x) + "." + base64.RawURLEncoding.EncodeToString(y)
}

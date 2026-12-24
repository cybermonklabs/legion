package dashboard // want `^lockwaits: internal/dispatch/dashboard holds a site of lockwaits\.HelperSites \(internal/dispatch/dashboard/dashboard\.go lockAssets\), and no test file of package dashboard itself declares a test whose name ends in PastTheRolesDefault`

import "testing"

// TestTheAssetsPublish is a test, and its name does not end in PastTheRolesDefault.
func TestTheAssetsPublish(t *testing.T) {}

// TestTheAssetsLockPastTheRolesDefaultLater has a name that does not end in PastTheRolesDefault.
func TestTheAssetsLockPastTheRolesDefaultLater(t *testing.T) {}

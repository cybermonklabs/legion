//go:build unix

package testnats

import (
	"fmt"
	"math"
	"time"

	"github.com/nats-io/jwt/v2"
	natsserver "github.com/nats-io/nats-server/v2/server"
)

const responseThreshold = time.Duration(math.MaxInt64)

func outliveResponseTimers(srv *natsserver.Server) error {
	system := srv.SystemAccount()
	if system == nil {
		return nil
	}
	accounts, err := srv.Accountz(&natsserver.AccountzOptions{Account: system.GetName()})
	if err != nil {
		return fmt.Errorf("list the exports of the system account %s: %w", system.GetName(), err)
	}
	if accounts.Account.Jwt != "" {
		return nil
	}
	for _, export := range accounts.Account.Exports {
		if export.Type != jwt.Service {
			continue
		}
		if err := system.SetServiceExportResponseThreshold(string(export.Subject), responseThreshold); err != nil {
			return fmt.Errorf("set the response threshold of the system account's export %q: %w", export.Subject, err)
		}
	}
	return nil
}

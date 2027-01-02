package processcmd

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runEnvoyRequestSign(ctx context.Context, x dispatchcli.Exec, _ []string) error {
	flags := x.Command().Flags()
	values := map[string]string{}
	for _, name := range []string{"method", "url", "session"} {
		flag := flags.Lookup(name)
		if flag == nil || !flag.Changed {
			continue
		}
		value := flag.Value.String()
		if strings.TrimSpace(value) == "" {
			return refuse(x, signPrefix, clikit.BadUsage, "--"+name+" needs a value. Run dispatch envoy-request sign --help.")
		}
		values[name] = value
	}
	for _, name := range []string{"method", "url"} {
		if _, ok := values[name]; !ok {
			return refuse(x, signPrefix, clikit.BadUsage, "--"+name+" is required. Run dispatch envoy-request sign --help.")
		}
	}
	return sign(ctx, x, signRequest{
		prefix:  signPrefix,
		method:  strings.ToUpper(strings.TrimSpace(values["method"])),
		url:     values["url"],
		session: strings.TrimSpace(values["session"]),
	})
}

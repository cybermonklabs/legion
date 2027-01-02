package processcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func runEnvoyCredential(ctx context.Context, x dispatchcli.Exec, args []string) error {
	fields := map[string]string{"--method": "method", "--url": "url", "--session": "session"}
	values := map[string]string{}
	for at := 0; at < len(args); at++ {
		word := args[at]
		if word == "--help" || word == "-h" {
			return x.Print(clikit.Protocol, nil, credentialHelp)
		}
		flag, inline, hasInline := strings.Cut(word, "=")
		field, known := fields[flag]
		if !known {
			return refuse(x, credentialPrefix, clikit.BadUsage, "unknown argument "+quoted(word)+". Run dispatch envoy-credential --help.")
		}
		value, given := inline, hasInline
		if !hasInline {
			at++
			if at < len(args) {
				value, given = args[at], true
			}
		}
		if !given || strings.TrimSpace(value) == "" {
			return refuse(x, credentialPrefix, clikit.BadUsage, flag+" needs a value. Run dispatch envoy-credential --help.")
		}
		if field != "url" {
			value = strings.TrimSpace(value)
		}
		values[field] = value
	}
	for _, name := range []string{"method", "url"} {
		if _, ok := values[name]; !ok {
			return refuse(x, credentialPrefix, clikit.BadUsage, "--"+name+" is required. Run dispatch envoy-credential --help.")
		}
	}
	return sign(ctx, x, signRequest{
		prefix:  credentialPrefix,
		method:  strings.ToUpper(values["method"]),
		url:     values["url"],
		session: values["session"],
	})
}

func quoted(word string) string {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(word)
	return strings.TrimSuffix(out.String(), "\n")
}

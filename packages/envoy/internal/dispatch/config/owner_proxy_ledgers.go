package config

import (
	"errors"
	"regexp"
	"strings"
)

const OwnerProxyLedgersSetting = "DISPATCH_OWNER_PROXY_LEDGERS"

var proxyLedgerRef = regexp.MustCompile(`^dispatch://(?:[A-Z][A-Z0-9]*|[A-Z][A-Z0-9]*-\d+/(?:artifact/[A-Za-z0-9_.-]+|spec)|[A-Z][A-Z0-9]*/(?:artifact/[A-Za-z0-9_.-]+|spec))$`)

// ParseOwnerProxyLedgers reads the space-separated login and Dispatch address pairs.
func ParseOwnerProxyLedgers(value string) (map[string]string, error) {
	ledgers := make(map[string]string)
	for _, entry := range strings.Fields(value) {
		login, ref, ok := strings.Cut(entry, "=")
		login = strings.ToLower(login)
		if !ok || login == "" || !proxyLedgerRef.MatchString(ref) || ledgers[login] != "" {
			return nil, errors.New(OwnerProxyLedgersSetting + " requires one login=dispatch://PROJECT entry per owner, separated by spaces. The address can also name a project or issue document.")
		}
		ledgers[login] = ref
	}
	return ledgers, nil
}

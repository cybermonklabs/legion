package prepush

import (
	"fmt"
	"strings"
)

// BrokerSecrets hands the named secrets to one step's command through the secrets broker's
// client at bin: `bin NAME... -- env -u <each broker variable> -- <command>`. The client reads
// brokerEnv, the variables it needs to reach the broker and name this session, puts each granted
// secret into the command's environment under its name, and execs it; env then removes those
// variables, so the command holds its own environment and the secrets alone. This process, the
// preparations and every other step never hold the value. The broker's agent tier grants it to
// any session the deployment enrolled, so this keeps the value out of what does not ask for it;
// it is no boundary against a process of the same identity that asks the broker itself.
func BrokerSecrets(bin string, brokerEnv []string) func(names []string) ([]string, []string, error) {
	return func(names []string) ([]string, []string, error) {
		if bin == "" {
			return nil, nil, fmt.Errorf("no secrets broker client is on this machine, so %s cannot be handed to the step", strings.Join(names, ", "))
		}
		wrap := append([]string{bin}, names...)
		wrap = append(wrap, "--", "env")
		for _, kv := range brokerEnv {
			k, _, _ := strings.Cut(kv, "=")
			wrap = append(wrap, "-u", k)
		}
		return append(wrap, "--"), brokerEnv, nil
	}
}

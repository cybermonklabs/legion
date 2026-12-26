package api

import "github.com/sjawhar/envoy/internal/dispatch/store"

func installTriggers(query func(string, ...any)) {
	query("set local lock_timeout = '1s';\n" + store.TriggerSQL()) // want `^ownerlocks: internal/dispatch/api/trigger_text\.go holds the trigger function's text of internal/dispatch/store/trigger_text\.go \S+, which only a migration may install, and Go can send it: installTriggers passes it to query$`
}

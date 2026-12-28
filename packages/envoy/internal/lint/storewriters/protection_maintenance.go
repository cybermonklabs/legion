package storewriters

import "strings"

func protectionMaintenanceOnly(site, text string) bool {
	text = strings.Replace(strings.ToLower(strings.Join(strings.Fields(text), " ")), "update ", "", 1)
	switch site {
	case "store/session_tuples.go#stepSessionTuplesIn":
		return text == "public.graph_tuples set project_key = project_key where seq = any($1::bigint[])"
	case "store/row_security_propagation.go#sessionTuplesFinishSQL":
		return text == "if not exists (select from public.session_tuple_marks where session_id = new.id) then "+
			"public.graph_tuples set project_key = project_key where (to_kind = 'session' and to_id = new.id) or (from_kind = 'session' and from_id = new.id and to_kind <> 'value'); end if;"
	default:
		return false
	}
}

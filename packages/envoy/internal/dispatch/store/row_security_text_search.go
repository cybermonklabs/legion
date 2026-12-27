package store

import "fmt"

var requestRowViewer = RowSecurityViewer{
	Projects: "(select public.dispatch_viewer_projects())",
	Open:     "(select public.dispatch_viewer_open())",
	Parties:  "(select public.dispatch_viewer_parties())",
}

func requestReadSQL(name, parameters, arguments, returns, settings, body string) string {
	return fmt.Sprintf(`create function public.%[1]s(%[2]s) returns %[4]s
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp%[5]s
as $$
%[6]s
$$;
revoke all on function public.%[1]s(%[3]s) from public;
grant execute on function public.%[1]s(%[3]s) to dispatch_app;
`, name, parameters, arguments, returns, settings, body)
}

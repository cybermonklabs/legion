package api

func identityLiterals(exec func(string, ...any), key string) {
	exec("update issues set title = $T$x$t$ $T$, project_key = 'OTHER' where key=$1", key) // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("update issues set title = $t$x$T$ $t$, project_key = 'OTHER' where key=$1", key) // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("select $outer$update issues set title = $T$x$t$ $T$, project_key = 'OTHER' where key=$1$outer$")
	exec("select 'update issues set title = $T$x$t$ $T$, project_key = ''OTHER'' where key=$1'")
	exec("update issues set title = $$update issues set project_key = 'OTHER'$$ where key=$1", key)
	exec("insert into issues (key, project_key, title) values ($1, 'A', $$do update set project_key = 'OTHER'$$)", key)
	exec("update issues set title = (select project_key = 'OTHER' from drafts where key=$1) where key=$1", key)
	exec("update issues set title = array['project_key = OTHER', 'key = OTHER'], project_key = 'OTHER' where key=$1", key) // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("update issues set title[1] = 'project_key = OTHER' where key=$1", key)
	exec("update issues set title.part = 'project_key = OTHER' where key=$1", key)
	exec("insert into issues (key, project_key, title) values ($1, 'A', 'title') on conflict (key) do update set (title, project_key) = (excluded.title, excluded.project_key)", key) // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec("with created as (insert into issues (key, project_key) values ($1, 'A') returning key) insert into project_links (project_key) select key from created on conflict (project_key) do update set project_key = excluded.project_key", key)
	exec(`update "public"."issues" as "i" set "project_key" = 'OTHER' where "i".key=$1`, key) // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec(`update "ISSUES" set project_key = 'OTHER' where key=$1`, key)
	exec(`update issues set "PROJECT_KEY" = 'OTHER' where key=$1`, key)
	exec(`update issues set project_key = 'OTHER' /* unfinished`, key) // want `^issuecolumns: .* changes an existing issue's key or project_key`
	exec(`update issues set key = 'OTHER-1'; select "unfinished`, key) // want `^issuecolumns: .* changes an existing issue's key or project_key`
	set := func(column string, value any) {}
	set(`"key`, key)
	set(`"project_key`, key)
	set(`key /* unfinished`, key)
	set(`"project_key" /* unfinished`, key)
	set(`"key" /* complete */`, key) // want `^issuecolumns: .* changes an existing issue's key or project_key`
}

-- name: DeleteSessionGroup :one
delete from delivery_session_groups where id = $1::uuid returning id::text;

-- name: ListSessionGroups :many
select g.id::text, g.name,
	coalesce(array_agg(m.session_id order by m.session_id) filter (where m.session_id is not null), '{}'),
	g.created_by, g.created_at, g.updated_by, g.updated_at from delivery_session_groups g
	left join delivery_session_group_members m on m.group_id = g.id
		group by g.id order by lower(g.name), g.id;

-- name: GetSessionGroup :one
select g.id::text, g.name,
	coalesce(array_agg(m.session_id order by m.session_id) filter (where m.session_id is not null), '{}'),
	g.created_by, g.created_at, g.updated_by, g.updated_at from delivery_session_groups g
	left join delivery_session_group_members m on m.group_id = g.id where g.id = $1::uuid group by g.id;

-- name: RefuseTakenName :one
select name from delivery_session_groups
		where lower(name) = lower($1) and id is distinct from $2::uuid;

-- name: WriteSessionGroup :one
select g.id::text, g.name,
	coalesce(array_agg(m.session_id order by m.session_id) filter (where m.session_id is not null), '{}'),
	g.created_by, g.created_at, g.updated_by, g.updated_at from delivery_session_groups g
	left join delivery_session_group_members m on m.group_id = g.id where g.id = $1::uuid group by g.id;

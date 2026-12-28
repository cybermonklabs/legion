package embedqueue

const sessions = "select coalesce((select jsonb_array_length(sessions) from route_roster), 0)"

const kept = "insert into route_roster (answered) values (true)"

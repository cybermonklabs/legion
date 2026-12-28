package embedqueue

const titles = "select entry->>'title' from public.route_roster roster, jsonb_array_elements(roster.sessions) entry" // want `a read of route_roster in internal/dispatch/embedqueue/titles.go, which rosterreads.Readers does not name`

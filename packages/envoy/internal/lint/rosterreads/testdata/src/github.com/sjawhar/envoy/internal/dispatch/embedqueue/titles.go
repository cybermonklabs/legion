package embedqueue

const titles = "select entry->>'title' from public.route_roster roster, jsonb_array_elements(roster.sessions) entry" // want `a read of route_roster in internal/dispatch/embedqueue/titles.go, which rosterreads.Readers does not name`

type route struct{ Description string }

var described = route{Description: "The titles come from " + "route_roster, which stores the listener's session list."}

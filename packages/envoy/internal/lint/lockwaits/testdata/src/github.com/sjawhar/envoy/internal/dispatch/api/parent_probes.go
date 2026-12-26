package api

func generatedProbe() string {
	return "perform 1 from public.artifacts source where source.id = $1 for key share;"
}

func generatedDefinition() string {
	return "create function fixture() returns trigger language plpgsql as $$ begin perform 1 from public.artifacts source where source.id = new.id for key share; return new; end $$;"
}

func sentProbe() string {
	return "select 1 from public.artifacts source where source.id = $1 for key share" // want `^lockwaits: .* sentProbe is in lockwaits\.Exemptions as a generated parent-key-share probe, but it is not a parent-key-share PL/pgSQL fragment:`
}

func strongerProbe() string {
	return "perform 1 from public.artifacts source where source.id = $1 for update;" // want `^lockwaits: .* strongerProbe is in lockwaits\.Exemptions as a generated parent-key-share probe, but it is not a parent-key-share PL/pgSQL fragment:`
}

func advisoryProbe() string {
	return "perform 1 from public.artifacts source where source.id = $1 for key share; perform pg_advisory_xact_lock(1);" // want `^lockwaits: .* advisoryProbe is in lockwaits\.Exemptions as a generated parent-key-share probe, but it is not a parent-key-share PL/pgSQL fragment:`
}

func addedProbe() string {
	return "perform 1 from public.artifacts source where source.id = $1 for key share; perform 1 from public.issues source where source.key = $2 for key share;" // want `^lockwaits: .* addedProbe is in lockwaits\.Exemptions as a generated parent-key-share probe, but it has 2 waiting row locks, want 1:`
}

func unlistedProbe() string {
	return "perform 1 from public.artifacts source where source.id = $1 for key share;" // want `^lockwaits: .* unlistedProbe takes a lock that waits, outside the lock-wait helpers and on neither list:`
}

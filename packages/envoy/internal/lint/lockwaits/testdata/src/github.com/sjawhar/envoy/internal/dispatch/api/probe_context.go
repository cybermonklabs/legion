package api

func mixedDefinition() string {
	return "create function fixture() returns void language plpgsql as $$ begin return; end $$; select 1 from public.artifacts source where source.id = $1 for key share;" // want `^lockwaits: .* mixedDefinition is in lockwaits\.Exemptions as a generated parent-key-share probe, but it is not a parent-key-share PL/pgSQL fragment:`
}

func quotedPerform() string {
	return "select 'perform 1 from public.artifacts source where source.id = $1 for key share;'" // want `^lockwaits: .* quotedPerform is in lockwaits\.Exemptions as a generated parent-key-share probe, but it is not a parent-key-share PL/pgSQL fragment:`
}

func quotedCreate() string {
	return "select 'create function fixture() returns void language plpgsql'; select 1 from public.artifacts source where source.id = $1 for key share;" // want `^lockwaits: .* quotedCreate is in lockwaits\.Exemptions as a generated parent-key-share probe, but it is not a parent-key-share PL/pgSQL fragment:`
}

func conditionalPerform() string {
	return "if tg_op <> 'DELETE' or old.issue_key is null then\nelse\n  perform 1 from public.issues source where source.key = old.issue_key for key share;\n  if found then\n  end if;\nend if;"
}

func commentedDefinition() string {
	return "-- The function's probe runs inside the guarded write.\ncreate function fixture() returns trigger language plpgsql as $probe$ begin perform 1 from public.artifacts source where source.id = new.id for key share; return new; end $probe$;"
}

func quotedBodyPerform() string {
	return "create function fixture() returns trigger language plpgsql as $$ begin raise notice 'perform 1 from public.artifacts source where source.id = new.id for key share;'; return new; end $$;" // want `^lockwaits: .* quotedBodyPerform is in lockwaits\.Exemptions as a generated parent-key-share probe, but it is not a parent-key-share PL/pgSQL fragment:`
}

func definitionWrongLanguage() string {
	return "create function fixture() returns integer language sql as $$ select 1 from public.artifacts source where source.id = $1 for key share; $$;" // want `^lockwaits: .* definitionWrongLanguage is in lockwaits\.Exemptions as a generated parent-key-share probe, but it is not a parent-key-share PL/pgSQL fragment:`
}

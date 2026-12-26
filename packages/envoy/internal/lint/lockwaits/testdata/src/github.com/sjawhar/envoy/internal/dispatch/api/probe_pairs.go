package api

func generatedPair() string {
	return "perform 1 from public.comments p where p.id = new.reply_to for key share; perform 1 from public.asks p where p.id = new.ask_id for key share;"
}

func shortenedPair() string {
	return "perform 1 from public.comments p where p.id = new.reply_to for key share;" // want `^lockwaits: .* shortenedPair is in lockwaits\.Exemptions as two generated parent-key-share probes, but it has 1 waiting row locks, want 2:`
}

func strengthenedPair() string {
	return "perform 1 from public.comments p where p.id = new.reply_to for key share; perform 1 from public.asks p where p.id = new.ask_id for no key update;" // want `^lockwaits: .* strengthenedPair is in lockwaits\.Exemptions as two generated parent-key-share probes, but it is not a parent-key-share PL/pgSQL fragment:`
}

func tableProbe() string {
	return "perform 1 from public.artifacts source where source.id = $1 for key share; lock table public.artifacts in share mode;" // want `^lockwaits: .* tableProbe is in lockwaits\.Exemptions as a generated parent-key-share probe, but it is not a parent-key-share PL/pgSQL fragment:`
}

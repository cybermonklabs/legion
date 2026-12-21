package plantinert

// hooked are options whose hook a test sets, the one store options.hook has.
func hooked(hook func()) options { return options{hook: hook} }

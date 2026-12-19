package api

func routeScopeRefusal(step string) error { return nil }

func authorityRefusal(step string) error { return nil }

func shortcutRefusal(step string) error { return nil }

func readStepTargets(step string) error { return nil }

// judgeStep swaps two predicates and calls one no wrapper names.
func (s *server) judgeStep(step string, judge func(string) error) error { // want `judgelayers: judgeStep calls the predicates authorityRefusal, routeScopeRefusal, readStepTargets, judge; routeLayers' wrappers want routeScopeRefusal, authorityRefusal, readStepTargets, judge`
	if err := authorityRefusal(step); err != nil {
		return err
	}
	if err := routeScopeRefusal(step); err != nil {
		return err
	}
	if err := shortcutRefusal(step); err != nil { // want `judgelayers: judgeStep calls shortcutRefusal, which judgelayers.LayerPredicates holds no row for`
		return err
	}
	if err := readStepTargets(step); err != nil {
		return err
	}
	return judge(step)
}

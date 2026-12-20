package api

func deniedStep(err error) string { return err.Error() }

func allowedStep() string { return "allowed" }

func shortcutRefusal(step string) error { return nil }

// judgeStep judges one rule outside routeLayerTable's loop, which no row of the table runs.
func (s *server) judgeStep(route *apiRoute, step string, judge func(string) error) (string, error) {
	refused := func(err error) (string, error) { return deniedStep(err), nil }
	for _, layer := range routeLayerTable {
		if !layer.applies(route) {
			continue
		}
		if err := layer.judge(s, step); err != nil {
			return refused(err)
		}
	}
	if err := shortcutRefusal(step); err != nil { // want `^judgelayers: judgeStep calls shortcutRefusal, which judgelayers\.JudgeStepCalls does not name: judge a layer's rule in its row's judge in routeLayerTable, or name the call in JudgeStepCalls with why it judges no layer$`
		return refused(err)
	}
	if err := judge(step); err != nil {
		return refused(err)
	}
	return allowedStep(), nil
}

package api

import "context"

// Each judge and judgeStep reaches nothing.

func (s *server) judgeStep(ctx context.Context, q queryer, step ruleStep) error { return nil }

func (s *server) judgeA(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	return nil, nil
}

func (s *server) judgeB(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	return nil, nil
}

func (s *server) judgeC(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	return nil, nil
}

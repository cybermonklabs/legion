package api

import "context"

func skillScenariosCarryCaller(ctx context.Context, caller resolvedCaller) context.Context {
	return context.WithValue(context.WithValue(ctx, resolvedCallerKey{}, caller), admittedCallerKey{}, caller)
}

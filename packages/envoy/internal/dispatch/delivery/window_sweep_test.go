package delivery

import "context"

func (r *WindowReconcile) Pass(ctx context.Context) error {
	_, err := r.sweep(ctx, true)
	return err
}

func (r *WindowReconcile) Repair(ctx context.Context) error {
	_, err := r.Sweep(ctx)
	return err
}

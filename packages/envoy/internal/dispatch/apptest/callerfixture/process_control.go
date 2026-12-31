//go:build testhooks

package callerfixture

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/processcontrol"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

func NewProcessControl(t *testing.T) ProcessControl {
	t.Helper()
	client := processcontrol.New()
	t.Cleanup(func() { _ = client.Close() })
	return processControl{Client: client}
}

type processControl struct{ *processcontrol.Client }

func (control processControl) QuestionMapContext(ctx context.Context, tag string) (sidebyside.QuestionMapTagContext, error) {
	aad, err := control.QuestionMapAAD(ctx, tag)
	return sidebyside.QuestionMapTagContext{AAD: aad}, err
}

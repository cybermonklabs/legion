//go:build modellive

package changeplan

import (
	"context"
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

func FillLiveForTest(ctx context.Context, source Source, catalogue goingapi.Catalogue, name string, request Request) (string, error) {
	operation, _ := catalogue.Named(name)
	changes, said, err := fillOperations(ctx, source, catalogue, operation, request)
	var asked askError
	if errors.As(err, &asked) {
		return "asks: " + asked.question, nil
	}
	if err != nil {
		return "", err
	}
	rows := []string{said}
	for _, change := range changes {
		rows = append(rows, string(change.Arguments))
	}
	return strings.Join(rows, " | "), nil
}

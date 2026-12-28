package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"

func skillScenariosUploadPrecondition(input artifactUploadInput) *model.EditPrecondition {
	return input.precondition
}

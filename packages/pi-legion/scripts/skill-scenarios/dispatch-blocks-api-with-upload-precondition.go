package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

func skillScenariosUploadPrecondition(input artifactUploadInput) *model.EditPrecondition {
	return input.precondition
}

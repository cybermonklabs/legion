package api

import "github.com/cybermonklabs/legion/dispatch/internal/model"

func skillScenariosUploadPrecondition(input artifactUploadInput) *model.EditPrecondition {
	return input.precondition
}

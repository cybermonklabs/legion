package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func skillScenariosUploadArtifactFor(w http.ResponseWriter, r *http.Request) {
	skillScenariosServer().UploadArtifactFor(w, r, core.ArtifactTarget{}, core.RecoveryHandle[core.UploadRecovery]{})
}

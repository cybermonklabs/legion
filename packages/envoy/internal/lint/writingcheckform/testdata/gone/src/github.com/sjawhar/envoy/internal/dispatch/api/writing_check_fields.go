package api

import "reflect"

type proseMark struct {
	prose bool
	why   string
}

var markName = proseMark{why: "a name of a few words"}

type actor struct {
	Kind string `json:"kind"`
}

var proseRegistry = map[reflect.Type]map[string]proseMark{ // want `^\Qwritingcheckform: proseRegistry has no entry for jsonArtifactUpload\E`
	reflect.TypeFor[actor](): {"kind": markName},
}

var artifactUploadFormValues = map[string]proseMark{ // want `^\Qwritingcheckform: artifactUploadFormValues does not mark the upload's content form value prose\E`
	"summary": markName, // want `^\Qwritingcheckform: artifactUploadFormValues does not mark the upload's summary form value prose\E`
}

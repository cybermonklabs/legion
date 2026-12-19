package api

import "reflect"

type proseMark struct {
	prose bool
	why   string
	raw   reflect.Type
}

var (
	markProse = proseMark{prose: true}
	markName  = proseMark{why: "a name of a few words"}
	markTime  = proseMark{why: "a " + "time"}
)

// rawAs is a mark a function returns.
func rawAs[T any]() proseMark {
	return proseMark{raw: reflect.TypeFor[T](), why: "an object the registry reads through its own members"}
}

// heldMarks holds marks the rule does not follow into.
var heldMarks = map[string]proseMark{"time": markTime}

type jsonArtifactUpload struct {
	Content string `json:"content"`
	Summary string `json:"summary"`
	Name    string `json:"name"`
	Actor   actor  `json:"actor"`
}

// proseRegistry marks the JSON upload's members: its name prose, which the form's mark of the same
// value contradicts.
var proseRegistry = map[reflect.Type]map[string]proseMark{
	reflect.TypeFor[actor](): {"kind": markName},
	reflect.TypeFor[jsonArtifactUpload](): {
		"content": markProse, "summary": markProse, "name": markProse, "actor": rawAs[actor](),
	},
}

var artifactUploadFormValues = map[string]proseMark{
	"content":         markProse,
	"summary":         markProse,
	"actor":           rawAs[actor](),
	"name":            markName, // want `^\Qwritingcheckform: artifactUploadFormValues marks the upload's form value "name" prose=false, and proseRegistry marks the JSON upload's member prose=true\E`
	"file":            {why: "a file's bytes"},
	"primary":         {why: "a value the server reads as a number"},
	"precondition":    heldMarks["time"], // want `^\Qwritingcheckform: the rule cannot read the mark artifactUploadFormValues gives "precondition"\E`
	uploadSourceField: proseMark{why: "one of a fixed set of values"},
	"retired":         markTime, // want `^\Qwritingcheckform: artifactUploadFormValues marks "retired", which no upload reads or declares: delete the line\E`
}

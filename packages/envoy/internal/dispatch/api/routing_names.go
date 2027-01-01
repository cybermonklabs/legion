package api

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"

// These names go when their last user names them in platform/routing.
type (
	AnswerSet     = routing.AnswerSet
	ResponseEntry = routing.ResponseEntry
	UnionArm      = routing.UnionArm
)

const (
	DefaultRefusalDescription = routing.DefaultRefusalDescription
	SchemaPrefix              = routing.SchemaPrefix
)

var (
	AdviceSchema    = routing.AdviceSchema
	AdvisedName     = routing.AdvisedName
	AdvisedV1       = routing.AdvisedV1
	AdvisedV2       = routing.AdvisedV2
	Camel           = routing.Camel
	GenericName     = routing.GenericName
	GoTypeName      = routing.GoTypeName
	GroupArms       = routing.GroupArms
	KeyedMembers    = routing.KeyedMembers
	MultipartSchema = routing.MultipartSchema
	NullableSchema  = routing.NullableSchema
	OperationID     = routing.OperationID
	RecipientAnswer = routing.RecipientAnswer
	SchemaName      = routing.SchemaName
	StatusResponse  = routing.StatusResponse
	UnionBody       = routing.UnionBody
	UnionSchema     = routing.UnionSchema
)

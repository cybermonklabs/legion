package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

// The refusals of the nine /api/v2 rows of the INFRA-979 tree (OfINFRA979): the delivery reads,
// the delivery settings, and the Legion board and daemon. Their handlers read their own query and
// body, so the decoder and the gates read none of it for them (apiRoute.decoded), and each row
// declares every refusal its handler writes, which its route's policy holds the handler to
// (apiRoute.refusalPolicy). The codes are the ones /api/v1 answers the same rows with.
var (
	deliveryWindowInvalidRefusal        = apicode.Refusal{Condition: apicode.DeliveryWindowInvalid, Code: apicode.InvalidQuery}
	deliveryAtInvalidRefusal            = apicode.Refusal{Condition: apicode.DeliveryAtInvalid, Code: apicode.InvalidQuery}
	deliverySettingsInvalidRefusal      = apicode.Refusal{Condition: apicode.DeliverySettingsInvalid, Code: apicode.DeliverySettingsInput}
	deliveryRepositoryUnreadableRefusal = apicode.Refusal{Condition: apicode.DeliveryRepositoryUnreadable, Code: apicode.DeliverySettingsAccess}
	pathProjectMalformedRefusal         = apicode.Refusal{Condition: apicode.PathProjectMalformed, Code: apicode.InvalidProject}
	legionUnconfiguredRefusal           = apicode.Refusal{Condition: apicode.LegionUnconfigured, Code: apicode.LegionNotConfigured}
	legionStateURLInvalidRefusal        = apicode.Refusal{Condition: apicode.LegionStateURLInvalid, Code: apicode.LegionSettingInput}
	legionDaemonUnsetRefusal            = apicode.Refusal{Condition: apicode.LegionDaemonUnset, Code: apicode.NotFound}
	bearerNamesNoSessionRefusal         = apicode.Refusal{Condition: apicode.BearerNamesNoSession, Code: apicode.ActorKind}
)

// handlerJSONBodyRefusals are the refusals of a row whose handler reads its own JSON body
// (decodeJSON): a body under another Content-Type, one past the handler's bound, one that is no
// single JSON value, and one that holds U+0000.
var handlerJSONBodyRefusals = []apicode.Refusal{
	{Condition: apicode.JSONBodyNotJSON, Code: apicode.JSONContentType},
	{Condition: apicode.JSONBodyInvalid, Code: apicode.InvalidJSON},
	{Condition: apicode.JSONBodyTooLarge, Code: apicode.RequestTooLarge},
	{Condition: apicode.JSONBodyHoldsNUL, Code: apicode.NULCharacter},
}

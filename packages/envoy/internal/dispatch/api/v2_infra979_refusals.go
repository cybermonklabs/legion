package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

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

var handlerJSONBodyRefusals = []apicode.Refusal{
	{Condition: apicode.JSONBodyNotJSON, Code: apicode.JSONContentType},
	{Condition: apicode.JSONBodyInvalid, Code: apicode.InvalidJSON},
	{Condition: apicode.JSONBodyTooLarge, Code: apicode.RequestTooLarge},
	{Condition: apicode.JSONBodyHoldsNUL, Code: apicode.NULCharacter},
}

package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

var (
	deliverySettingsInvalidRefusal      = apicode.Refusal{Condition: apicode.DeliverySettingsInvalid, Code: apicode.DeliverySettingsInput}
	deliveryRepositoryUnreadableRefusal = apicode.Refusal{Condition: apicode.DeliveryRepositoryUnreadable, Code: apicode.DeliverySettingsAccess}
)

var handlerJSONBodyRefusals = []apicode.Refusal{
	{Condition: apicode.JSONBodyNotJSON, Code: apicode.JSONContentType},
	{Condition: apicode.JSONBodyInvalid, Code: apicode.InvalidJSON},
	{Condition: apicode.JSONBodyTooLarge, Code: apicode.RequestTooLarge},
	{Condition: apicode.JSONBodyHoldsNUL, Code: apicode.NULCharacter},
}

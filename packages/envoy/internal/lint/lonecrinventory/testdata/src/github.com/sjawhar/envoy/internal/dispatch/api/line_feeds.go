package api

import "github.com/sjawhar/envoy/internal/dispatch/model"

// The refusal helpers of the rows the routes here refuse; row 21's, loneCRResultScreenshotsRefusal,
// is not declared.

func loneCRActorIDRefusal(supplied *model.Actor) error { return nil }

func loneCRActSessionRefusal(field, value, provenSession string) error { return nil }

func loneCRFixCheckRefusal(fixCheck *string) error { return nil }

func loneCRSessionGroupNameRefusal(name string) error { return nil }

func loneCRSessionGroupSessionsRefusal(field string, values []string) error { return nil }

func loneCRDeployRefusal(url string, configFingerprint *string) error { return nil }

func loneCRDismissedRefusal(dismissed *[]string) error { return nil }

func loneCRPinnedItemsRefusal(pinnedItems *[]string) error { return nil }

func loneCRInterruptTurnIDRefusal(turnID string) error { return nil }

package main

var _ = declareSettingGroup(settingGroup{
	Order: 107,
	Settings: []setting{
		{Name: "DISPATCH_INVOCATIONS", Default: "`off`", Required: "no",
			Description: "Set to `on` only once every replica runs a build that handles invocations. The served `/api/v2/openapi` document declares `x-dispatch-invocations: true` while on, and false while unset or `off`. The static emitter always declares false. This setting changes advertising only: invocation handling is unchanged. Any value other than on, off or empty refuses startup."},
	},
})

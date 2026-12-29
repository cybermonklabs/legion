package api

type projectsTestOptions struct {
	admins                   []string
	accessAccounts           []ServiceSubject
	privacyStores            PrivacyStores
	privateSwitch            bool
	privateSwitches          PrivateSwitches
	rowRules                 RowRules
	projectRepositoryReaders []ServiceSubject
	sessionMoveConsumers     []ServiceSubject
	exclusionRosterReaders   map[string]string
}

func projectsTestInput(options projectsTestOptions) ProjectsDepsInput {
	return ProjectsDepsInput{
		Admins:                   options.admins,
		AccessAccounts:           options.accessAccounts,
		PrivacyStores:            options.privacyStores,
		PrivateSwitch:            options.privateSwitch,
		PrivateSwitches:          options.privateSwitches,
		RowRules:                 options.rowRules,
		ProjectRepositoryReaders: options.projectRepositoryReaders,
		SessionMoveConsumers:     options.sessionMoveConsumers,
		ExclusionRosterReaders:   options.exclusionRosterReaders,
	}
}

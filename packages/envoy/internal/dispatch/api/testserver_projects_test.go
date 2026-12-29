package api

type projectsTestOptions struct {
	admins                   []string
	accessAccounts           []ServiceSubject
	privacyStores            PrivacyStores
	projectRepositoryReaders []ServiceSubject
	sessionMoveConsumers     []ServiceSubject
	sessionMoveLegacy        SessionMoveLegacy
	exclusionRosterReaders   map[string]string
}

func projectsTestInput(options projectsTestOptions) ProjectsDepsInput {
	return ProjectsDepsInput{
		Admins:                   options.admins,
		AccessAccounts:           options.accessAccounts,
		PrivacyStores:            options.privacyStores,
		ProjectRepositoryReaders: options.projectRepositoryReaders,
		SessionMoveConsumers:     options.sessionMoveConsumers,
		SessionMoveLegacy:        options.sessionMoveLegacy,
		ExclusionRosterReaders:   options.exclusionRosterReaders,
	}
}

package contracts

const AgentTopicPrefix = "notifications.agent."

func AgentSubject(project, id string) string { return AgentTopicPrefix + project + "." + id }
func LegacyAgentSubject(id string) string    { return AgentTopicPrefix + id }

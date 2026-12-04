package tools

// catalog lists the tool groups every server registers, one per area.
var catalog = []func(*Server){
	registerOrganisations,
	registerApplications,
	registerAddons,
	registerDeployments,
	registerEnv,
	registerLogs,
	registerMetrics,
	registerRedeploy,
}

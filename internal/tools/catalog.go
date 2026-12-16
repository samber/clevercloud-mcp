package tools

// catalog lists the tool groups every server registers, one per area.
var catalog = []func(*Server){
	registerOrganisations,
	registerApplications,
	registerStatus,
	registerSettings,
	registerInstances,
	registerDomains,
	registerExposure,
	registerAddons,
	registerCatalogs,
	registerDeployments,
	registerDiffDeployments,
	registerEnv,
	registerCompareEnvironments,
	registerLogs,
	registerDeploymentLogs,
	registerSearchLogs,
	registerHealth,
	registerMetrics,
	registerRedeploy,
}

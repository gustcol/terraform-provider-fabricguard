package provider

// Documentation pages for the baseline.
const (
	docExport    = "https://learn.microsoft.com/en-us/fabric/admin/service-admin-portal-export-sharing"
	docDeveloper = "https://learn.microsoft.com/en-us/fabric/admin/service-admin-portal-developer"
	docAdminAPI  = "https://learn.microsoft.com/en-us/fabric/admin/service-admin-portal-admin-api-settings"
	docIndex     = "https://learn.microsoft.com/en-us/fabric/admin/tenant-settings-index"
)

type baselineSetting struct {
	name, reason, url string
}

// baseline lists settings worth a second look when they are on for the whole
// organization. It is this project's opinion. It is not a Microsoft or CIS
// benchmark. Names were read from the tenant settings API, links point to the
// Microsoft page that describes each setting.
var baseline = []baselineSetting{
	{
		"PublishToWeb",
		"Reports published this way can be viewed by anyone, without signing in.",
		docExport + "#publish-to-web",
	},
	{
		"ShareLinkToEntireOrg",
		"A sharing link can open content to everyone in the organization.",
		docExport + "#allow-shareable-links-to-grant-access-to-everyone-in-your-organization",
	},
	{
		"ExternalSharingV2",
		"Any user can start inviting people from outside the organization through item sharing.",
		docExport + "#users-can-invite-guest-users-to-collaborate-through-item-sharing-and-permissions",
	},
	{
		"ElevatedGuestsTenant",
		"Guest users can browse the organization's Fabric content and ask for access.",
		docExport + "#guest-users-can-browse-and-access-fabric-content",
	},
	{
		"AllowExternalDataSharingSwitch",
		"Users can share OneLake data with other tenants, where your governance controls do not apply.",
		docExport + "#external-data-sharing",
	},
	{
		"EmailSubscriptionsToExternalUsers",
		"Users can have report content mailed to people outside the directory.",
		docExport + "#users-can-send-email-subscriptions-to-external-users",
	},
	{
		"ServicePrincipalAccessPermissionAPIs",
		"Every service principal in the tenant can call Fabric APIs within the roles it holds. Microsoft enables this by default for new customers.",
		docDeveloper + "#service-principals-can-call-fabric-public-apis",
	},
	{
		"ServicePrincipalAccessGlobalAPIs",
		"Every service principal in the tenant can create workspaces, connections and deployment pipelines.",
		docDeveloper + "#service-principals-can-create-workspaces-connections-and-deployment-pipelines",
	},
	{
		"AllowServicePrincipalsUseReadAdminAPIs",
		"Every service principal in the tenant can read everything the admin APIs return, including user names and emails.",
		docAdminAPI + "#service-principals-can-access-read-only-admin-apis",
	},
	{
		"AllowServicePrincipalsUseWriteAdminAPIs",
		"Every service principal in the tenant can use the admin APIs that change things.",
		docAdminAPI + "#service-principals-can-access-admin-apis-used-for-updates",
	},
	{
		"EnableAnonymousDataAccessForFabricApps",
		"Users can let people who are not signed in read data through Fabric Apps.",
		docIndex + "#microsoft-fabric",
	},
}

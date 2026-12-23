data "fabricguard_tenant_posture" "this" {
  # Add settings that matter to you, by their API name.
  additional_settings = ["AllowSendAOAIDataToOtherRegions"]

  # Leave out risks you have accepted, and say why next to the name.
  ignored_settings = [
    "ServicePrincipalAccessPermissionAPIs", # our pipelines need it
  ]
}

check "tenant_settings" {
  assert {
    condition = length(data.fabricguard_tenant_posture.this.findings) == 0
    error_message = join("\n", [
      for f in data.fabricguard_tenant_posture.this.findings :
      "${f.title} is on for the whole organization. ${f.reason} ${f.documentation_url}"
    ])
  }
}

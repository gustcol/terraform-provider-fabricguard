variable "admin_group_id" {
  type        = string
  description = "Object ID of the group that administers the workspace."
}

variable "engineer_group_id" {
  type        = string
  description = "Object ID of the data engineering group."
}

variable "pipeline_object_id" {
  type        = string
  description = "Object ID of the service principal that runs Terraform (not its client ID)."
}

resource "fabric_workspace" "sales" {
  display_name = "sales-prod"
}

# This is the whole list. Anything else found in the workspace is removed.
resource "fabricguard_workspace_access" "sales" {
  workspace_id = fabric_workspace.sales.id
  only_groups  = true

  access = [
    {
      principal_id   = var.admin_group_id
      principal_type = "Group"
      role           = "Admin"
    },
    {
      # Keep the identity that runs Terraform on the list. It created the
      # workspace, so it is already an Admin.
      principal_id   = var.pipeline_object_id
      principal_type = "ServicePrincipal"
      role           = "Admin"
    },
    {
      principal_id   = var.engineer_group_id
      principal_type = "Group"
      role           = "Contributor"
    },
  ]
}

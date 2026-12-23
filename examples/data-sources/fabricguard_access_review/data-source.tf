data "fabricguard_access_review" "prod" {
  name_regex = "-prod$"
  max_admins = 3
}

# A check block warns on every plan and apply without stopping them.
check "prod_access" {
  assert {
    condition = length(data.fabricguard_access_review.prod.findings) == 0
    error_message = join("\n", concat(
      ["Production workspaces need attention:"],
      data.fabricguard_access_review.prod.findings[*].message,
    ))
  }
}

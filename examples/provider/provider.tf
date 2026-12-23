terraform {
  required_providers {
    fabric = {
      source  = "microsoft/fabric"
      version = "~> 1.16"
    }
    fabricguard = {
      source  = "gustcol/fabricguard"
      version = "~> 0.1"
    }
  }
}

# Both providers read the same environment variables, for example
# FABRIC_TENANT_ID and FABRIC_USE_CLI.
provider "fabric" {}

provider "fabricguard" {}

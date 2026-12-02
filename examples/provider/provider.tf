terraform {
  required_providers {
    nebius-services = {
      source = "omnistrate-oss/nebius-services"
    }
  }
}

# The provider reads the API key from the NEBIUS_SERVICES_API_KEY environment variable.
provider "nebius-services" {
  environment = "Prod"
  region      = "eu-north1"
}

resource "nebius_services_cassandra_cluster" "example" {
  # The resource type starts with nebius_, so Terraform needs the provider set explicitly.
  provider = nebius-services

  region            = "eu-north1"
  deployment_mode   = "ha"
  cassandra_version = "5.0.9"
  instance_preset   = "4vcpu-16gb"
  storage_size      = 186
  sync_commit_log   = true

  network_access = "private"
}

output "cassandra_contact_point" {
  value = nebius_services_cassandra_cluster.example.contact_point
}

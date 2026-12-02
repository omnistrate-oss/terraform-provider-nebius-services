resource "nebius_services_clickhouse_cluster" "example" {
  # The resource type starts with nebius_, so Terraform needs the provider set explicitly.
  provider = nebius-services

  region             = "eu-north1"
  deployment_mode    = "ha"
  clickhouse_version = "26.8.51.4"
  instance_preset    = "8vcpu-32gb"
  storage_size       = 200
  insert_quorum      = 2

  network_access = "private"
}

output "clickhouse_https" {
  value = nebius_services_clickhouse_cluster.example.https_endpoint
}

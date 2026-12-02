resource "nebius_services_kafka_cluster" "example" {
  # The resource type starts with nebius_, so Terraform needs the provider set explicitly.
  provider = nebius-services

  region          = "eu-north1"
  deployment_mode = "ha"
  kafka_version   = "4.3.2"
  instance_preset = "4vcpu-16gb"
  storage_size    = 186
  retention_hours = 72

  network_access        = "public"
  allowed_source_ranges = ["203.0.113.0/24"]
}

output "kafka_bootstrap_servers" {
  value = nebius_services_kafka_cluster.example.bootstrap_servers
}

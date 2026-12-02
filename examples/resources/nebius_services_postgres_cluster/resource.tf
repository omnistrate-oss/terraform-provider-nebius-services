resource "nebius_services_postgres_cluster" "example" {
  # The resource type starts with nebius_, so Terraform needs the provider set explicitly.
  provider = nebius-services

  region                 = "eu-north1"
  deployment_mode        = "ha-standby"
  synchronous_durability = "required"
  postgres_version       = "18"
  instance_preset        = "4vcpu-16gb"
  storage_size           = 50
  extensions             = ["pg_trgm", "vector"]

  network_access        = "public"
  allowed_source_ranges = ["203.0.113.0/24"]

  timeouts {
    create = "60m"
  }
}

output "postgres_writer" {
  value = "${nebius_services_postgres_cluster.example.writer_endpoint}:${nebius_services_postgres_cluster.example.writer_port}"
}

output "postgres_password" {
  value     = nebius_services_postgres_cluster.example.password
  sensitive = true
}

resource "nebius_services_mysql_cluster" "example" {
  # The resource type starts with nebius_, so Terraform needs the provider set explicitly.
  provider = nebius-services

  region          = "eu-north1"
  deployment_mode = "single"
  mysql_version   = "8.4"
  instance_preset = "2vcpu-8gb"
  storage_size    = 20
  app_database    = "shop"

  server_settings = {
    max_connections       = "500"
    slow_query_log        = "ON"
    long_query_time       = "2"
    transaction_isolation = "READ-COMMITTED"
  }

  network_access = "private"
}

output "mysql_writer" {
  value = nebius_services_mysql_cluster.example.writer_endpoint
}

# Terraform Provider for the Nebius services

The `nebius-services` provider manages the managed databases of the Nebius services as code:
PostgreSQL, MySQL, Kafka, ClickHouse and Cassandra clusters. It calls the Omnistrate customer
API, which is the API that the customer portal uses.

The provider is published in the Terraform Registry as `omnistrate-oss/nebius-services`.

## Resources

| Resource | Service plan |
| --- | --- |
| `nebius_services_postgres_cluster` | Postgres Hosted |
| `nebius_services_mysql_cluster` | MySQL Hosted |
| `nebius_services_kafka_cluster` | Kafka Hosted |
| `nebius_services_clickhouse_cluster` | ClickHouse Hosted |
| `nebius_services_cassandra_cluster` | Cassandra Hosted |

The documentation of each resource is under [docs/](docs/), and an example of each resource is
under [examples/](examples/).

## Usage

```terraform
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

resource "nebius_services_postgres_cluster" "app" {
  provider = nebius-services

  deployment_mode = "ha-standby"
  instance_preset = "4vcpu-16gb"
  storage_size    = 50
  extensions      = ["pg_trgm"]
}
```

Every cluster resource sizes its VMs with `instance_preset`, which is a Nebius `cpu-d3` preset:
`2vcpu-8gb` (the default), `4vcpu-16gb`, `8vcpu-32gb` or `16vcpu-64gb`. A change is applied in
place and moves the pods to new VMs one at a time. `storage_size` sets the volume of each
member or node in GiB. The number of members or nodes follows from `deployment_mode`.

Terraform infers the provider of a resource from the part of the resource type before the
first underscore, which is `nebius` for these resources. Every resource therefore sets
`provider = nebius-services`. The [provider documentation](docs/index.md) shows the
alternative for modules that do not use the Nebius provider.

The provider block takes these arguments:

| Argument | Environment variable | Description |
| --- | --- | --- |
| `api_key` | `NEBIUS_SERVICES_API_KEY` | Omnistrate API key of the customer organization. It is sensitive and never stored in the state. |
| `environment` | `NEBIUS_SERVICES_ENVIRONMENT` | Omnistrate environment type of the plans, `Prod` or `Dev`. The default is `Prod`. |
| `region` | `NEBIUS_SERVICES_REGION` | Default Nebius region of the resources. |
| `endpoint` | `NEBIUS_SERVICES_ENDPOINT` | Base URL of the Omnistrate API. The default is `https://api.omnistrate.cloud`. |

## Behaviour

- The provider finds each service plan by name, uses the organization's active subscription
  to it, and subscribes when there is none.
- Create, read, update and delete map to the instance create, describe, modify and delete
  calls. Create and update wait until the instance is `RUNNING`, and delete waits until the
  instance is gone. The `timeouts` block sets the limits.
- Only modifiable parameters are updated in place. The Omnistrate API accepts changes to
  parameters that a plan marks as not modifiable, so the provider enforces the rules itself:
  - A change to `network_access`, `region` or a create-only `deployment_mode` creates a new
    cluster. For Postgres and MySQL, a change between `single` and `ha-standby` is applied in
    place, and a change to or from `ha-readable` creates a new cluster.
  - A change to a password, a user name or a database name is rejected at plan time,
    because a new cluster would not keep the data.
  - A version downgrade and a smaller `storage_size` are rejected at plan time.
- Endpoints and status are computed attributes. Outputs that the instance has not resolved
  yet, whose values start with `$`, are null.
- Credentials are sensitive attributes. When a password is not set, the provider generates
  one.
- `terraform import <address> <instance ID>` imports a cluster. The API does not return the
  MySQL passwords or the admin passwords of Kafka, ClickHouse and Cassandra, so they stay
  null after an import until the configuration sets them.

## Kafka topics and users

The provider does not include `nebius_services_kafka_topic` or `nebius_services_kafka_user`.

The Kafka Hosted plan offers topic and user management through custom workflows. The customer
API starts a custom workflow and returns its execution ID, but it does not return the
workflow's status or output. A Terraform resource built on the workflows could therefore not
confirm that a topic or user was created, could not detect drift and could not be imported.
Running `listTopics` on every refresh would also start a Kubernetes job per resource.

Until the customer API returns workflow results, customers manage these objects as follows:

- Topics: use a Kafka provider, such as
  [`Mongey/kafka`](https://registry.terraform.io/providers/Mongey/kafka/latest), against the
  cluster's `bootstrap_servers` with the `admin` SCRAM-SHA-512 credentials and the
  `cluster_ca_cert` that `nebius_services_kafka_cluster` exports. The cluster must be
  reachable from where Terraform runs, which means `network_access = "public"` with the
  runner's address in `allowed_source_ranges`, or a runner inside the deployment cell. The
  plan's Topic Operator leaves topics that it does not manage alone.
- Users: use the plan's Create user and Delete user workflows in the customer portal or the
  customer API. The plan's Strimzi User Operator owns the SCRAM users and their ACLs, so
  users should not be created behind its back.

## Development

See [DEVELOPMENT.md](DEVELOPMENT.md).

## License

[Mozilla Public License 2.0](LICENSE)

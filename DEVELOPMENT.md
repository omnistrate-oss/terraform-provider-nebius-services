# Development

## Requirements

- Go, at the version in `go.mod`.
- Terraform 1.13 or later. The unit tests and the documentation generator run the Terraform CLI.
- `jq`, for the documentation generator.
- `golangci-lint` v2, for `make lint`.

## Layout

| Path | Contents |
| --- | --- |
| `main.go` | Provider server entry point. |
| `internal/client` | Client of the Omnistrate customer API, built on `github.com/omnistrate-oss/omnistrate-sdk-go`: sign-in with an API key, plan lookup, subscriptions, instance create, describe, modify and delete, waits, custom workflows and snapshots. |
| `internal/provider/resource.go` | Resource implementation that every cluster resource shares. |
| `internal/provider/fields.go`, `modifiers.go` | Mapping from Terraform attributes to plan parameters, and the plan-time rules. |
| `internal/provider/postgres.go`, `mysql.go`, `kafka.go`, `clickhouse.go`, `cassandra.go` | One definition per service plan. |
| `internal/provider/fakeapi_test.go`, `provider_test.go` | Unit tests against an in-memory fake of the customer API. |
| `internal/provider/acc_test.go` | Acceptance tests against the real API. |
| `examples/`, `templates/` | Inputs of the documentation. |
| `docs/` | Generated documentation. Do not edit it by hand. |

## Adding a parameter or a resource

Each resource is a `serviceSpec`. A plain plan parameter is a `paramField` with its Terraform
attribute name, the plan's parameter key, its type, default, allowed values and mode:

- `modeModifiable` parameters are updated in place.
- `modeReplace` parameters are create-only, and a change creates a new cluster.
- `modeFixed` parameters are create-only, and a change is rejected at plan time.

`UpgradeOnly` rejects a version downgrade and `GrowOnly` rejects a smaller value. Read the keys,
options, defaults and modifiability from the plan's `spec.yaml`. Attributes that need code,
such as the Postgres `extensions` set or the endpoints, go in `Attributes`, `BuildParams` and
`Flatten`.

## Build and install locally

```shell
make build
go build -o ~/.terraform.d/dev/terraform-provider-nebius-services .
```

Point Terraform at the local build with a CLI configuration file:

```hcl
provider_installation {
  dev_overrides {
    "omnistrate-oss/nebius-services" = "/Users/you/.terraform.d/dev"
  }
  direct {}
}
```

```shell
export TF_CLI_CONFIG_FILE=/path/to/dev.tfrc
```

## Unit tests

```shell
make test
```

The unit tests run the provider through Terraform against an in-memory fake of the customer
API. They cover the full lifecycle, the parameters that each request sends, the replacement
and rejection rules, validation and import. They create nothing.

## Acceptance tests

The acceptance tests create real clusters in the Prod environment by default. Each test creates a
`single`, private cluster, changes a modifiable parameter, checks an endpoint, imports the
cluster and deletes it. Terraform deletes the cluster at the end of a test, also when a step
fails.

```shell
export NEBIUS_SERVICES_API_KEY=...        # API key of the test organization
export NEBIUS_SERVICES_ENVIRONMENT=Prod   # Prod is the default. Dev tests the Dev plan versions.
make testacc TESTARGS='-run TestAccPostgres'
```

| Variable | Default | Use |
| --- | --- | --- |
| `NEBIUS_SERVICES_ACC_REGION_SQL` | `us-north1` | Region of the Postgres, MySQL and ClickHouse tests. |
| `NEBIUS_SERVICES_ACC_REGION_STREAMING` | `eu-west2` | Region of the Kafka and Cassandra tests. |
| `NEBIUS_SERVICES_ACC_TLS` | unset | With `1`, the endpoint check also completes a TLS handshake. Private endpoints are reachable only from inside the deployment cell, so set it only there. |

Run one test at a time. Each test takes about 10 to 30 minutes. The `Acceptance tests`
workflow runs them on manual dispatch with the `NEBIUS_SERVICES_API_KEY` repository secret.

## Documentation

```shell
make generate
```

`make generate` formats the examples and runs `tfplugindocs` through
`tools/generate-docs.sh`, which exports the provider schema first. The `Tests` workflow fails
when `docs/` differs from the generated output.

## Releases

1. Update `CHANGELOG.md`.
2. Tag the commit with a version, such as `v0.2.0`, and push the tag.
3. The `Release` workflow runs goreleaser. It builds a zip archive per operating system and
   architecture, writes `SHA256SUMS`, signs it with the GPG key in the `GPG_PRIVATE_KEY` and
   `PASSPHRASE` secrets, and publishes a GitHub release with the registry manifest.
4. The Terraform Registry picks up the new release through its webhook.

The registry verifies `SHA256SUMS.sig` with the public key that is registered for the
`omnistrate-oss` namespace.

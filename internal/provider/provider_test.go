// Copyright (c) Omnistrate, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
)

// unitFactories returns provider factories whose provider polls quickly, for tests
// against the fake API.
func unitFactories() map[string]func() (tfprotov6.ProviderServer, error) {
	return map[string]func() (tfprotov6.ProviderServer, error){
		"nebius-services": providerserver.NewProtocol6WithError(&nebiusServicesProvider{
			version:      "test",
			pollInterval: 5 * time.Millisecond,
		}),
	}
}

func unitProviderBlock(f *fakeAPI) string {
	return fmt.Sprintf(`
provider "nebius-services" {
  api_key     = %q
  environment = "Dev"
  region      = "eu-north1"
  endpoint    = %q
}
`, fakeAPIKey, f.srv.URL)
}

func checkLive(f *fakeAPI, name string, want bool) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[name]
		if !ok {
			if want {
				return fmt.Errorf("%s is not in the state", name)
			}
			return nil
		}
		if got := f.live(rs.Primary.ID); got != want {
			return fmt.Errorf("instance %s live = %t, want %t", rs.Primary.ID, got, want)
		}
		return nil
	}
}

func checkDestroyed(f *fakeAPI) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		for _, rs := range s.RootModule().Resources {
			if f.live(rs.Primary.ID) {
				return fmt.Errorf("instance %s still exists", rs.Primary.ID)
			}
		}
		return nil
	}
}

func checkUpdate(f *fakeAPI, want map[string]any) resource.TestCheckFunc {
	return func(*terraform.State) error {
		got := f.lastUpdate()
		if len(got) != len(want) {
			return fmt.Errorf("update sent %v, want %v", got, want)
		}
		for k, v := range want {
			if fmt.Sprint(got[k]) != fmt.Sprint(v) {
				return fmt.Errorf("update sent %s = %v, want %v (all: %v)", k, got[k], v, got)
			}
		}
		return nil
	}
}

func TestUnitPostgresLifecycle(t *testing.T) {
	f := newFakeAPI(t)
	cfg := func(storage int, exts, user string) string {
		return unitProviderBlock(f) + fmt.Sprintf(`
resource "nebius_services_postgres_cluster" "test" {
  provider     = nebius-services
  storage_size = %d
  extensions   = [%s]
  username     = %q
}
`, storage, exts, user)
	}
	name := "nebius_services_postgres_cluster.test"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: unitFactories(),
		CheckDestroy:             checkDestroyed(f),
		Steps: []resource.TestStep{
			{
				Config: cfg(10, `"pg_trgm"`, "app"),
				Check: resource.ComposeAggregateTestCheckFunc(
					checkLive(f, name, true),
					resource.TestCheckResourceAttr(name, "status", "RUNNING"),
					resource.TestCheckResourceAttr(name, "region", "eu-north1"),
					resource.TestCheckResourceAttr(name, "deployment_mode", "single"),
					resource.TestCheckResourceAttr(name, "postgres_version", "18"),
					resource.TestCheckResourceAttr(name, "instance_preset", "2vcpu-8gb"),
					resource.TestCheckResourceAttr(name, "network_access", "private"),
					resource.TestCheckResourceAttr(name, "extensions.#", "1"),
					resource.TestCheckTypeSetElemAttr(name, "extensions.*", "pg_trgm"),
					resource.TestMatchResourceAttr(name, "password", regexp.MustCompile(`^[A-Za-z0-9]{24}$`)),
					resource.TestCheckResourceAttr(name, "database_name", "app"),
					resource.TestMatchResourceAttr(name, "writer_endpoint", regexp.MustCompile(`^r-pg\.instance-`)),
					resource.TestCheckResourceAttr(name, "writer_port", "5432"),
					resource.TestMatchResourceAttr(name, "reader_endpoint", regexp.MustCompile(`^reader-`)),
					resource.TestMatchResourceAttr(name, "pooled_writer_endpoint", regexp.MustCompile(`^pooler-r-pg`)),
					resource.TestMatchResourceAttr(name, "pooled_reader_endpoint", regexp.MustCompile(`^pooler-reader-`)),
					resource.TestCheckResourceAttrSet(name, "subscription_id"),
					func(*terraform.State) error {
						c := f.lastCreate()
						if c["postgresImage"] != "ghcr.io/cloudnative-pg/postgresql:18-standard-trixie" ||
							c["karpenterNodePool"] != "nebius-cpu-d3-2vcpu-8gb" || c["extPgTrgm"] != "present" ||
							c["extVector"] != "absent" || c["storageGiB"] != float64(10) || c["networkAccess"] != "private" {
							return fmt.Errorf("unexpected create parameters %v", c)
						}
						return nil
					},
				),
			},
			{
				Config: cfg(20, `"pg_trgm", "vector"`, "app"),
				Check: resource.ComposeAggregateTestCheckFunc(
					checkUpdate(f, map[string]any{"storageGiB": 20, "extVector": "present"}),
					resource.TestCheckResourceAttr(name, "storage_size", "20"),
					resource.TestCheckResourceAttr(name, "extensions.#", "2"),
				),
			},
			{
				Config:      cfg(15, `"pg_trgm", "vector"`, "app"),
				ExpectError: regexp.MustCompile(`cannot shrink from 20 to 15`),
			},
			{
				Config:      cfg(20, `"pg_trgm", "vector"`, "other"),
				ExpectError: regexp.MustCompile(`username is set when the cluster is created and cannot be changed`),
			},
			{
				Config:            cfg(20, `"pg_trgm", "vector"`, "app"),
				ResourceName:      name,
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{
					"timeouts",
				},
			},
		},
	})
}

func TestUnitPostgresReplaceRules(t *testing.T) {
	f := newFakeAPI(t)
	cfg := func(mode, version, network string) string {
		return unitProviderBlock(f) + fmt.Sprintf(`
resource "nebius_services_postgres_cluster" "test" {
  provider         = nebius-services
  deployment_mode  = %q
  postgres_version = %q
  network_access   = %q
}
`, mode, version, network)
	}
	name := "nebius_services_postgres_cluster.test"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: unitFactories(),
		CheckDestroy:             checkDestroyed(f),
		Steps: []resource.TestStep{
			{Config: cfg("single", "17", "private")},
			{
				Config: cfg("ha-standby", "18", "private"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(name, plancheck.ResourceActionUpdate),
				}},
				Check: checkUpdate(f, map[string]any{
					"deploymentMode": "ha-standby",
					"postgresImage":  "ghcr.io/cloudnative-pg/postgresql:18-standard-trixie",
				}),
			},
			{
				Config:      cfg("ha-standby", "16", "private"),
				ExpectError: regexp.MustCompile(`cannot be downgraded from 18 to 16`),
			},
			{
				Config: cfg("ha-readable", "18", "private"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(name, plancheck.ResourceActionReplace),
				}},
			},
			{
				Config: cfg("ha-readable", "18", "public"),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(name, plancheck.ResourceActionReplace),
				}},
			},
		},
	})
}

func TestUnitMySQLServerSettings(t *testing.T) {
	f := newFakeAPI(t)
	cfg := func(settings string) string {
		return unitProviderBlock(f) + fmt.Sprintf(`
resource "nebius_services_mysql_cluster" "test" {
  provider        = nebius-services
  region          = "us-central1"
  server_settings = %s
  allowed_source_ranges = ["203.0.113.0/24"]
}
`, settings)
	}
	name := "nebius_services_mysql_cluster.test"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: unitFactories(),
		CheckDestroy:             checkDestroyed(f),
		Steps: []resource.TestStep{
			{
				Config:      cfg(`{ max_connections = "1" }`),
				ExpectError: regexp.MustCompile(`max_connections must be between 10 and 5000`),
			},
			{
				Config:      cfg(`{ innodb_buffer_pool_size = "1" }`),
				ExpectError: regexp.MustCompile(`is not a server setting of the plan`),
			},
			{
				Config: cfg(`{ max_connections = "500", slow_query_log = "ON" }`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "region", "us-central1"),
					resource.TestCheckResourceAttr(name, "server_settings.max_connections", "500"),
					resource.TestCheckResourceAttr(name, "mysql_version", "8.4"),
					resource.TestCheckResourceAttr(name, "allowed_source_ranges.#", "1"),
					resource.TestMatchResourceAttr(name, "root_password", regexp.MustCompile(`^[A-Za-z0-9]{24}$`)),
					resource.TestMatchResourceAttr(name, "app_password", regexp.MustCompile(`^[A-Za-z0-9]{24}$`)),
					resource.TestMatchResourceAttr(name, "writer_endpoint", regexp.MustCompile(`^r-my\.`)),
					func(*terraform.State) error {
						c := f.lastCreate()
						if c["maxConnections"] != float64(500) || c["slowQueryLog"] != "ON" || c["waitTimeout"] != float64(28800) ||
							c["allowedSourceRanges"] != "203.0.113.0/24" || c["deploymentMode"] != "single" {
							return fmt.Errorf("unexpected create parameters %v", c)
						}
						return nil
					},
				),
			},
			{
				Config: cfg(`{ max_connections = "800" }`),
				Check: resource.ComposeAggregateTestCheckFunc(
					checkUpdate(f, map[string]any{"maxConnections": 800, "slowQueryLog": "OFF"}),
					resource.TestCheckNoResourceAttr(name, "server_settings.slow_query_log"),
				),
			},
			{
				Config:            cfg(`{ max_connections = "800" }`),
				ResourceName:      name,
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{
					"timeouts", "root_password", "app_password", "server_settings",
				},
			},
		},
	})
}

func TestUnitKafka(t *testing.T) {
	f := newFakeAPI(t)
	cfg := func(mode, version string, storage, retention int) string {
		return unitProviderBlock(f) + fmt.Sprintf(`
resource "nebius_services_kafka_cluster" "test" {
  provider        = nebius-services
  deployment_mode = %q
  kafka_version   = %q
  storage_size    = %d
  retention_hours = %d
}
`, mode, version, storage, retention)
	}
	name := "nebius_services_kafka_cluster.test"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: unitFactories(),
		CheckDestroy:             checkDestroyed(f),
		Steps: []resource.TestStep{
			{
				Config:      cfg("single", "4.3.2", 100, 168),
				ExpectError: regexp.MustCompile(`storage_size value must be one of`),
			},
			{
				Config: cfg("ha", "4.2.2", 93, 168),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "bootstrap_port", "9094"),
					resource.TestMatchResourceAttr(name, "bootstrap_servers", regexp.MustCompile(`^r-kf\..*:9094$`)),
					resource.TestCheckResourceAttr(name, "broker_endpoints.#", "3"),
					resource.TestMatchResourceAttr(name, "broker_endpoints.2", regexp.MustCompile(`^b2-r-kf\..*:9094$`)),
					resource.TestCheckResourceAttr(name, "admin_username", "admin"),
					// The fake API leaves clusterId unresolved, so the attribute is null.
					resource.TestCheckNoResourceAttr(name, "cluster_id"),
					resource.TestMatchResourceAttr(name, "cluster_ca_cert", regexp.MustCompile(`BEGIN CERTIFICATE`)),
					resource.TestMatchResourceAttr(name, "admin_password", regexp.MustCompile(`^[A-Za-z0-9]{24}$`)),
					resource.TestCheckResourceAttr(name, "flush_every_message", "false"),
					func(*terraform.State) error {
						c := f.lastCreate()
						if c["storageGiB"] != "93" || c["flushEveryMessage"] != "false" || c["retentionHours"] != float64(168) ||
							c["localRetentionMs"] != "3600000" || c["minInsyncReplicas"] != "2" {
							return fmt.Errorf("unexpected create parameters %v", c)
						}
						return nil
					},
				),
			},
			{
				Config: cfg("ha", "4.3.2", 186, 72),
				Check: checkUpdate(f, map[string]any{
					"kafkaVersion": "4.3.2", "storageGiB": "186", "retentionHours": 72,
				}),
			},
			{
				Config:      cfg("ha", "4.2.2", 186, 72),
				ExpectError: regexp.MustCompile(`cannot be downgraded from 4.3.2 to 4.2.2`),
			},
			{
				Config: cfg("single", "4.3.2", 186, 72),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(name, plancheck.ResourceActionReplace),
				}},
				Check: resource.TestCheckResourceAttr(name, "broker_endpoints.#", "1"),
			},
			{
				Config:                  cfg("single", "4.3.2", 186, 72),
				ResourceName:            name,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"timeouts", "admin_password"},
			},
		},
	})
}

func TestUnitClickHouseAndCassandra(t *testing.T) {
	f := newFakeAPI(t)
	cfg := unitProviderBlock(f) + `
resource "nebius_services_clickhouse_cluster" "test" {
  provider       = nebius-services
  admin_password = "a-long-password-1"
}

resource "nebius_services_cassandra_cluster" "test" {
  provider        = nebius-services
  deployment_mode = "ha"
}
`
	ch := "nebius_services_clickhouse_cluster.test"
	cs := "nebius_services_cassandra_cluster.test"
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: unitFactories(),
		CheckDestroy:             checkDestroyed(f),
		Steps: []resource.TestStep{
			{
				Config: cfg,
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(ch, "admin_password", "a-long-password-1"),
					resource.TestCheckResourceAttr(ch, "https_port", "8443"),
					resource.TestCheckResourceAttr(ch, "native_port", "9440"),
					resource.TestMatchResourceAttr(ch, "https_endpoint", regexp.MustCompile(`^https://r-ch\..*:8443$`)),
					resource.TestMatchResourceAttr(ch, "native_endpoint", regexp.MustCompile(`^r-ch\..*:9440$`)),
					resource.TestCheckResourceAttr(ch, "clickhouse_version", "26.8.51.4"),
					resource.TestCheckResourceAttr(ch, "storage_size", "20"),
					resource.TestCheckResourceAttr(cs, "node_endpoints.#", "3"),
					resource.TestMatchResourceAttr(cs, "node_endpoints.1", regexp.MustCompile(`^n1-r-cs\..*:9042$`)),
					resource.TestCheckResourceAttr(cs, "local_datacenter", "dc1"),
					resource.TestCheckResourceAttr(cs, "cql_port", "9042"),
					resource.TestCheckResourceAttr(cs, "sync_commit_log", "false"),
				),
			},
			{
				Config:            cfg,
				ResourceName:      cs,
				ImportState:       true,
				ImportStateVerify: true,
				ImportStateVerifyIgnore: []string{
					"timeouts", "admin_password",
				},
			},
		},
	})
}

func TestUnitProviderConfiguration(t *testing.T) {
	t.Setenv(envAPIKey, "")
	f := newFakeAPI(t)
	resource.UnitTest(t, resource.TestCase{
		ProtoV6ProviderFactories: unitFactories(),
		Steps: []resource.TestStep{
			{
				Config: `
provider "nebius-services" {
  environment = "Dev"
}
resource "nebius_services_kafka_cluster" "test" {
  provider = nebius-services
  region   = "eu-north1"
}
`,
				ExpectError: regexp.MustCompile(`Missing API key`),
			},
			{
				Config: fmt.Sprintf(`
provider "nebius-services" {
  api_key     = %q
  environment = "Staging"
  endpoint    = %q
}
resource "nebius_services_kafka_cluster" "test" {
  provider = nebius-services
  region   = "eu-north1"
}
`, fakeAPIKey, f.srv.URL),
				ExpectError: regexp.MustCompile(`value must be one of`),
			},
			{
				Config: fmt.Sprintf(`
provider "nebius-services" {
  api_key     = %q
  environment = "Dev"
  endpoint    = %q
}
resource "nebius_services_kafka_cluster" "test" {
  provider = nebius-services
}
`, fakeAPIKey, f.srv.URL),
				ExpectError: regexp.MustCompile(`Missing region`),
			},
			{
				Config: fmt.Sprintf(`
provider "nebius-services" {
  api_key     = %q
  environment = "Dev"
  endpoint    = %q
}
resource "nebius_services_kafka_cluster" "test" {
  provider = nebius-services
  region   = "mars-central1"
}
`, fakeAPIKey, f.srv.URL),
				ExpectError: regexp.MustCompile(`not available in mars-central1`),
			},
			{
				Config: fmt.Sprintf(`
provider "nebius-services" {
  api_key     = "wrong-key"
  environment = "Dev"
  endpoint    = %q
}
resource "nebius_services_kafka_cluster" "test" {
  provider = nebius-services
  region   = "eu-north1"
}
`, f.srv.URL),
				ExpectError: regexp.MustCompile(`signing in with the API key`),
			},
		},
	})
}

// Copyright (c) Omnistrate, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/omnistrate-oss/terraform-provider-nebius-services/internal/client"
)

// The acceptance tests create real clusters. They run when TF_ACC is set, and they need
// NEBIUS_SERVICES_API_KEY. NEBIUS_SERVICES_ENVIRONMENT defaults to Dev for them.
//
// NEBIUS_SERVICES_ACC_REGION_SQL sets the region of the Postgres, MySQL and ClickHouse
// tests (default us-north1), and NEBIUS_SERVICES_ACC_REGION_STREAMING the region of
// the Kafka and Cassandra tests (default eu-west2).
//
// The tests create private clusters, whose endpoints are reachable only from inside the
// deployment cell. The endpoint check resolves each endpoint and requires private
// addresses. With NEBIUS_SERVICES_ACC_TLS=1, for example on a runner inside the cell,
// it also completes a TLS handshake with the endpoint.

func accFactories() map[string]func() (tfprotov6.ProviderServer, error) {
	return map[string]func() (tfprotov6.ProviderServer, error){
		"nebius-services": providerserver.NewProtocol6WithError(New("acc")()),
	}
}

func accPreCheck(t *testing.T) {
	t.Helper()
	if os.Getenv(envAPIKey) == "" {
		t.Fatalf("%s must be set for acceptance tests", envAPIKey)
	}
	if os.Getenv(envEnvironment) == "" {
		t.Setenv(envEnvironment, "Dev")
	}
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func sqlRegion() string       { return envOr("NEBIUS_SERVICES_ACC_REGION_SQL", "us-north1") }
func streamingRegion() string { return envOr("NEBIUS_SERVICES_ACC_REGION_STREAMING", "eu-west2") }

// accClient returns an API client for the destroy checks.
func accClient() (*client.Client, error) {
	return client.New(client.Config{
		APIKey:      os.Getenv(envAPIKey),
		Environment: envOr(envEnvironment, "Dev"),
		Endpoint:    os.Getenv(envEndpoint),
	})
}

// accCheckDestroyed verifies that the instances of the state are gone.
func accCheckDestroyed(planName string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		c, err := accClient()
		if err != nil {
			return err
		}
		ctx := context.Background()
		off, err := c.FindOffering(ctx, planName)
		if err != nil {
			return err
		}
		for _, rs := range s.RootModule().Resources {
			inst, err := c.DescribeInstance(ctx, off, rs.Primary.Attributes["subscription_id"], rs.Primary.ID)
			if client.IsNotFound(err) {
				continue
			}
			if err != nil {
				return err
			}
			if !strings.EqualFold(inst.Status, "DELETED") {
				return fmt.Errorf("instance %s still exists with status %s", rs.Primary.ID, inst.Status)
			}
		}
		return nil
	}
}

// tlsMode says how the endpoint check opens TLS.
type tlsMode int

const (
	tlsDirect tlsMode = iota
	// tlsPostgres sends the PostgreSQL SSLRequest before the handshake.
	tlsPostgres
	// tlsNone only opens a TCP connection, for MySQL, which negotiates TLS inside its protocol.
	tlsNone
)

// accCheckEndpoint resolves the host in attribute attrName, which may carry a port,
// and requires private addresses for a private cluster. With NEBIUS_SERVICES_ACC_TLS=1
// it also connects and completes a TLS handshake.
func accCheckEndpoint(name, attrName string, port int, mode tlsMode) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[name]
		if !ok {
			return fmt.Errorf("%s is not in the state", name)
		}
		host := rs.Primary.Attributes[attrName]
		host = strings.TrimPrefix(host, "https://")
		if h, p, err := net.SplitHostPort(host); err == nil {
			host = h
			fmt.Sscan(p, &port) //nolint:errcheck
		}
		if host == "" {
			return fmt.Errorf("%s.%s is empty", name, attrName)
		}
		addrs, err := net.DefaultResolver.LookupHost(context.Background(), host)
		if err != nil {
			return fmt.Errorf("resolving %s: %w", host, err)
		}
		if rs.Primary.Attributes["network_access"] == "private" {
			for _, a := range addrs {
				if ip := net.ParseIP(a); ip == nil || !ip.IsPrivate() {
					return fmt.Errorf("%s resolves to %s, which is not a private address", host, a)
				}
			}
		}
		if os.Getenv("NEBIUS_SERVICES_ACC_TLS") != "1" {
			return nil
		}
		return dialTLS(host, port, mode)
	}
}

func dialTLS(host string, port int, mode tlsMode) error {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, fmt.Sprint(port)), 15*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	switch mode {
	case tlsNone:
		return nil
	case tlsPostgres:
		// SSLRequest: length 8 and the code 80877103.
		if _, err := conn.Write([]byte{0, 0, 0, 8, 4, 210, 22, 47}); err != nil {
			return err
		}
		b := make([]byte, 1)
		if _, err := conn.Read(b); err != nil {
			return err
		}
		if b[0] != 'S' {
			return fmt.Errorf("%s refused TLS", host)
		}
	}
	tc := tls.Client(conn, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	return tc.Handshake()
}

func TestAccPostgres(t *testing.T) {
	name := "nebius_services_postgres_cluster.test"
	cfg := func(exts string) string {
		return fmt.Sprintf(`
provider "nebius-services" {}

resource "nebius_services_postgres_cluster" "test" {
  provider        = nebius-services
  region          = %q
  deployment_mode = "single"
  network_access  = "private"
  extensions      = [%s]
}
`, sqlRegion(), exts)
	}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { accPreCheck(t) },
		ProtoV6ProviderFactories: accFactories(),
		CheckDestroy:             accCheckDestroyed("Postgres Hosted"),
		Steps: []resource.TestStep{
			{
				Config: cfg(""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "status", "RUNNING"),
					resource.TestMatchResourceAttr(name, "id", regexp.MustCompile(`^instance-`)),
					resource.TestCheckResourceAttr(name, "postgres_version", "18"),
					resource.TestCheckResourceAttr(name, "writer_port", "5432"),
					resource.TestCheckResourceAttrSet(name, "reader_endpoint"),
					resource.TestCheckResourceAttrSet(name, "pooled_writer_endpoint"),
					resource.TestCheckResourceAttr(name, "username", "app"),
					resource.TestCheckResourceAttrSet(name, "password"),
					accCheckEndpoint(name, "writer_endpoint", 5432, tlsPostgres),
				),
			},
			{
				Config: cfg(`"pg_trgm"`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "status", "RUNNING"),
					resource.TestCheckTypeSetElemAttr(name, "extensions.*", "pg_trgm"),
				),
			},
			{
				ResourceName:            name,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"timeouts"},
			},
		},
	})
}

func TestAccMySQL(t *testing.T) {
	name := "nebius_services_mysql_cluster.test"
	cfg := func(maxConnections int) string {
		return fmt.Sprintf(`
provider "nebius-services" {}

resource "nebius_services_mysql_cluster" "test" {
  provider        = nebius-services
  region          = %q
  deployment_mode = "single"
  network_access  = "private"
  server_settings = {
    max_connections = "%d"
  }
}
`, sqlRegion(), maxConnections)
	}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { accPreCheck(t) },
		ProtoV6ProviderFactories: accFactories(),
		CheckDestroy:             accCheckDestroyed("MySQL Hosted"),
		Steps: []resource.TestStep{
			{
				Config: cfg(151),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "status", "RUNNING"),
					resource.TestCheckResourceAttr(name, "mysql_version", "8.4"),
					resource.TestCheckResourceAttr(name, "writer_port", "3306"),
					resource.TestCheckResourceAttrSet(name, "reader_endpoint"),
					resource.TestCheckResourceAttrSet(name, "root_password"),
					resource.TestCheckResourceAttrSet(name, "app_password"),
					accCheckEndpoint(name, "writer_endpoint", 3306, tlsNone),
				),
			},
			{
				Config: cfg(200),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "status", "RUNNING"),
					resource.TestCheckResourceAttr(name, "server_settings.max_connections", "200"),
				),
			},
			{
				ResourceName:            name,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"timeouts", "root_password", "app_password", "server_settings"},
			},
		},
	})
}

func TestAccKafka(t *testing.T) {
	name := "nebius_services_kafka_cluster.test"
	cfg := func(retention int) string {
		return fmt.Sprintf(`
provider "nebius-services" {}

resource "nebius_services_kafka_cluster" "test" {
  provider        = nebius-services
  region          = %q
  deployment_mode = "single"
  network_access  = "private"
  retention_hours = %d
}
`, streamingRegion(), retention)
	}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { accPreCheck(t) },
		ProtoV6ProviderFactories: accFactories(),
		CheckDestroy:             accCheckDestroyed("Kafka Hosted"),
		Steps: []resource.TestStep{
			{
				Config: cfg(168),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "status", "RUNNING"),
					resource.TestCheckResourceAttr(name, "bootstrap_port", "9094"),
					resource.TestCheckResourceAttr(name, "broker_endpoints.#", "1"),
					resource.TestCheckResourceAttr(name, "admin_username", "admin"),
					resource.TestCheckResourceAttrSet(name, "cluster_id"),
					resource.TestMatchResourceAttr(name, "cluster_ca_cert", regexp.MustCompile(`BEGIN CERTIFICATE`)),
					accCheckEndpoint(name, "bootstrap_servers", 9094, tlsDirect),
					accCheckEndpoint(name, "broker_endpoints.0", 9094, tlsDirect),
				),
			},
			{
				Config: cfg(72),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "status", "RUNNING"),
					resource.TestCheckResourceAttr(name, "retention_hours", "72"),
				),
			},
			{
				ResourceName:            name,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"timeouts", "admin_password"},
			},
		},
	})
}

func TestAccClickHouse(t *testing.T) {
	name := "nebius_services_clickhouse_cluster.test"
	cfg := func(quorum int) string {
		return fmt.Sprintf(`
provider "nebius-services" {}

resource "nebius_services_clickhouse_cluster" "test" {
  provider        = nebius-services
  region          = %q
  deployment_mode = "single"
  network_access  = "private"
  insert_quorum   = %d
}
`, sqlRegion(), quorum)
	}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { accPreCheck(t) },
		ProtoV6ProviderFactories: accFactories(),
		CheckDestroy:             accCheckDestroyed("ClickHouse Hosted"),
		Steps: []resource.TestStep{
			{
				Config: cfg(2),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "status", "RUNNING"),
					resource.TestCheckResourceAttr(name, "https_port", "8443"),
					resource.TestCheckResourceAttr(name, "admin_username", "admin"),
					resource.TestMatchResourceAttr(name, "https_endpoint", regexp.MustCompile(`^https://.*:8443$`)),
					accCheckEndpoint(name, "https_endpoint", 8443, tlsDirect),
					accCheckEndpoint(name, "native_endpoint", 9440, tlsDirect),
				),
			},
			{
				Config: cfg(3),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "status", "RUNNING"),
					resource.TestCheckResourceAttr(name, "insert_quorum", "3"),
				),
			},
			{
				ResourceName:            name,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"timeouts", "admin_password"},
			},
		},
	})
}

func TestAccCassandra(t *testing.T) {
	name := "nebius_services_cassandra_cluster.test"
	cfg := func(ranges string) string {
		return fmt.Sprintf(`
provider "nebius-services" {}

resource "nebius_services_cassandra_cluster" "test" {
  provider              = nebius-services
  region                = %q
  deployment_mode       = "single"
  network_access        = "private"
  allowed_source_ranges = [%s]
}
`, streamingRegion(), ranges)
	}
	resource.Test(t, resource.TestCase{
		PreCheck:                 func() { accPreCheck(t) },
		ProtoV6ProviderFactories: accFactories(),
		CheckDestroy:             accCheckDestroyed("Cassandra Hosted"),
		Steps: []resource.TestStep{
			{
				Config: cfg(""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "status", "RUNNING"),
					resource.TestCheckResourceAttr(name, "cql_port", "9042"),
					resource.TestCheckResourceAttr(name, "node_endpoints.#", "1"),
					resource.TestCheckResourceAttr(name, "local_datacenter", "dc1"),
					resource.TestCheckResourceAttr(name, "admin_username", "admin"),
					accCheckEndpoint(name, "contact_point", 9042, tlsDirect),
				),
			},
			{
				Config: cfg(`"203.0.113.0/24"`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(name, "status", "RUNNING"),
					resource.TestCheckResourceAttr(name, "allowed_source_ranges.#", "1"),
				),
			},
			{
				ResourceName:            name,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"timeouts", "admin_password"},
			},
		},
	})
}

// Copyright (c) Omnistrate, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"

	"github.com/omnistrate-oss/terraform-provider-nebius-services/internal/client"
)

const cqlPort = 9042

var cassandraService = &serviceSpec{
	TypeSuffix: "cassandra_cluster",
	PlanName:   "Cassandra Hosted",
	Description: "Manages an Apache Cassandra cluster of the Cassandra Hosted plan. The cluster runs K8ssandra on " +
		"Nebius VMs and takes backups to Nebius Object Storage. Drivers connect to the contact point and then " +
		"to every node at its own endpoint.",
	Fields: []paramField{
		deploymentModeFixed("Deployment mode: `single` (one node, replication factor 1, for development) or `ha` " +
			"(three nodes on separate VMs, replication factor 3, `LOCAL_QUORUM`, weekly repairs)."),
		versionField("cassandra_version", "cassandraVersion", "Apache Cassandra", nil, "5.0.9", []string{"5.0.8", "5.0.9"}),
		instancePresetField("Cassandra nodes"),
		{
			Attr:        "storage_size",
			Param:       "storageGiB",
			Kind:        kindInt,
			Description: "Data disk of each node, in GiB, in the plan's steps of 93 GiB. Growing it restarts one node at a time.",
			Default:     int64(93),
			IntOptions:  diskSteps,
			GrowOnly:    true,
		},
		{
			Attr:  "sync_commit_log",
			Param: "syncCommitLog",
			Kind:  kindBool,
			Description: "Whether each node syncs the commit log to disk before it acknowledges a write " +
				"(`commitlog_sync: group`) in the `ha` mode. The `single` mode always does.",
			Default: false,
		},
		networkAccessField(),
		adminPasswordField("Cassandra"),
	},
	Attributes: map[string]schema.Attribute{
		"admin_username":   computedString("Name of the Cassandra superuser role.", true),
		"contact_point":    computedString("Host name of the CQL contact point, which balances over every node.", false),
		"cql_port":         computedInt("CQL port, 9042."),
		"node_endpoints":   computedList("Endpoints of the nodes, as `host:port`, one per node. In the `single` mode the contact point is the node's endpoint."),
		"local_datacenter": computedString("Name of the data center, for the drivers' local data center setting.", false),
	},
	Flatten: func(ctx context.Context, inst *client.Instance, st *tfsdk.State) diag.Diagnostics {
		var diags diag.Diagnostics
		host, _ := endpointOf(inst, "cql")
		if cp := outputString(inst, "contactPoint"); cp != "" {
			host = cp
		}
		var port int64
		var nodes []string
		if host != "" {
			port = cqlPort
			if nodeCount(inst) == 1 {
				nodes = []string{fmt.Sprintf("%s:%d", host, port)}
			} else {
				for i := 0; i < nodeCount(inst); i++ {
					nodes = append(nodes, fmt.Sprintf("n%d-%s:%d", i, host, port))
				}
			}
		}
		diags.Append(setString(ctx, st, "contact_point", host)...)
		diags.Append(setInt(ctx, st, "cql_port", port)...)
		diags.Append(setList(ctx, st, "node_endpoints", nodes)...)
		diags.Append(setString(ctx, st, "local_datacenter", outputString(inst, "localDatacenter"))...)
		diags.Append(setString(ctx, st, "admin_username", outputString(inst, "adminUsername"))...)
		return diags
	},
}

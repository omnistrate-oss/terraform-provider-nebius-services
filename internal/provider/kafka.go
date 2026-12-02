// Copyright (c) Omnistrate, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/listplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/omnistrate-oss/terraform-provider-nebius-services/internal/client"
)

// diskSteps are the volume sizes of the Kafka and Cassandra plans, in steps of 93 GiB.
var diskSteps = []int64{93, 186, 279, 372, 465, 558, 744, 930, 1116, 1488, 1860}

// deploymentModeFixed is the create-only deployment_mode argument of the Kafka,
// ClickHouse and Cassandra plans.
func deploymentModeFixed(desc string) paramField {
	return paramField{
		Attr:        "deployment_mode",
		Param:       "deploymentMode",
		Kind:        kindString,
		Description: desc,
		Default:     "single",
		Options:     []string{"single", "ha"},
		Mode:        modeReplace,
	}
}

// nodeCount returns the number of nodes of a single or ha deployment.
func nodeCount(inst *client.Instance) int {
	if s, _ := paramString(inst.Params["deploymentMode"]); s == "ha" {
		return 3
	}
	return 1
}

// computedList is a computed list of strings that keeps its value across updates.
func computedList(desc string) schema.ListAttribute {
	return schema.ListAttribute{
		MarkdownDescription: desc,
		ElementType:         types.StringType,
		Computed:            true,
		PlanModifiers:       []planmodifier.List{listplanmodifier.UseStateForUnknown()},
	}
}

func setList(ctx context.Context, st *tfsdk.State, name string, values []string) diag.Diagnostics {
	if len(values) == 0 {
		return st.SetAttribute(ctx, path.Root(name), types.ListNull(types.StringType))
	}
	vals := make([]attr.Value, len(values))
	for i, v := range values {
		vals[i] = types.StringValue(v)
	}
	l, diags := types.ListValue(types.StringType, vals)
	diags.Append(st.SetAttribute(ctx, path.Root(name), l)...)
	return diags
}

const kafkaPort = 9094

var kafkaService = &serviceSpec{
	TypeSuffix: "kafka_cluster",
	PlanName:   "Kafka Hosted",
	Description: "Manages an Apache Kafka cluster of the Kafka Hosted plan. The cluster runs Strimzi in KRaft mode " +
		"on Nebius VMs, with tiered storage in Nebius Object Storage. Clients connect over TLS with " +
		"SCRAM-SHA-512 to the bootstrap endpoint, and each broker has an endpoint of its own.\n\n" +
		"This provider does not manage topics or users. See the provider documentation for the reasons and for " +
		"the ways to manage them.",
	Fields: []paramField{
		deploymentModeFixed("Deployment mode: `single` (one node, replication factor 1, for development) or `ha` " +
			"(three nodes on separate VMs, replication factor 3)."),
		versionField("kafka_version", "kafkaVersion", "Apache Kafka", nil, "4.3.2", []string{"4.2.2", "4.3.2"}),
		instancePresetField("Kafka nodes"),
		{
			Attr:        "storage_size",
			Param:       "storageGiB",
			Kind:        kindInt,
			Description: "Local disk of each node, in GiB, in the plan's steps of 93 GiB. Growing it restarts one node at a time.",
			Default:     int64(93),
			IntOptions:  diskSteps,
			GrowOnly:    true,
		},
		networkAccessField(),
		{
			Attr:        "min_insync_replicas",
			Param:       "minInsyncReplicas",
			Kind:        kindInt,
			Description: "`min.insync.replicas` in the `ha` mode. The `single` mode ignores it and uses 1.",
			Default:     int64(2),
			IntOptions:  []int64{2, 3},
		},
		{
			Attr:  "flush_every_message",
			Param: "flushEveryMessage",
			Kind:  kindBool,
			Description: "Whether the brokers flush every message to disk before they acknowledge it " +
				"(`log.flush.interval.messages` 1) in the `ha` mode. The `single` mode always flushes every message.",
			Default: false,
		},
		{
			Attr:        "retention_hours",
			Param:       "retentionHours",
			Kind:        kindInt,
			Number:      true,
			Description: "`log.retention.hours`: the default retention of a topic, in hours.",
			Default:     int64(168),
			Min:         i64(1),
			Max:         i64(87600),
		},
		{
			Attr:  "local_retention_ms",
			Param: "localRetentionMs",
			Kind:  kindInt,
			Description: "`log.local.retention.ms`: how long the closed segments of tiered topics stay on the broker " +
				"disks after they are copied to the bucket, in milliseconds.",
			Default:    int64(3600000),
			IntOptions: []int64{600000, 3600000, 21600000, 86400000},
		},
		adminPasswordField("Kafka"),
	},
	Attributes: map[string]schema.Attribute{
		"admin_username":     computedString("SCRAM-SHA-512 user name of the Kafka super user.", true),
		"bootstrap_endpoint": computedString("Host name of the bootstrap endpoint.", false),
		"bootstrap_port":     computedInt("Port of the bootstrap endpoint."),
		"bootstrap_servers":  computedString("Bootstrap servers for Kafka clients, as `host:port`.", false),
		"broker_endpoints": computedList("Endpoints of the brokers, as `host:port`, one per broker in the order " +
			"of the broker IDs. Kafka clients learn them from the bootstrap endpoint."),
		"cluster_id":      computedString("Kafka cluster ID.", false),
		"cluster_ca_cert": computedString("PEM certificate of the CA that signed the certificate of the client endpoints.", false),
	},
	Flatten: func(ctx context.Context, inst *client.Instance, st *tfsdk.State) diag.Diagnostics {
		var diags diag.Diagnostics
		host, port := endpointOf(inst, "bootstrap")
		if port == 0 && host != "" {
			port = kafkaPort
		}
		diags.Append(setString(ctx, st, "bootstrap_endpoint", host)...)
		diags.Append(setInt(ctx, st, "bootstrap_port", port)...)
		servers := outputString(inst, "bootstrapServers")
		if servers == "" && host != "" {
			servers = fmt.Sprintf("%s:%d", host, port)
		}
		diags.Append(setString(ctx, st, "bootstrap_servers", servers)...)
		var brokers []string
		if host != "" {
			for i := 0; i < nodeCount(inst); i++ {
				brokers = append(brokers, fmt.Sprintf("b%d-%s:%d", i, host, port))
			}
		}
		diags.Append(setList(ctx, st, "broker_endpoints", brokers)...)
		diags.Append(setString(ctx, st, "admin_username", outputString(inst, "adminUsername"))...)
		diags.Append(setString(ctx, st, "cluster_id", outputString(inst, "clusterId"))...)
		ca := outputString(inst, "clusterCaCert")
		if ca != "" && !strings.HasSuffix(ca, "\n") {
			ca += "\n"
		}
		diags.Append(setString(ctx, st, "cluster_ca_cert", ca)...)
		return diags
	},
}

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

var clickhouseService = &serviceSpec{
	TypeSuffix: "clickhouse_cluster",
	PlanName:   "ClickHouse Hosted",
	Description: "Manages a ClickHouse cluster of the ClickHouse Hosted plan. The cluster runs the Altinity " +
		"ClickHouse operator on Nebius VMs and takes backups to Nebius Object Storage. Clients connect over TLS " +
		"to the HTTPS interface on port 8443 or to the native protocol on port 9440.",
	Fields: []paramField{
		deploymentModeFixed("Deployment mode: `single` (one server without Keeper, for development) or `ha` " +
			"(three replicas on separate VMs with embedded ClickHouse Keeper, where inserts are acknowledged after " +
			"a quorum of replicas has them)."),
		versionField("clickhouse_version", "clickhouseVersion", "ClickHouse", nil, "26.8.51.4", []string{"26.3.76.2", "26.8.51.4"}),
		instancePresetField("ClickHouse servers"),
		{
			Attr:        "storage_size",
			Param:       "storageGiB",
			Kind:        kindInt,
			Number:      true,
			Description: "Data volume of each server, in GiB. Growing it restarts one server at a time.",
			Default:     int64(20),
			Min:         i64(10),
			Max:         i64(4096),
			GrowOnly:    true,
		},
		{
			Attr:  "insert_quorum",
			Param: "insertQuorum",
			Kind:  kindInt,
			Description: "`insert_quorum` in the `ha` mode: 2 (a majority of the replicas) or 3 (all replicas, " +
				"and inserts stop while any replica is down). The `single` mode ignores it.",
			Default:    int64(2),
			IntOptions: []int64{2, 3},
		},
		networkAccessField(),
		adminPasswordField("ClickHouse"),
	},
	Attributes: map[string]schema.Attribute{
		"admin_username":  computedString("Name of the ClickHouse `admin` user.", true),
		"endpoint":        computedString("Host name of the ClickHouse endpoint.", false),
		"https_port":      computedInt("Port of the HTTPS interface, 8443."),
		"native_port":     computedInt("Port of the secure native protocol, 9440."),
		"https_endpoint":  computedString("URL of the HTTPS interface, such as `https://host:8443`.", false),
		"native_endpoint": computedString("Address of the secure native protocol, as `host:9440`.", false),
	},
	Flatten: func(ctx context.Context, inst *client.Instance, st *tfsdk.State) diag.Diagnostics {
		var diags diag.Diagnostics
		host, _ := endpointOf(inst, "clickhouse")
		diags.Append(setString(ctx, st, "endpoint", host)...)
		var httpsPort, nativePort int64
		if host != "" {
			httpsPort, nativePort = 8443, 9440
		}
		diags.Append(setInt(ctx, st, "https_port", httpsPort)...)
		diags.Append(setInt(ctx, st, "native_port", nativePort)...)
		https := outputString(inst, "httpsEndpoint")
		if https == "" && host != "" {
			https = fmt.Sprintf("https://%s:%d", host, httpsPort)
		}
		native := outputString(inst, "nativeEndpoint")
		if native == "" && host != "" {
			native = fmt.Sprintf("%s:%d", host, nativePort)
		}
		diags.Append(setString(ctx, st, "https_endpoint", https)...)
		diags.Append(setString(ctx, st, "native_endpoint", native)...)
		diags.Append(setString(ctx, st, "admin_username", outputString(inst, "adminUsername"))...)
		return diags
	},
}

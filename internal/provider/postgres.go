// Copyright (c) Omnistrate, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"sort"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/omnistrate-oss/terraform-provider-nebius-services/internal/client"
)

// postgresExtensions maps the extension names to the plan's ext* parameters.
var postgresExtensions = map[string]string{
	"autoinc":         "extAutoinc",
	"bloom":           "extBloom",
	"btree_gin":       "extBtreeGin",
	"btree_gist":      "extBtreeGist",
	"citext":          "extCitext",
	"cube":            "extCube",
	"dict_int":        "extDictInt",
	"dict_xsyn":       "extDictXsyn",
	"fuzzystrmatch":   "extFuzzystrmatch",
	"hstore":          "extHstore",
	"insert_username": "extInsertUsername",
	"intagg":          "extIntagg",
	"intarray":        "extIntarray",
	"isn":             "extIsn",
	"ltree":           "extLtree",
	"moddatetime":     "extModdatetime",
	"pg_trgm":         "extPgTrgm",
	"pgcrypto":        "extPgcrypto",
	"pgrowlocks":      "extPgrowlocks",
	"refint":          "extRefint",
	"seg":             "extSeg",
	"tablefunc":       "extTablefunc",
	"tcn":             "extTcn",
	"tsm_system_rows": "extTsmSystemRows",
	"tsm_system_time": "extTsmSystemTime",
	"unaccent":        "extUnaccent",
	"uuid-ossp":       "extUuidOssp",
	"vector":          "extVector",
	"vectorscale":     "extVectorscale",
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// haReadableReplace forces replacement for every deployment mode change that involves
// ha-readable. A change between single and ha-standby is applied in place.
func haReadableReplace(from, to string) bool {
	return from != to && (from == "ha-readable" || to == "ha-readable")
}

// deploymentModeHA is the deployment_mode argument of the Postgres and MySQL plans.
func deploymentModeHA(desc string) paramField {
	return paramField{
		Attr:        "deployment_mode",
		Param:       "deploymentMode",
		Kind:        kindString,
		Description: desc + " A change between `single` and `ha-standby` is applied in place. A change to or from `ha-readable` creates a new cluster.",
		Default:     "single",
		Options:     []string{"single", "ha-standby", "ha-readable"},
		ReplaceIf:   haReadableReplace,
	}
}

var postgresService = &serviceSpec{
	TypeSuffix: "postgres_cluster",
	PlanName:   "Postgres Hosted",
	Description: "Manages a PostgreSQL cluster of the Postgres Hosted plan. The cluster runs CloudNativePG with " +
		"PgBouncer poolers on Nebius VMs and takes continuous backups to Nebius Object Storage.\n\n" +
		"The writer endpoint reaches the primary, and the reader endpoint balances over the standbys that serve " +
		"reads. The pooled endpoints reach the same members through PgBouncer.",
	Fields: []paramField{
		deploymentModeHA("Deployment mode: `single` (one instance), `ha-standby` (a writer and a synchronous hot standby that serves no reads) or `ha-readable` (a writer and two readable standbys)."),
		{
			Attr:  "synchronous_durability",
			Param: "synchronousDurability",
			Kind:  kindString,
			Description: "Synchronous replication durability in the HA modes: `required` (no acknowledged write is lost, " +
				"and writes wait while no standby is available) or `preferred` (writes continue without a standby, " +
				"and the last transactions can be lost on failover).",
			Default: "required",
			Options: []string{"required", "preferred"},
		},
		versionField("postgres_version", "postgresImage", "PostgreSQL major", map[string]string{
			"16": "ghcr.io/cloudnative-pg/postgresql:16-standard-trixie",
			"17": "ghcr.io/cloudnative-pg/postgresql:17-standard-trixie",
			"18": "ghcr.io/cloudnative-pg/postgresql:18-standard-trixie",
		}, "18", nil),
		instancePresetField("PostgreSQL instances"),
		{
			Attr:        "storage_size",
			Param:       "storageGiB",
			Kind:        kindInt,
			Number:      true,
			Description: "Storage size of each PostgreSQL instance, in GiB.",
			Default:     int64(10),
			Min:         i64(1),
			GrowOnly:    true,
		},
		networkAccessField(),
		{
			Attr:        "database_name",
			Param:       "postgresqlDatabase",
			Kind:        kindString,
			Description: "Name of the application database.",
			Default:     "app",
			Mode:        modeFixed,
		},
		{
			Attr:        "username",
			Param:       "postgresqlUsername",
			Kind:        kindString,
			Description: "Owner of the application database.",
			Default:     "app",
			Mode:        modeFixed,
			Sensitive:   true,
		},
		{
			Attr:        "password",
			Param:       "postgresqlPassword",
			Kind:        kindString,
			Description: "Password of the application database owner.",
			Mode:        modeFixed,
			Sensitive:   true,
			Generated:   true,
		},
	},
	Attributes: map[string]schema.Attribute{
		"extensions": schema.SetAttribute{
			MarkdownDescription: "PostgreSQL extensions to create in the application database. Valid values are " +
				"`" + strings.Join(sortedKeys(postgresExtensions), "`, `") + "`. Removing an extension drops it. " +
				"The default is an empty set.",
			ElementType: types.StringType,
			Optional:    true,
			Computed:    true,
			Default:     setdefault.StaticValue(types.SetValueMust(types.StringType, []attr.Value{})),
			Validators: []validator.Set{setvalidator.ValueStringsAre(
				stringvalidator.OneOf(sortedKeys(postgresExtensions)...))},
		},
		"writer_endpoint":        computedString("Host name of the writer endpoint, which reaches the primary.", false),
		"writer_port":            computedInt("Port of the writer endpoint."),
		"reader_endpoint":        computedString("Host name of the reader endpoint, which balances over the standbys that serve reads.", false),
		"reader_port":            computedInt("Port of the reader endpoint."),
		"pooled_writer_endpoint": computedString("Host name of the PgBouncer endpoint in front of the primary.", false),
		"pooled_writer_port":     computedInt("Port of the pooled writer endpoint."),
		"pooled_reader_endpoint": computedString("Host name of the PgBouncer endpoint in front of the standbys that serve reads.", false),
		"pooled_reader_port":     computedInt("Port of the pooled reader endpoint."),
	},
	BuildParams: func(ctx context.Context, src attrSource, params map[string]any) diag.Diagnostics {
		var diags diag.Diagnostics
		var set types.Set
		diags.Append(src.GetAttribute(ctx, path.Root("extensions"), &set)...)
		if set.IsNull() || set.IsUnknown() {
			return diags
		}
		var names []string
		diags.Append(set.ElementsAs(ctx, &names, false)...)
		for _, p := range postgresExtensions {
			params[p] = "absent"
		}
		for _, n := range names {
			if p, ok := postgresExtensions[n]; ok {
				params[p] = "present"
			}
		}
		return diags
	},
	ExtraModifiable: func(param string) bool { return strings.HasPrefix(param, "ext") },
	Flatten: func(ctx context.Context, inst *client.Instance, st *tfsdk.State) diag.Diagnostics {
		var diags diag.Diagnostics
		vals := []attr.Value{}
		for name, p := range postgresExtensions {
			if s, ok := paramString(inst.Params[p]); ok && s == "present" {
				vals = append(vals, types.StringValue(name))
			}
		}
		set, d := types.SetValue(types.StringType, vals)
		diags.Append(d...)
		diags.Append(st.SetAttribute(ctx, path.Root("extensions"), set)...)
		for _, ep := range []struct{ name, attr string }{
			{"writer", "writer"}, {"reader", "reader"}, {"pooledWriter", "pooled_writer"}, {"pooledReader", "pooled_reader"},
		} {
			host, port := endpointOf(inst, ep.name)
			diags.Append(setString(ctx, st, ep.attr+"_endpoint", host)...)
			diags.Append(setInt(ctx, st, ep.attr+"_port", port)...)
		}
		return diags
	},
}

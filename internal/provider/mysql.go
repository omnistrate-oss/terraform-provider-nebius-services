// Copyright (c) Omnistrate, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/omnistrate-oss/terraform-provider-nebius-services/internal/client"
)

// mysqlSetting is a tunable MySQL server setting of the plan.
type mysqlSetting struct {
	Key         string
	Param       string
	Numeric     bool
	Min, Max    float64
	Options     []string
	Default     string
	Description string
}

// mysqlSettings lists the plan's tunable server settings.
var mysqlSettings = []mysqlSetting{
	{Key: "max_connections", Param: "maxConnections", Numeric: true, Min: 10, Max: 5000, Default: "151",
		Description: "maximum number of simultaneous client connections"},
	{Key: "wait_timeout", Param: "waitTimeout", Numeric: true, Min: 60, Max: 604800, Default: "28800",
		Description: "seconds an idle non-interactive connection is kept open"},
	{Key: "max_allowed_packet_mib", Param: "maxAllowedPacketMiB", Numeric: true, Min: 1, Max: 1024, Default: "64",
		Description: "`max_allowed_packet` in MiB: the largest packet or row"},
	{Key: "slow_query_log", Param: "slowQueryLog", Options: []string{"OFF", "ON"}, Default: "OFF",
		Description: "write statements slower than `long_query_time` to the slow query log"},
	{Key: "long_query_time", Param: "longQueryTime", Numeric: true, Min: 0, Max: 3600, Default: "10",
		Description: "threshold in seconds for the slow query log"},
	{Key: "transaction_isolation", Param: "transactionIsolation", Options: []string{"REPEATABLE-READ", "READ-COMMITTED"},
		Default: "REPEATABLE-READ", Description: "default transaction isolation level"},
}

func findMySQLSetting(key string) (mysqlSetting, bool) {
	for _, s := range mysqlSettings {
		if s.Key == key {
			return s, true
		}
	}
	return mysqlSetting{}, false
}

// check returns an error message when v is not a valid value of the setting.
func (s mysqlSetting) check(v string) string {
	if s.Numeric {
		n, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return fmt.Sprintf("%s must be a number, not %q", s.Key, v)
		}
		if n < s.Min || n > s.Max {
			return fmt.Sprintf("%s must be between %g and %g, not %s", s.Key, s.Min, s.Max, v)
		}
		return ""
	}
	if !slices.Contains(s.Options, v) {
		return fmt.Sprintf("%s must be one of %s, not %q", s.Key, strings.Join(s.Options, ", "), v)
	}
	return ""
}

// param converts a setting value to the plan's parameter value.
func (s mysqlSetting) param(v string) any {
	if s.Numeric {
		n, _ := strconv.ParseFloat(v, 64)
		return n
	}
	return v
}

// mysqlSettingsValidator validates the keys and values of server_settings against the plan.
type mysqlSettingsValidator struct{}

func (mysqlSettingsValidator) Description(context.Context) string {
	return "The keys and values must be valid server settings of the MySQL Hosted plan."
}

func (v mysqlSettingsValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (mysqlSettingsValidator) ValidateMap(ctx context.Context, req validator.MapRequest, resp *validator.MapResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	for key, val := range req.ConfigValue.Elements() {
		s, ok := findMySQLSetting(key)
		if !ok {
			keys := make([]string, len(mysqlSettings))
			for i, x := range mysqlSettings {
				keys[i] = x.Key
			}
			resp.Diagnostics.AddAttributeError(req.Path.AtMapKey(key), "Unknown server setting",
				fmt.Sprintf("%q is not a server setting of the plan. The settings are %s.", key, strings.Join(keys, ", ")))
			continue
		}
		str, ok := val.(types.String)
		if !ok || str.IsUnknown() || str.IsNull() {
			continue
		}
		if msg := s.check(str.ValueString()); msg != "" {
			resp.Diagnostics.AddAttributeError(req.Path.AtMapKey(key), "Invalid server setting", msg+".")
		}
	}
}

func mysqlSettingsDescription() string {
	var b strings.Builder
	b.WriteString("Tunable MySQL server settings, as a map from the setting name to its value. Each setting " +
		"is optional and is applied in place, and a setting that is not in the map takes the plan's default. " +
		"The settings are:\n")
	for _, s := range mysqlSettings {
		fmt.Fprintf(&b, "  - `%s`: %s. ", s.Key, s.Description)
		if s.Numeric {
			fmt.Fprintf(&b, "The value is a number between %g and %g.", s.Min, s.Max)
		} else {
			fmt.Fprintf(&b, "The value is `%s`.", strings.Join(s.Options, "` or `"))
		}
		fmt.Fprintf(&b, " The default is `%s`.\n", s.Default)
	}
	b.WriteString("\n  The API returns the settings, but `terraform import` leaves the map null until it is set in the configuration.")
	return b.String()
}

var mysqlNameRegex = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,31}$`)
var mysqlDatabaseRegex = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`)

var mysqlService = &serviceSpec{
	TypeSuffix: "mysql_cluster",
	PlanName:   "MySQL Hosted",
	Description: "Manages a MySQL cluster of the MySQL Hosted plan. The cluster runs Percona XtraDB Cluster with " +
		"HAProxy on Nebius VMs and takes backups to Nebius Object Storage.\n\n" +
		"The writer endpoint reaches the member that takes the writes, and the reader endpoint balances over " +
		"the readable standbys in the `ha-readable` mode.",
	Fields: []paramField{
		deploymentModeHA("Deployment mode: `single` (one member), `ha-standby` (three members, writer only) or `ha-readable` (three members with readable standbys)."),
		versionField("mysql_version", "mysqlImage", "MySQL (Percona XtraDB Cluster)", map[string]string{
			"8.0": "percona/percona-xtradb-cluster:8.0.45-36.1",
			"8.4": "percona/percona-xtradb-cluster:8.4.8-8.1",
		}, "8.4", nil),
		instancePresetField("MySQL members"),
		{
			Attr:        "storage_size",
			Param:       "storageGiB",
			Kind:        kindInt,
			Number:      true,
			Description: "Storage size of each member, in GiB. Growing it takes the cluster offline for a few minutes.",
			Default:     int64(10),
			Min:         i64(5),
			Max:         i64(1024),
			GrowOnly:    true,
		},
		networkAccessField(),
		{
			Attr:        "root_password",
			Param:       "rootPassword",
			Kind:        kindString,
			Description: "Password of the MySQL `root` user.",
			Mode:        modeFixed,
			Sensitive:   true,
			Generated:   true,
			NotReturned: true,
		},
		{
			Attr:        "app_username",
			Param:       "appUsername",
			Kind:        kindString,
			Description: "Application user, which has all privileges on the application database.",
			Default:     "app",
			Regex:       mysqlNameRegex,
			Mode:        modeFixed,
			Sensitive:   true,
		},
		{
			Attr:        "app_password",
			Param:       "appPassword",
			Kind:        kindString,
			Description: "Password of the application user.",
			Mode:        modeFixed,
			Sensitive:   true,
			Generated:   true,
			NotReturned: true,
		},
		{
			Attr:        "app_database",
			Param:       "appDatabase",
			Kind:        kindString,
			Description: "Application database, which is created with the cluster.",
			Default:     "app",
			Regex:       mysqlDatabaseRegex,
			Mode:        modeFixed,
		},
	},
	Attributes: map[string]schema.Attribute{
		"server_settings": schema.MapAttribute{
			MarkdownDescription: mysqlSettingsDescription(),
			ElementType:         types.StringType,
			Optional:            true,
			Validators:          []validator.Map{mysqlSettingsValidator{}},
		},
		"writer_endpoint": computedString("Host name of the writer endpoint.", false),
		"writer_port":     computedInt("Port of the writer endpoint."),
		"reader_endpoint": computedString("Host name of the reader endpoint.", false),
		"reader_port":     computedInt("Port of the reader endpoint."),
	},
	BuildParams: func(ctx context.Context, src attrSource, params map[string]any) diag.Diagnostics {
		var diags diag.Diagnostics
		var m types.Map
		diags.Append(src.GetAttribute(ctx, path.Root("server_settings"), &m)...)
		if m.IsUnknown() {
			return diags
		}
		values := map[string]string{}
		if !m.IsNull() {
			diags.Append(m.ElementsAs(ctx, &values, false)...)
		}
		for _, s := range mysqlSettings {
			v, ok := values[s.Key]
			if !ok || s.check(v) != "" {
				v = s.Default
			}
			params[s.Param] = s.param(v)
		}
		return diags
	},
	ExtraModifiable: func(param string) bool {
		for _, s := range mysqlSettings {
			if s.Param == param {
				return true
			}
		}
		return false
	},
	Flatten: func(ctx context.Context, inst *client.Instance, st *tfsdk.State) diag.Diagnostics {
		var diags diag.Diagnostics
		var prior types.Map
		diags.Append(st.GetAttribute(ctx, path.Root("server_settings"), &prior)...)
		if !prior.IsNull() && !prior.IsUnknown() {
			values := map[string]string{}
			diags.Append(prior.ElementsAs(ctx, &values, false)...)
			for key, old := range values {
				s, ok := findMySQLSetting(key)
				if !ok {
					continue
				}
				cur, ok := paramString(inst.Params[s.Param])
				if !ok || sameSetting(s, old, cur) {
					continue
				}
				values[key] = cur
			}
			m, d := types.MapValueFrom(ctx, types.StringType, values)
			diags.Append(d...)
			diags.Append(st.SetAttribute(ctx, path.Root("server_settings"), m)...)
		}
		for _, ep := range []string{"writer", "reader"} {
			host, port := endpointOf(inst, ep)
			diags.Append(setString(ctx, st, ep+"_endpoint", host)...)
			diags.Append(setInt(ctx, st, ep+"_port", port)...)
		}
		return diags
	},
}

// sameSetting reports whether two values of a setting are equal, comparing numbers numerically.
func sameSetting(s mysqlSetting, a, b string) bool {
	if s.Numeric {
		x, e1 := strconv.ParseFloat(a, 64)
		y, e2 := strconv.ParseFloat(b, 64)
		return e1 == nil && e2 == nil && x == y
	}
	return a == b
}

// Copyright (c) Omnistrate, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// kind is the Terraform type of a parameter attribute.
type kind int

const (
	kindString kind = iota
	kindInt
	kindBool
)

// mode says how a parameter behaves after creation.
type mode int

const (
	// modeModifiable parameters are updated in place.
	modeModifiable mode = iota
	// modeReplace parameters are create-only, and a change forces a new instance.
	modeReplace
	// modeFixed parameters are create-only, and a change is rejected at plan time,
	// because a new instance would not keep the data.
	modeFixed
)

// paramField maps a Terraform attribute to a parameter of the service plan.
type paramField struct {
	// Attr is the Terraform attribute name.
	Attr string
	// Param is the plan's parameter key.
	Param string
	Kind  kind
	// Number marks a Float64 plan parameter, which the API takes as a JSON number.
	Number      bool
	Description string
	// Default is the plan's default value, as a string, int64 or bool. Without a default
	// the attribute is optional and null when unset.
	Default any
	// Options lists the allowed string values.
	Options []string
	// IntOptions lists the allowed integer values.
	IntOptions []int64
	Min, Max   *int64
	Regex      *regexp.Regexp
	// ValueMap translates a Terraform value to the plan's value, such as a version
	// number to a container image.
	ValueMap map[string]string
	Mode     mode
	// ReplaceIf, when set on a modifiable string parameter, forces replacement for the
	// changes it returns true for.
	ReplaceIf func(from, to string) bool
	Sensitive bool
	// Generated marks a password that the provider generates when it is not set.
	Generated bool
	// NotReturned marks a parameter that the API does not return. The state keeps the
	// configured value, and an import leaves it null.
	NotReturned bool
	// UpgradeOnly rejects a lower version at plan time.
	UpgradeOnly bool
	// GrowOnly rejects a smaller value at plan time.
	GrowOnly bool
}

func i64(v int64) *int64 { return &v }

// toParam converts a Terraform value to the plan's parameter value. It returns false
// when the value is null or unknown.
func (f paramField) toParam(v attr.Value) (any, bool) {
	if v == nil || v.IsNull() || v.IsUnknown() {
		return nil, false
	}
	switch x := v.(type) {
	case types.String:
		s := x.ValueString()
		if m, ok := f.ValueMap[s]; ok {
			s = m
		}
		return s, true
	case types.Int64:
		n := x.ValueInt64()
		if f.Number {
			return n, true
		}
		return strconv.FormatInt(n, 10), true
	case types.Bool:
		return strconv.FormatBool(x.ValueBool()), true
	}
	return nil, false
}

// fromParam converts a parameter value from the API to a Terraform value. It returns
// false when the API has no usable value, including unresolved outputs that start with $.
func (f paramField) fromParam(raw any) (attr.Value, bool) {
	s, ok := paramString(raw)
	if !ok {
		return nil, false
	}
	switch f.Kind {
	case kindString:
		for k, m := range f.ValueMap {
			if m == s {
				return types.StringValue(k), true
			}
		}
		return types.StringValue(s), true
	case kindInt:
		n, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, false
		}
		return types.Int64Value(int64(math.Round(n))), true
	case kindBool:
		b, err := strconv.ParseBool(s)
		if err != nil {
			return nil, false
		}
		return types.BoolValue(b), true
	}
	return nil, false
}

// paramString returns a parameter or output value from the API as a string. It returns
// false for missing values and for unresolved outputs, whose value starts with $.
func paramString(raw any) (string, bool) {
	var s string
	switch v := raw.(type) {
	case nil:
		return "", false
	case string:
		s = v
	case float64:
		s = strconv.FormatFloat(v, 'f', -1, 64)
	case bool:
		s = strconv.FormatBool(v)
	default:
		s = fmt.Sprint(v)
	}
	if strings.HasPrefix(s, "$") {
		return "", false
	}
	return s, true
}

// schemaAttribute builds the Terraform schema attribute of the field.
func (f paramField) schemaAttribute() schema.Attribute {
	desc := f.description()
	optionalComputed := f.Default != nil || f.Generated
	switch f.Kind {
	case kindInt:
		a := schema.Int64Attribute{
			MarkdownDescription: desc,
			Optional:            true,
			Computed:            optionalComputed,
			Sensitive:           f.Sensitive,
		}
		if d, ok := f.Default.(int64); ok {
			a.Default = int64default.StaticInt64(d)
		}
		if len(f.IntOptions) > 0 {
			a.Validators = append(a.Validators, int64validator.OneOf(f.IntOptions...))
		}
		if f.Min != nil {
			a.Validators = append(a.Validators, int64validator.AtLeast(*f.Min))
		}
		if f.Max != nil {
			a.Validators = append(a.Validators, int64validator.AtMost(*f.Max))
		}
		a.PlanModifiers = f.int64Modifiers()
		return a
	case kindBool:
		a := schema.BoolAttribute{
			MarkdownDescription: desc,
			Optional:            true,
			Computed:            optionalComputed,
			Sensitive:           f.Sensitive,
		}
		if d, ok := f.Default.(bool); ok {
			a.Default = booldefault.StaticBool(d)
		}
		a.PlanModifiers = f.boolModifiers()
		return a
	default:
		a := schema.StringAttribute{
			MarkdownDescription: desc,
			Optional:            true,
			Computed:            optionalComputed,
			Sensitive:           f.Sensitive,
		}
		if d, ok := f.Default.(string); ok {
			a.Default = stringdefault.StaticString(d)
		}
		var vs []validator.String
		if len(f.Options) > 0 {
			vs = append(vs, stringvalidator.OneOf(f.Options...))
		}
		if f.Regex != nil {
			vs = append(vs, stringvalidator.RegexMatches(f.Regex, "must match "+f.Regex.String()))
		}
		a.Validators = vs
		a.PlanModifiers = f.stringModifiers()
		return a
	}
}

func (f paramField) description() string {
	var b strings.Builder
	b.WriteString(f.Description)
	if len(f.Options) > 0 {
		quoted := make([]string, len(f.Options))
		for i, o := range f.Options {
			quoted[i] = "`" + o + "`"
		}
		fmt.Fprintf(&b, " Valid values are %s.", strings.Join(quoted, ", "))
	}
	if len(f.IntOptions) > 0 {
		vals := make([]string, len(f.IntOptions))
		for i, o := range f.IntOptions {
			vals[i] = "`" + strconv.FormatInt(o, 10) + "`"
		}
		fmt.Fprintf(&b, " Valid values are %s.", strings.Join(vals, ", "))
	}
	if f.Min != nil && f.Max != nil {
		fmt.Fprintf(&b, " The value is between %d and %d.", *f.Min, *f.Max)
	} else if f.Min != nil {
		fmt.Fprintf(&b, " The value is at least %d.", *f.Min)
	}
	switch d := f.Default.(type) {
	case string:
		if d == "" {
			break
		}
		fmt.Fprintf(&b, " The default is `%s`.", d)
	case int64:
		fmt.Fprintf(&b, " The default is `%d`.", d)
	case bool:
		fmt.Fprintf(&b, " The default is `%t`.", d)
	}
	if f.Generated {
		b.WriteString(" When it is not set, the provider generates a random 24-character password.")
	}
	if f.NotReturned {
		b.WriteString(" The API does not return this value, so `terraform import` leaves it null until it is set in the configuration.")
	}
	switch f.Mode {
	case modeReplace:
		b.WriteString(" Changing it creates a new cluster.")
	case modeFixed:
		b.WriteString(" It is set at creation and cannot be changed afterwards.")
	}
	if f.UpgradeOnly {
		b.WriteString(" An upgrade is applied in place, and a downgrade is rejected at plan time.")
	}
	if f.GrowOnly {
		b.WriteString(" It can grow in place, and a smaller value is rejected at plan time.")
	}
	return strings.TrimSpace(b.String())
}

func (f paramField) stringModifiers() []planmodifier.String {
	var ms []planmodifier.String
	switch f.Mode {
	case modeReplace:
		ms = append(ms, stringplanmodifier.RequiresReplace())
	case modeFixed:
		ms = append(ms, fixedString{attr: f.Attr})
	}
	if f.ReplaceIf != nil {
		fn := f.ReplaceIf
		ms = append(ms, stringplanmodifier.RequiresReplaceIf(
			func(_ context.Context, req planmodifier.StringRequest, resp *stringplanmodifier.RequiresReplaceIfFuncResponse) {
				if req.StateValue.IsNull() || req.PlanValue.IsUnknown() {
					return
				}
				resp.RequiresReplace = fn(req.StateValue.ValueString(), req.PlanValue.ValueString())
			},
			"Changing the value forces a new cluster for some transitions.",
			"Changing the value forces a new cluster for some transitions.",
		))
	}
	if f.UpgradeOnly {
		ms = append(ms, upgradeOnly{attr: f.Attr})
	}
	return ms
}

func (f paramField) int64Modifiers() []planmodifier.Int64 {
	var ms []planmodifier.Int64
	if f.Mode == modeReplace {
		ms = append(ms, int64planmodifier.RequiresReplace())
	}
	if f.GrowOnly {
		ms = append(ms, growOnly{attr: f.Attr})
	}
	return ms
}

func (f paramField) boolModifiers() []planmodifier.Bool {
	if f.Mode == modeReplace {
		return []planmodifier.Bool{boolplanmodifier.RequiresReplace()}
	}
	return nil
}

// presetValues maps the Nebius cpu-d3 presets to the plans' Karpenter node pools.
var presetValues = map[string]string{
	"2vcpu-8gb":   "nebius-cpu-d3-2vcpu-8gb",
	"4vcpu-16gb":  "nebius-cpu-d3-4vcpu-16gb",
	"8vcpu-32gb":  "nebius-cpu-d3-8vcpu-32gb",
	"16vcpu-64gb": "nebius-cpu-d3-16vcpu-64gb",
}

func mapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return compareVersions(keys[i], keys[j]) < 0 })
	return keys
}

// instancePresetField is the instance_preset argument that every plan has.
func instancePresetField(what string) paramField {
	return paramField{
		Attr:        "instance_preset",
		Param:       "karpenterNodePool",
		Kind:        kindString,
		Description: "Nebius `cpu-d3` VM preset of the " + what + ". Changing it moves the pods to new VMs one at a time.",
		Default:     "2vcpu-8gb",
		Options:     []string{"2vcpu-8gb", "4vcpu-16gb", "8vcpu-32gb", "16vcpu-64gb"},
		ValueMap:    presetValues,
	}
}

// networkAccessField is the create-only network_access argument that every plan has.
func networkAccessField() paramField {
	return paramField{
		Attr:  "network_access",
		Param: "networkAccess",
		Kind:  kindString,
		Description: "Network access. With `private`, the endpoints have private addresses that are reachable only from " +
			"inside the deployment cell. With `public`, the endpoints have public addresses that admit only the " +
			"`allowed_source_ranges`.",
		Default: "private",
		Options: []string{"private", "public"},
		Mode:    modeReplace,
	}
}

// versionField is a version argument backed by a parameter with labeled options.
func versionField(attrName, param, product string, values map[string]string, def string, directOptions []string) paramField {
	f := paramField{
		Attr:        attrName,
		Param:       param,
		Kind:        kindString,
		Description: product + " version.",
		Default:     def,
		UpgradeOnly: true,
	}
	if values != nil {
		f.ValueMap = values
		f.Options = mapKeys(values)
	} else {
		f.Options = directOptions
	}
	return f
}

// adminPasswordField is the generated, write-only admin password of Kafka, ClickHouse and Cassandra.
func adminPasswordField(what string) paramField {
	return paramField{
		Attr:        "admin_password",
		Param:       "adminPassword",
		Kind:        kindString,
		Description: "Password of the " + what + " `admin` user: 12 to 128 characters from letters, digits and `!#%+,./:=?@^_~-`.",
		Regex:       passwordRegex,
		Mode:        modeFixed,
		Sensitive:   true,
		Generated:   true,
		NotReturned: true,
	}
}

var passwordRegex = regexp.MustCompile(`^[A-Za-z0-9!#%+,./:=?@^_~-]{12,128}$`)

// compareVersions compares dotted version strings numerically, part by part.
func compareVersions(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y string
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		nx, ex := strconv.Atoi(x)
		ny, ey := strconv.Atoi(y)
		if ex == nil && ey == nil {
			if nx != ny {
				if nx < ny {
					return -1
				}
				return 1
			}
			continue
		}
		if c := strings.Compare(x, y); c != 0 {
			return c
		}
	}
	return 0
}

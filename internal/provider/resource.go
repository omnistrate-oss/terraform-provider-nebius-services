// Copyright (c) Omnistrate, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/omnistrate-oss/terraform-provider-nebius-services/internal/client"
)

// Default timeouts of the instance operations.
const (
	defaultCreateTimeout = 60 * time.Minute
	defaultUpdateTimeout = 60 * time.Minute
	defaultDeleteTimeout = 45 * time.Minute
)

// attrSource is a plan, a state or a configuration.
type attrSource interface {
	GetAttribute(ctx context.Context, p path.Path, target interface{}) diag.Diagnostics
}

// serviceSpec describes one cluster resource: its plan, its parameter arguments and the
// attributes that need code of their own.
type serviceSpec struct {
	// TypeSuffix follows the provider name in the resource type, such as postgres_cluster.
	TypeSuffix string
	// PlanName is the name of the Omnistrate service plan.
	PlanName string
	// Description is the Markdown description of the resource.
	Description string
	Fields      []paramField
	// Attributes holds the arguments and computed attributes that are not plain parameters.
	Attributes map[string]schema.Attribute
	// BuildParams adds the parameters of the arguments in Attributes, read from a plan or a state.
	BuildParams func(ctx context.Context, src attrSource, params map[string]any) diag.Diagnostics
	// ExtraModifiable reports whether an update may change a parameter that BuildParams sets.
	ExtraModifiable func(param string) bool
	// Flatten sets the attributes in Attributes from an instance.
	Flatten func(ctx context.Context, inst *client.Instance, st *tfsdk.State) diag.Diagnostics
}

var (
	_ resource.Resource                = &instanceResource{}
	_ resource.ResourceWithConfigure   = &instanceResource{}
	_ resource.ResourceWithImportState = &instanceResource{}
	_ resource.ResourceWithModifyPlan  = &instanceResource{}
)

// instanceResource manages one instance of a service plan.
type instanceResource struct {
	spec *serviceSpec
	data *providerData
}

func newResource(spec *serviceSpec) func() resource.Resource {
	return func() resource.Resource { return &instanceResource{spec: spec} }
}

func (r *instanceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_" + r.spec.TypeSuffix
}

// cidrRegex matches one IPv4 CIDR range, as the plans' allowedSourceRanges parameter does.
var cidrRegex = regexp.MustCompile(`^((25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])\.){3}(25[0-5]|2[0-4][0-9]|1[0-9]{2}|[1-9]?[0-9])/(3[0-2]|[12]?[0-9])$`)

func (r *instanceResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	attrs := map[string]schema.Attribute{
		"id": schema.StringAttribute{
			MarkdownDescription: "Omnistrate instance ID, such as `instance-abcd1234`.",
			Computed:            true,
			PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		},
		"subscription_id": schema.StringAttribute{
			MarkdownDescription: "ID of the subscription to the service plan that the instance belongs to. The provider " +
				"uses the customer's active subscription to the plan, and subscribes when there is none.",
			Computed:      true,
			PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
		},
		"region": schema.StringAttribute{
			MarkdownDescription: "Nebius region of the cluster, such as `eu-north1`. The default is the provider's " +
				"`region`. Changing it creates a new cluster.",
			Optional: true,
			Computed: true,
		},
		"status": schema.StringAttribute{
			MarkdownDescription: "Status of the instance, such as `RUNNING`.",
			Computed:            true,
		},
		"allowed_source_ranges": schema.SetAttribute{
			MarkdownDescription: "IPv4 CIDR ranges, such as `203.0.113.0/24`, that may connect when `network_access` " +
				"is `public`. An empty set admits no source. Private clusters ignore it. The default is an empty set.",
			ElementType: types.StringType,
			Optional:    true,
			Computed:    true,
			Default:     setdefault.StaticValue(types.SetValueMust(types.StringType, []attr.Value{})),
			Validators: []validator.Set{setvalidator.ValueStringsAre(
				stringvalidator.RegexMatches(cidrRegex, "must be an IPv4 CIDR range such as 203.0.113.0/24"))},
		},
	}
	for _, f := range r.spec.Fields {
		attrs[f.Attr] = f.schemaAttribute()
	}
	for name, a := range r.spec.Attributes {
		attrs[name] = a
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: r.spec.Description,
		Attributes:          attrs,
		Blocks: map[string]schema.Block{
			"timeouts": timeouts.Block(ctx, timeouts.Opts{Create: true, Update: true, Delete: true}),
		},
	}
}

func (r *instanceResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	data, ok := req.ProviderData.(*providerData)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data", fmt.Sprintf("Expected *providerData, got %T.", req.ProviderData))
		return
	}
	r.data = data
}

func (r *instanceResource) configured(diags *diag.Diagnostics) bool {
	if r.data == nil || r.data.client == nil {
		diags.AddError("Provider not configured", "The provider has no API client. Check the provider block.")
		return false
	}
	return true
}

// ModifyPlan fills in the provider's default region and forces a new cluster when the
// region changes.
func (r *instanceResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return
	}
	var cfgRegion, stateRegion types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("region"), &cfgRegion)...)
	if !req.State.Raw.IsNull() {
		resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("region"), &stateRegion)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	region := cfgRegion
	if region.IsNull() {
		switch {
		case r.data != nil && r.data.region != "":
			region = types.StringValue(r.data.region)
		case !stateRegion.IsNull():
			region = stateRegion
		case r.data == nil:
			region = types.StringUnknown()
		default:
			resp.Diagnostics.AddAttributeError(path.Root("region"), "Missing region",
				"Set region in the resource or in the provider block.")
			return
		}
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("region"), region)...)
	if !stateRegion.IsNull() && !region.IsUnknown() && region.ValueString() != stateRegion.ValueString() {
		resp.RequiresReplace = append(resp.RequiresReplace, path.Root("region"))
	}
}

func (r *instanceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	if !r.configured(&resp.Diagnostics) {
		return
	}
	var to timeouts.Value
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("timeouts"), &to)...)
	timeout, d := to.Create(ctx, defaultCreateTimeout)
	resp.Diagnostics.Append(d...)
	var region types.String
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("region"), &region)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if region.IsNull() || region.IsUnknown() || region.ValueString() == "" {
		resp.Diagnostics.AddAttributeError(path.Root("region"), "Missing region", "Set region in the resource or in the provider block.")
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	c := r.data.client
	off, err := c.FindOffering(ctx, r.spec.PlanName)
	if err != nil {
		resp.Diagnostics.AddError("Cannot find the service plan", err.Error())
		return
	}
	if len(off.Regions) > 0 && !slices.Contains(off.Regions, region.ValueString()) {
		resp.Diagnostics.AddAttributeError(path.Root("region"), "Region not available",
			fmt.Sprintf("The plan %q is not available in %s. The available regions are %s.",
				off.ProductTierName, region.ValueString(), strings.Join(off.Regions, ", ")))
		return
	}
	sub, err := c.EnsureSubscription(ctx, off)
	if err != nil {
		resp.Diagnostics.AddError("Cannot subscribe to the service plan", err.Error())
		return
	}

	// The state starts as the plan. Generated passwords go into it before the
	// parameters are built from it.
	resp.State.Raw = req.Plan.Raw.Copy()
	for _, f := range r.spec.Fields {
		if !f.Generated {
			continue
		}
		var v types.String
		resp.Diagnostics.Append(resp.State.GetAttribute(ctx, path.Root(f.Attr), &v)...)
		if v.IsNull() || v.IsUnknown() {
			pw, err := generatePassword(24)
			if err != nil {
				resp.Diagnostics.AddError("Cannot generate a password", err.Error())
				return
			}
			resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root(f.Attr), pw)...)
		}
	}
	params, d := r.buildParams(ctx, &resp.State)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}

	id, err := c.CreateInstance(ctx, off, sub, region.ValueString(), params)
	if err != nil {
		resp.State.RemoveResource(ctx)
		resp.Diagnostics.AddError("Cannot create the cluster", err.Error())
		return
	}
	// Save the ID before waiting, so that a failed or interrupted create leaves a
	// tainted resource that Terraform deletes, and no orphaned instance.
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("subscription_id"), sub)...)
	resp.Diagnostics.Append(nullifyUnknowns(&resp.State)...)

	inst, err := c.WaitRunning(ctx, off, sub, id, client.WaitOptions{Interval: r.data.pollInterval})
	if err != nil {
		resp.Diagnostics.AddError("The cluster did not become RUNNING", err.Error())
		return
	}
	resp.Diagnostics.Append(r.flatten(ctx, inst, &resp.State)...)
}

func (r *instanceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	if !r.configured(&resp.Diagnostics) {
		return
	}
	var id, sub types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("subscription_id"), &sub)...)
	if resp.Diagnostics.HasError() {
		return
	}
	c := r.data.client
	off, err := c.FindOffering(ctx, r.spec.PlanName)
	if err != nil {
		resp.Diagnostics.AddError("Cannot find the service plan", err.Error())
		return
	}
	subID := sub.ValueString()
	if subID == "" {
		subID, err = c.FindInstanceSubscription(ctx, id.ValueString())
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		if err != nil {
			resp.Diagnostics.AddError("Cannot find the cluster's subscription", err.Error())
			return
		}
	}
	inst, err := c.DescribeInstance(ctx, off, subID, id.ValueString())
	if client.IsNotFound(err) || (err == nil && strings.EqualFold(inst.Status, "DELETED")) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the cluster", err.Error())
		return
	}
	if inst.SubscriptionID == "" {
		inst.SubscriptionID = subID
	}
	resp.Diagnostics.Append(r.flatten(ctx, inst, &resp.State)...)
}

func (r *instanceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	if !r.configured(&resp.Diagnostics) {
		return
	}
	var to timeouts.Value
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("timeouts"), &to)...)
	timeout, d := to.Update(ctx, defaultUpdateTimeout)
	resp.Diagnostics.Append(d...)
	var id, sub types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("subscription_id"), &sub)...)
	planParams, d := r.buildParams(ctx, req.Plan)
	resp.Diagnostics.Append(d...)
	stateParams, d := r.buildParams(ctx, req.State)
	resp.Diagnostics.Append(d...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	changed := map[string]any{}
	for k, v := range planParams {
		if !r.modifiable(k) {
			continue
		}
		if old, ok := stateParams[k]; !ok || fmt.Sprint(old) != fmt.Sprint(v) {
			changed[k] = v
		}
	}

	c := r.data.client
	off, err := c.FindOffering(ctx, r.spec.PlanName)
	if err != nil {
		resp.Diagnostics.AddError("Cannot find the service plan", err.Error())
		return
	}
	before, err := c.DescribeInstance(ctx, off, sub.ValueString(), id.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the cluster", err.Error())
		return
	}
	inst := before
	if len(changed) > 0 {
		if err := c.UpdateInstance(ctx, off, sub.ValueString(), id.ValueString(), changed); err != nil {
			resp.Diagnostics.AddError("Cannot modify the cluster", err.Error())
			return
		}
		inst, err = c.WaitRunning(ctx, off, sub.ValueString(), id.ValueString(),
			client.WaitOptions{Interval: r.data.pollInterval, ModifiedBefore: before.LastModifiedAt})
		if err != nil {
			resp.Diagnostics.AddError("The cluster did not become RUNNING after the change", err.Error())
			return
		}
	}
	resp.State.Raw = req.Plan.Raw.Copy()
	resp.Diagnostics.Append(r.flatten(ctx, inst, &resp.State)...)
}

func (r *instanceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	if !r.configured(&resp.Diagnostics) {
		return
	}
	var to timeouts.Value
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("timeouts"), &to)...)
	timeout, d := to.Delete(ctx, defaultDeleteTimeout)
	resp.Diagnostics.Append(d...)
	var id, sub types.String
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("id"), &id)...)
	resp.Diagnostics.Append(req.State.GetAttribute(ctx, path.Root("subscription_id"), &sub)...)
	if resp.Diagnostics.HasError() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c := r.data.client
	off, err := c.FindOffering(ctx, r.spec.PlanName)
	if err != nil {
		resp.Diagnostics.AddError("Cannot find the service plan", err.Error())
		return
	}
	if err := c.DeleteInstance(ctx, off, sub.ValueString(), id.ValueString()); err != nil {
		resp.Diagnostics.AddError("Cannot delete the cluster", err.Error())
		return
	}
	if err := c.WaitDeleted(ctx, off, sub.ValueString(), id.ValueString(), client.WaitOptions{Interval: r.data.pollInterval}); err != nil {
		resp.Diagnostics.AddError("The cluster was not deleted", err.Error())
	}
}

var instanceIDRegex = regexp.MustCompile(`^instance-[a-z0-9]+$`)

func (r *instanceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !instanceIDRegex.MatchString(req.ID) {
		resp.Diagnostics.AddError("Invalid import ID",
			fmt.Sprintf("Import the cluster by its instance ID, such as instance-abcd1234, not %q.", req.ID))
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// modifiable reports whether an update may change a parameter.
func (r *instanceResource) modifiable(param string) bool {
	if param == "allowedSourceRanges" {
		return true
	}
	for _, f := range r.spec.Fields {
		if f.Param == param {
			return f.Mode == modeModifiable
		}
	}
	return r.spec.ExtraModifiable != nil && r.spec.ExtraModifiable(param)
}

// buildParams returns the plan parameters that src sets.
func (r *instanceResource) buildParams(ctx context.Context, src attrSource) (map[string]any, diag.Diagnostics) {
	var diags diag.Diagnostics
	params := map[string]any{}
	for _, f := range r.spec.Fields {
		var v attr.Value
		switch f.Kind {
		case kindInt:
			var x types.Int64
			diags.Append(src.GetAttribute(ctx, path.Root(f.Attr), &x)...)
			v = x
		case kindBool:
			var x types.Bool
			diags.Append(src.GetAttribute(ctx, path.Root(f.Attr), &x)...)
			v = x
		default:
			var x types.String
			diags.Append(src.GetAttribute(ctx, path.Root(f.Attr), &x)...)
			v = x
		}
		if p, ok := f.toParam(v); ok {
			params[f.Param] = p
		}
	}
	var ranges types.Set
	diags.Append(src.GetAttribute(ctx, path.Root("allowed_source_ranges"), &ranges)...)
	if !ranges.IsNull() && !ranges.IsUnknown() {
		var list []string
		diags.Append(ranges.ElementsAs(ctx, &list, false)...)
		sort.Strings(list)
		params["allowedSourceRanges"] = strings.Join(list, ",")
	}
	if r.spec.BuildParams != nil {
		diags.Append(r.spec.BuildParams(ctx, src, params)...)
	}
	return params, diags
}

// flatten sets the state from an instance.
func (r *instanceResource) flatten(ctx context.Context, inst *client.Instance, st *tfsdk.State) diag.Diagnostics {
	var diags diag.Diagnostics
	diags.Append(st.SetAttribute(ctx, path.Root("id"), inst.ID)...)
	if inst.SubscriptionID != "" {
		diags.Append(st.SetAttribute(ctx, path.Root("subscription_id"), inst.SubscriptionID)...)
	}
	if inst.Region != "" {
		diags.Append(st.SetAttribute(ctx, path.Root("region"), inst.Region)...)
	}
	diags.Append(st.SetAttribute(ctx, path.Root("status"), inst.Status)...)
	for _, f := range r.spec.Fields {
		if f.NotReturned {
			continue
		}
		if v, ok := f.fromParam(inst.Params[f.Param]); ok {
			diags.Append(st.SetAttribute(ctx, path.Root(f.Attr), v)...)
		}
	}
	if s, ok := paramString(inst.Params["allowedSourceRanges"]); ok {
		vals := []attr.Value{}
		for _, part := range strings.Split(s, ",") {
			if part = strings.TrimSpace(part); part != "" {
				vals = append(vals, types.StringValue(part))
			}
		}
		set, d := types.SetValue(types.StringType, vals)
		diags.Append(d...)
		diags.Append(st.SetAttribute(ctx, path.Root("allowed_source_ranges"), set)...)
	}
	if r.spec.Flatten != nil {
		diags.Append(r.spec.Flatten(ctx, inst, st)...)
	}
	diags.Append(nullifyUnknowns(st)...)
	return diags
}

// nullifyUnknowns replaces the unknown values of a state with nulls, because a state
// cannot hold unknown values.
func nullifyUnknowns(st *tfsdk.State) diag.Diagnostics {
	var diags diag.Diagnostics
	raw, err := tftypes.Transform(st.Raw, func(_ *tftypes.AttributePath, v tftypes.Value) (tftypes.Value, error) {
		if !v.IsKnown() {
			return tftypes.NewValue(v.Type(), nil), nil
		}
		return v, nil
	})
	if err != nil {
		diags.AddError("Cannot build the state", err.Error())
		return diags
	}
	st.Raw = raw
	return diags
}

const passwordAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

// generatePassword returns a random password of letters and digits.
func generatePassword(n int) (string, error) {
	b := make([]byte, n)
	limit := big.NewInt(int64(len(passwordAlphabet)))
	for i := range b {
		x, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", err
		}
		b[i] = passwordAlphabet[x.Int64()]
	}
	return string(b), nil
}

// setString sets a string attribute, or null when the value is empty.
func setString(ctx context.Context, st *tfsdk.State, name, value string) diag.Diagnostics {
	if value == "" {
		return st.SetAttribute(ctx, path.Root(name), types.StringNull())
	}
	return st.SetAttribute(ctx, path.Root(name), value)
}

// setInt sets an int64 attribute, or null when the value is zero.
func setInt(ctx context.Context, st *tfsdk.State, name string, value int64) diag.Diagnostics {
	if value == 0 {
		return st.SetAttribute(ctx, path.Root(name), types.Int64Null())
	}
	return st.SetAttribute(ctx, path.Root(name), value)
}

// outputString returns an output of the instance, or "" when it is missing or unresolved.
func outputString(inst *client.Instance, key string) string {
	s, ok := paramString(inst.Params[key])
	if !ok {
		return ""
	}
	return s
}

// endpointOf returns the host and the first port of a named endpoint of the instance.
func endpointOf(inst *client.Instance, name string) (string, int64) {
	ep, ok := inst.Endpoints[name]
	if !ok || strings.HasPrefix(ep.Host, "$") {
		return "", 0
	}
	var port int64
	if len(ep.Ports) > 0 {
		port = ep.Ports[0]
	}
	return ep.Host, port
}

// computedString is a computed string attribute that keeps its value across updates.
func computedString(desc string, sensitive bool) schema.StringAttribute {
	return schema.StringAttribute{
		MarkdownDescription: desc,
		Computed:            true,
		Sensitive:           sensitive,
		PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
}

// computedInt is a computed int64 attribute that keeps its value across updates.
func computedInt(desc string) schema.Int64Attribute {
	return schema.Int64Attribute{
		MarkdownDescription: desc,
		Computed:            true,
		PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
	}
}

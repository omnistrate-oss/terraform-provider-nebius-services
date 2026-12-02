// Copyright (c) Omnistrate, Inc.
// SPDX-License-Identifier: MPL-2.0

package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
)

// fixedString rejects a change to a create-only value at plan time. A replacement
// would create an empty cluster, so the provider asks for an explicit replacement
// instead. When the configuration leaves a computed value unset, the plan keeps the
// value in the state. When the state has no value, as after an import of a value that
// the API does not return, the plan adopts the configured value.
type fixedString struct {
	attr string
}

func (m fixedString) Description(context.Context) string {
	return "The value is set at creation and cannot be changed."
}

func (m fixedString) MarkdownDescription(ctx context.Context) string { return m.Description(ctx) }

func (m fixedString) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.Plan.Raw.IsNull() || req.State.Raw.IsNull() || req.StateValue.IsNull() {
		return
	}
	if req.PlanValue.IsUnknown() {
		resp.PlanValue = req.StateValue
		return
	}
	if !req.PlanValue.Equal(req.StateValue) {
		resp.Diagnostics.AddAttributeError(req.Path, "Value cannot be changed",
			fmt.Sprintf("%s is set when the cluster is created and cannot be changed. To create a new cluster with "+
				"the new value, which does not keep the data, run terraform apply -replace with this resource's address.", m.attr))
	}
}

// upgradeOnly rejects a lower version at plan time.
type upgradeOnly struct {
	attr string
}

func (m upgradeOnly) Description(context.Context) string {
	return "The version can be upgraded in place and cannot be downgraded."
}

func (m upgradeOnly) MarkdownDescription(ctx context.Context) string { return m.Description(ctx) }

func (m upgradeOnly) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.State.Raw.IsNull() || req.StateValue.IsNull() || req.StateValue.IsUnknown() ||
		req.PlanValue.IsNull() || req.PlanValue.IsUnknown() {
		return
	}
	from, to := req.StateValue.ValueString(), req.PlanValue.ValueString()
	if compareVersions(to, from) < 0 {
		resp.Diagnostics.AddAttributeError(req.Path, "Downgrade not supported",
			fmt.Sprintf("%s cannot be downgraded from %s to %s. The plan supports upgrades only.", m.attr, from, to))
	}
}

// growOnly rejects a smaller value at plan time.
type growOnly struct {
	attr string
}

func (m growOnly) Description(context.Context) string {
	return "The value can grow in place and cannot shrink."
}

func (m growOnly) MarkdownDescription(ctx context.Context) string { return m.Description(ctx) }

func (m growOnly) PlanModifyInt64(_ context.Context, req planmodifier.Int64Request, resp *planmodifier.Int64Response) {
	if req.State.Raw.IsNull() || req.StateValue.IsNull() || req.StateValue.IsUnknown() ||
		req.PlanValue.IsNull() || req.PlanValue.IsUnknown() {
		return
	}
	from, to := req.StateValue.ValueInt64(), req.PlanValue.ValueInt64()
	if to < from {
		resp.Diagnostics.AddAttributeError(req.Path, "Shrink not supported",
			fmt.Sprintf("%s cannot shrink from %d to %d. The volumes can only grow.", m.attr, from, to))
	}
}

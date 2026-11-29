package provider

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cloudraya/terraform-provider-cloudraya/internal/client"
)

var (
	_ resource.Resource                = (*networkACLRuleResource)(nil)
	_ resource.ResourceWithConfigure   = (*networkACLRuleResource)(nil)
	_ resource.ResourceWithImportState = (*networkACLRuleResource)(nil)
)

func NewNetworkACLRuleResource() resource.Resource { return &networkACLRuleResource{} }

type networkACLRuleResource struct {
	client *client.Client
}

type networkACLRuleModel struct {
	ID          types.String `tfsdk:"id"`
	ACLID       types.String `tfsdk:"acl_id"`
	RuleNumber  types.Int64  `tfsdk:"rule_number"`
	Protocol    types.String `tfsdk:"protocol"`
	Action      types.String `tfsdk:"action"`
	TrafficType types.String `tfsdk:"traffic_type"`
	SourceCIDR  types.String `tfsdk:"source_cidr"`
	StartPort   types.String `tfsdk:"start_port"`
	EndPort     types.String `tfsdk:"end_port"`
	ICMPType    types.String `tfsdk:"icmp_type"`
	ICMPCode    types.String `tfsdk:"icmp_code"`
}

// networkACLRuleAPI mirrors one entry of the ACL detail's "rules", verified on
// staging (Nov 2026). There is no single-rule GET; rules are read through
// their ACL. Unused ports and ICMP fields come back as "" or null.
type networkACLRuleAPI struct {
	ID          string      `json:"id"`
	Protocol    *string     `json:"protocol"`
	Action      *string     `json:"action"`
	TrafficType *string     `json:"traffic_type"`
	SourceCIDR  *string     `json:"source_cidr"`
	StartPort   *flexString `json:"start_port"`
	EndPort     *flexString `json:"end_port"`
	ICMPType    *flexString `json:"icmp_type"`
	ICMPCode    *flexString `json:"icmp_code"`
	SortNumber  *int64      `json:"sort_number"`
	StatusText  *string     `json:"status_text"`
}

func (r *networkACLRuleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_network_acl_rule"
}

func (r *networkACLRuleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A rule in a CloudRaya network ACL. Rules are evaluated in `rule_number` " +
			"order. Every attribute except `acl_id` updates in place.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Rule identifier.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"acl_id": schema.StringAttribute{
				MarkdownDescription: "Network ACL the rule belongs to. Changing this forces a new rule.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"rule_number": schema.Int64Attribute{
				MarkdownDescription: "Evaluation order; lower numbers are checked first. Must be unique " +
					"within the ACL. When omitted, CloudRaya assigns the next free number.",
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"protocol": schema.StringAttribute{
				MarkdownDescription: "`TCP`, `UDP` or `ICMP`.",
				Required:            true,
			},
			"action": schema.StringAttribute{
				MarkdownDescription: "`Allow` or `Deny`.",
				Required:            true,
			},
			"traffic_type": schema.StringAttribute{
				MarkdownDescription: "`Ingress` or `Egress`.",
				Required:            true,
			},
			"source_cidr": schema.StringAttribute{
				MarkdownDescription: "Source CIDR, for example `0.0.0.0/0`.",
				Required:            true,
			},
			"start_port": schema.StringAttribute{
				MarkdownDescription: "First port of the range, as a string. Required for `TCP` and `UDP`.",
				Optional:            true,
			},
			"end_port": schema.StringAttribute{
				MarkdownDescription: "Last port of the range, as a string. Required for `TCP` and `UDP`.",
				Optional:            true,
			},
			"icmp_type": schema.StringAttribute{
				MarkdownDescription: "ICMP type, as a string, for example `\"8\"` for echo request. " +
					"Required for `ICMP`.",
				Optional: true,
			},
			"icmp_code": schema.StringAttribute{
				MarkdownDescription: "ICMP code, as a string. Required for `ICMP`.",
				Optional:            true,
			},
		},
	}
}

func (r *networkACLRuleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data",
			fmt.Sprintf("Expected *client.Client, got %T.", req.ProviderData))
		return
	}
	r.client = c
}

// body builds the create and update payload; both endpoints take the same
// fields and replace the whole rule. Unset ports and ICMP fields are left
// out: the API validates any it is sent ("The icmp type field must be an
// integer" for ""), and an update that omits one clears it.
func (m *networkACLRuleModel) body() map[string]any {
	b := map[string]any{
		"protocol":     m.Protocol.ValueString(),
		"action":       m.Action.ValueString(),
		"traffic_type": m.TrafficType.ValueString(),
		"source_cidr":  m.SourceCIDR.ValueString(),
	}
	for key, v := range map[string]types.String{
		"start_port": m.StartPort, "end_port": m.EndPort, "icmp_type": m.ICMPType, "icmp_code": m.ICMPCode,
	} {
		if s := optionalString(v); s != "" {
			b[key] = s
		}
	}
	if !m.RuleNumber.IsNull() && !m.RuleNumber.IsUnknown() {
		b["sort_number"] = m.RuleNumber.ValueInt64()
	}
	return b
}

func (r *networkACLRuleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan networkACLRuleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	aclID := plan.ACLID.ValueString()
	var created struct {
		ACLRuleID string `json:"acl_rule_id"`
	}
	// Sibling rules are added one by one and each briefly locks the ACL.
	err := retryWhileBusy(ctx, 5*time.Minute, func() error {
		return r.client.Do(ctx, http.MethodPost, client.ServiceNetwork, "/v1/acls/"+aclID+"/rules", plan.body(), &created)
	})
	if err != nil {
		resp.Diagnostics.AddError("Unable to create network ACL rule", err.Error())
		return
	}
	if created.ACLRuleID == "" {
		resp.Diagnostics.AddError("Unable to create network ACL rule",
			"The API accepted the request but returned no rule id, so the resource cannot be tracked. "+
				"Check ACL "+aclID+" in the CloudRaya console for an orphaned rule.")
		return
	}

	rule, err := r.waitForActive(ctx, aclID, created.ACLRuleID, 10*time.Minute)
	if err != nil {
		resp.Diagnostics.AddError("Network ACL rule did not finish provisioning", err.Error()+
			"\n\nThe rule was created with id "+created.ACLRuleID+" and is now tracked by Terraform.")
		plan.ID = types.StringValue(created.ACLRuleID)
		if plan.RuleNumber.IsUnknown() {
			plan.RuleNumber = types.Int64Null()
		}
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	r.apply(rule, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// find reads the rule through its ACL. It returns nil, nil when the ACL is
// there but the rule is not.
func (r *networkACLRuleResource) find(ctx context.Context, aclID, id string) (*networkACLRuleAPI, error) {
	var acl networkACLAPI
	if err := r.client.Do(ctx, http.MethodGet, client.ServiceNetwork, "/v1/acls/"+aclID, nil, &acl); err != nil {
		return nil, err
	}
	for i := range acl.Rules {
		if acl.Rules[i].ID == id {
			return &acl.Rules[i], nil
		}
	}
	return nil, nil
}

func (r *networkACLRuleResource) waitForActive(ctx context.Context, aclID, id string, timeout time.Duration) (*networkACLRuleAPI, error) {
	var rule *networkACLRuleAPI
	err := pollUntil(ctx, timeout, func() (bool, error) {
		var err error
		rule, err = r.find(ctx, aclID, id)
		if err != nil {
			return false, err
		}
		if rule == nil {
			return false, fmt.Errorf("rule %s is not listed on ACL %s", id, aclID)
		}
		return !isProvisioning(rule.StatusText), nil
	})
	if err != nil {
		return nil, fmt.Errorf("waiting for network ACL rule %s: %w", id, err)
	}
	return rule, nil
}

func (r *networkACLRuleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state networkACLRuleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	rule, err := r.find(ctx, state.ACLID.ValueString(), state.ID.ValueString())
	if err != nil {
		// The whole ACL is gone, taking the rule with it.
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read network ACL rule", err.Error())
		return
	}
	if rule == nil {
		resp.State.RemoveResource(ctx)
		return
	}

	r.apply(rule, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *networkACLRuleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state networkACLRuleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	aclID, id := state.ACLID.ValueString(), state.ID.ValueString()
	// An omitted rule_number keeps the current one; the API does the same when
	// sort_number is absent, and UseStateForUnknown carries it over in the plan.
	err := retryWhileBusy(ctx, 5*time.Minute, func() error {
		return r.client.Do(ctx, http.MethodPut, client.ServiceNetwork, "/v1/acls/"+aclID+"/rules/"+id, plan.body(), nil)
	})
	if err != nil {
		resp.Diagnostics.AddError("Unable to update network ACL rule", err.Error())
		return
	}

	rule, err := r.waitForActive(ctx, aclID, id, 10*time.Minute)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read network ACL rule after update", err.Error())
		return
	}
	r.apply(rule, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *networkACLRuleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state networkACLRuleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := retryWhileBusy(ctx, 5*time.Minute, func() error {
		return r.client.Do(ctx, http.MethodDelete, client.ServiceNetwork,
			"/v1/acls/"+state.ACLID.ValueString()+"/rules/"+state.ID.ValueString(), nil, nil)
	})
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Unable to delete network ACL rule", err.Error())
		return
	}
}

// ImportState takes "acl_id/rule_id": rules are only readable through their ACL.
func (r *networkACLRuleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	aclID, ruleID, err := splitImportID(req.ID, "acl_id/rule_id")
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("acl_id"), aclID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), ruleID)...)
}

func (r *networkACLRuleResource) apply(rule *networkACLRuleAPI, m *networkACLRuleModel) {
	m.ID = types.StringValue(rule.ID)
	setIfPresent(&m.Protocol, rule.Protocol)
	setIfPresent(&m.Action, rule.Action)
	setIfPresent(&m.TrafficType, rule.TrafficType)
	setIfPresent(&m.SourceCIDR, rule.SourceCIDR)
	m.StartPort = nullableString(flexValue(rule.StartPort))
	m.EndPort = nullableString(flexValue(rule.EndPort))
	m.ICMPType = nullableString(flexValue(rule.ICMPType))
	m.ICMPCode = nullableString(flexValue(rule.ICMPCode))
	if rule.SortNumber != nil {
		m.RuleNumber = types.Int64Value(*rule.SortNumber)
	} else if m.RuleNumber.IsUnknown() {
		m.RuleNumber = types.Int64Null()
	}
}

// flexValue unwraps an optional flexString for nullableString.
func flexValue(f *flexString) *string {
	if f == nil {
		return nil
	}
	return &f.Value
}

package provider

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cloudraya/terraform-provider-cloudraya/internal/client"
)

var (
	_ resource.Resource                = (*loadBalancerResource)(nil)
	_ resource.ResourceWithConfigure   = (*loadBalancerResource)(nil)
	_ resource.ResourceWithImportState = (*loadBalancerResource)(nil)
)

func NewLoadBalancerResource() resource.Resource { return &loadBalancerResource{} }

type loadBalancerResource struct {
	client *client.Client
}

type loadBalancerModel struct {
	ID           types.String `tfsdk:"id"`
	ProjectID    types.String `tfsdk:"project_id"`
	RegionID     types.String `tfsdk:"region_id"`
	VPCNetworkID types.String `tfsdk:"vpc_network_id"`
	PublicIPID   types.String `tfsdk:"public_ip_id"`
	Name         types.String `tfsdk:"name"`
	Algorithm    types.String `tfsdk:"algorithm"`
	PublicPort   types.Int64  `tfsdk:"public_port"`
	PrivatePort  types.Int64  `tfsdk:"private_port"`
	PrivateIPIDs types.Set    `tfsdk:"private_ip_ids"`

	// Computed
	PublicIPAddress types.String `tfsdk:"public_ip_address"`
	CreatedAt       types.String `tfsdk:"created_at"`
}

// loadBalancerAPI mirrors GET /v1/load-balancers/rules/{id}, verified on
// test-v2 (Nov 2026). The subnet is reported as "network_id" although create
// takes "vpc_network_id".
type loadBalancerAPI struct {
	ID          string  `json:"id"`
	ProjectID   *string `json:"project_id"`
	RegionID    *string `json:"region_id"`
	NetworkID   *string `json:"network_id"`
	PublicIPID  *string `json:"public_ip_id"`
	Name        *string `json:"name"`
	Algorithm   *int64  `json:"algorithm"`
	PublicPort  *int64  `json:"public_port"`
	PrivatePort *int64  `json:"private_port"`
	StatusLabel *string `json:"status_label"`
	CreatedAt   *string `json:"created_at"`
	PublicIP    *struct {
		Address string `json:"address"`
	} `json:"public_ip"`
}

// loadBalancerAlgorithms maps the API's numeric algorithm codes.
var loadBalancerAlgorithms = map[string]int64{
	"source":           1,
	"round_robin":      2,
	"least_connection": 3,
}

func loadBalancerAlgorithmName(code int64) string {
	for name, c := range loadBalancerAlgorithms {
		if c == code {
			return name
		}
	}
	return ""
}

// privateKeyOwnsPublicIP marks that CloudRaya allocated the public IP for
// this load balancer (no public_ip_id was configured), so destroying the load
// balancer releases it.
const privateKeyOwnsPublicIP = "owns_public_ip"

func (r *loadBalancerResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_load_balancer"
}

func (r *loadBalancerResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A CloudRaya load balancer rule: traffic to `public_port` on a public IP is " +
			"spread over `private_port` on a set of private IPs in one subnet. `name`, `algorithm` and " +
			"`private_ip_ids` update in place; everything else forces a new rule.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Load balancer rule identifier.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"project_id": schema.StringAttribute{
				MarkdownDescription: "Project that owns the rule. Defaults to the provider's `project_id`. " +
					"Changing this forces a new rule.",
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace(), stringplanmodifier.UseStateForUnknown()},
			},
			"region_id": schema.StringAttribute{
				MarkdownDescription: "Region of the subnet. Changing this forces a new rule.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"vpc_network_id": schema.StringAttribute{
				MarkdownDescription: "Subnet whose VMs receive the traffic. Changing this forces a new rule.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"public_ip_id": schema.StringAttribute{
				MarkdownDescription: "Existing load-balancer public IP to listen on, for example another " +
					"`cloudraya_load_balancer`'s `public_ip_id` to serve a second port from the same address. " +
					"When omitted, CloudRaya allocates a new address, which is released together with this " +
					"rule. Changing this forces a new rule.",
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace(), stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Rule name. Changing this updates in place.",
				Required:            true,
			},
			"algorithm": schema.StringAttribute{
				MarkdownDescription: "Balancing algorithm: `round_robin`, `least_connection` or `source` " +
					"(source-IP affinity). Changing this updates in place.",
				Required:   true,
				Validators: []validator.String{oneOfValidator{keys(loadBalancerAlgorithms)}},
			},
			"public_port": schema.Int64Attribute{
				MarkdownDescription: "Port to listen on, unique per public IP. Changing this forces a new rule.",
				Required:            true,
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"private_port": schema.Int64Attribute{
				MarkdownDescription: "Port on the members to forward to. Changing this forces a new rule.",
				Required:            true,
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"private_ip_ids": schema.SetAttribute{
				MarkdownDescription: "Private IPs, in `vpc_network_id`, that receive the traffic, such as " +
					"`cloudraya_private_ip` ids. Members are added and removed in place.",
				ElementType: types.StringType,
				Optional:    true,
			},
			"public_ip_address": schema.StringAttribute{
				MarkdownDescription: "Public IPv4 address the rule listens on.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"created_at": schema.StringAttribute{
				MarkdownDescription: "Creation timestamp.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *loadBalancerResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *loadBalancerResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan loadBalancerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	projectID := resolveProjectID(plan.ProjectID, r.client.ProjectID())
	if projectID == "" {
		resp.Diagnostics.AddAttributeError(path.Root("project_id"), "Missing project",
			"Set `project_id` on the resource or `project_id` on the provider.")
		return
	}
	members, diags := setStrings(ctx, plan.PrivateIPIDs)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	publicIPID := optionalString(plan.PublicIPID)
	body := map[string]any{
		"project_id":     projectID,
		"region_id":      plan.RegionID.ValueString(),
		"vpc_network_id": plan.VPCNetworkID.ValueString(),
		"name":           plan.Name.ValueString(),
		"algorithm":      loadBalancerAlgorithms[plan.Algorithm.ValueString()],
		"public_port":    plan.PublicPort.ValueInt64(),
		"private_port":   plan.PrivatePort.ValueInt64(),
	}
	if publicIPID != "" {
		body["public_ip_id"] = publicIPID
	}

	var created struct {
		ID string `json:"id"`
	}
	err := retryWhileBusy(ctx, 10*time.Minute, func() error {
		return r.client.Do(ctx, http.MethodPost, client.ServiceNetwork, "/v1/load-balancers/rules", body, &created)
	})
	if err != nil {
		resp.Diagnostics.AddError("Unable to create load balancer", err.Error())
		return
	}
	if created.ID == "" {
		resp.Diagnostics.AddError("Unable to create load balancer",
			"The API accepted the request but returned no load balancer id, so the resource cannot be tracked. "+
				"Check the CloudRaya console for an orphaned load balancer named "+plan.Name.ValueString()+".")
		return
	}
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, privateKeyOwnsPublicIP, []byte(fmt.Sprintf("%t", publicIPID == "")))...)
	plan.ProjectID = types.StringValue(projectID)

	// Create is asynchronous ("Processing create load balancer") and members
	// cannot be added until it settles.
	lb, err := r.waitForActive(ctx, created.ID, 10*time.Minute)
	if err != nil {
		resp.Diagnostics.AddError("Load balancer did not finish provisioning", err.Error()+
			"\n\nThe load balancer was created with id "+created.ID+" and is now tracked by Terraform.")
		r.apply(&loadBalancerAPI{ID: created.ID}, &plan)
		plan.PrivateIPIDs = types.SetNull(types.StringType)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}
	r.apply(lb, &plan)

	if len(members) > 0 {
		if err := r.changeMembers(ctx, created.ID, "add-vm", http.MethodPost, members); err != nil {
			resp.Diagnostics.AddError("Unable to add load balancer members", err.Error()+
				"\n\nThe load balancer was created with id "+created.ID+" and is now tracked by Terraform.")
			plan.PrivateIPIDs = types.SetNull(types.StringType)
			resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
			return
		}
	}

	resp.Diagnostics.Append(r.readMembers(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *loadBalancerResource) get(ctx context.Context, id string) (*loadBalancerAPI, error) {
	var lb loadBalancerAPI
	if err := r.client.Do(ctx, http.MethodGet, client.ServiceNetwork, "/v1/load-balancers/rules/"+id, nil, &lb); err != nil {
		return nil, err
	}
	return &lb, nil
}

func (r *loadBalancerResource) waitForActive(ctx context.Context, id string, timeout time.Duration) (*loadBalancerAPI, error) {
	var lb *loadBalancerAPI
	err := pollUntil(ctx, timeout, func() (bool, error) {
		var err error
		lb, err = r.get(ctx, id)
		if err != nil {
			return false, err
		}
		return !isProvisioning(lb.StatusLabel), nil
	})
	if err != nil {
		return nil, fmt.Errorf("waiting for load balancer %s: %w", id, err)
	}
	return lb, nil
}

// changeMembers adds or removes private IPs and waits for the rule to settle:
// the platform refuses the next change ("wait for the current process") until
// then.
func (r *loadBalancerResource) changeMembers(ctx context.Context, id, action, method string, privateIPIDs []string) error {
	err := retryWhileBusy(ctx, 10*time.Minute, func() error {
		return r.client.Do(ctx, method, client.ServiceNetwork, "/v1/load-balancers/rules/"+id+"/"+action,
			map[string]any{"private_ip_id": privateIPIDs}, nil)
	})
	if err != nil {
		return err
	}
	_, err = r.waitForActive(ctx, id, 10*time.Minute)
	return err
}

// readMembers sets private_ip_ids from the rule's member list.
func (r *loadBalancerResource) readMembers(ctx context.Context, m *loadBalancerModel) diag.Diagnostics {
	var diags diag.Diagnostics
	var list struct {
		VMs []struct {
			PrivateIP []struct {
				ID string `json:"id"`
			} `json:"private_ip"`
		} `json:"load_balancer_vms"`
	}
	if err := r.client.Do(ctx, http.MethodGet, client.ServiceNetwork,
		"/v1/load-balancers/rules/"+m.ID.ValueString()+"/vm", nil, &list); err != nil {
		diags.AddError("Unable to read load balancer members", err.Error())
		return diags
	}
	var ids []string
	for _, vm := range list.VMs {
		for _, ip := range vm.PrivateIP {
			if ip.ID != "" {
				ids = append(ids, ip.ID)
			}
		}
	}
	// An unconfigured member set stays null while the rule has no members.
	if len(ids) == 0 && (m.PrivateIPIDs.IsNull() || m.PrivateIPIDs.IsUnknown()) {
		m.PrivateIPIDs = types.SetNull(types.StringType)
		return diags
	}
	sort.Strings(ids)
	elems := make([]attr.Value, len(ids))
	for i, id := range ids {
		elems[i] = types.StringValue(id)
	}
	set, d := types.SetValue(types.StringType, elems)
	diags.Append(d...)
	m.PrivateIPIDs = set
	return diags
}

func (r *loadBalancerResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state loadBalancerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	lb, err := r.get(ctx, state.ID.ValueString())
	if err != nil {
		// Deleted outside Terraform: drop it from state so the next plan recreates it.
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read load balancer", err.Error())
		return
	}

	r.apply(lb, &state)
	resp.Diagnostics.Append(r.readMembers(ctx, &state)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *loadBalancerResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state loadBalancerModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	id := state.ID.ValueString()
	if !plan.Name.Equal(state.Name) || !plan.Algorithm.Equal(state.Algorithm) {
		// The endpoint takes both fields together.
		body := map[string]any{
			"name":      plan.Name.ValueString(),
			"algorithm": loadBalancerAlgorithms[plan.Algorithm.ValueString()],
		}
		err := retryWhileBusy(ctx, 10*time.Minute, func() error {
			return r.client.Do(ctx, http.MethodPatch, client.ServiceNetwork, "/v1/load-balancers/rules/"+id, body, nil)
		})
		if err == nil {
			_, err = r.waitForActive(ctx, id, 10*time.Minute)
		}
		if err != nil {
			resp.Diagnostics.AddError("Unable to update load balancer", err.Error())
			return
		}
	}

	want, diags := setStrings(ctx, plan.PrivateIPIDs)
	resp.Diagnostics.Append(diags...)
	have, diags := setStrings(ctx, state.PrivateIPIDs)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	add, remove := diffStrings(have, want)
	// Remove first: a member moved between rules on the same port must leave
	// the old one before it can join.
	if len(remove) > 0 {
		if err := r.changeMembers(ctx, id, "remove-vm", http.MethodDelete, remove); err != nil {
			resp.Diagnostics.AddError("Unable to remove load balancer members", err.Error())
			return
		}
	}
	if len(add) > 0 {
		if err := r.changeMembers(ctx, id, "add-vm", http.MethodPost, add); err != nil {
			resp.Diagnostics.AddError("Unable to add load balancer members", err.Error())
			return
		}
	}

	lb, err := r.get(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read load balancer after update", err.Error())
		return
	}
	r.apply(lb, &plan)
	resp.Diagnostics.Append(r.readMembers(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *loadBalancerResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state loadBalancerModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Keep a public IP that was passed in (it may serve other rules) and one
	// whose origin is unknown after an import; release one CloudRaya
	// allocated for this rule.
	owned, diags := req.Private.GetKey(ctx, privateKeyOwnsPublicIP)
	resp.Diagnostics.Append(diags...)
	keep := string(owned) != "true"

	err := retryWhileBusy(ctx, 10*time.Minute, func() error {
		return r.client.Do(ctx, http.MethodDelete, client.ServiceNetwork, "/v1/load-balancers/rules/"+state.ID.ValueString(),
			map[string]any{"keep_public_ip": keep}, nil)
	})
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Unable to delete load balancer", err.Error())
		return
	}
}

func (r *loadBalancerResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func (r *loadBalancerResource) apply(lb *loadBalancerAPI, m *loadBalancerModel) {
	m.ID = types.StringValue(lb.ID)
	setIfPresent(&m.ProjectID, lb.ProjectID)
	setIfPresent(&m.RegionID, lb.RegionID)
	setIfPresent(&m.VPCNetworkID, lb.NetworkID)
	setIfPresent(&m.PublicIPID, lb.PublicIPID)
	setIfPresent(&m.Name, lb.Name)
	if lb.Algorithm != nil {
		if name := loadBalancerAlgorithmName(*lb.Algorithm); name != "" {
			m.Algorithm = types.StringValue(name)
		}
	}
	if lb.PublicPort != nil {
		m.PublicPort = types.Int64Value(*lb.PublicPort)
	}
	if lb.PrivatePort != nil {
		m.PrivatePort = types.Int64Value(*lb.PrivatePort)
	}
	if m.ProjectID.IsUnknown() {
		m.ProjectID = types.StringNull()
	}
	if m.PublicIPID.IsUnknown() {
		m.PublicIPID = types.StringNull()
	}
	if lb.PublicIP != nil && lb.PublicIP.Address != "" {
		m.PublicIPAddress = types.StringValue(lb.PublicIP.Address)
	} else if m.PublicIPAddress.IsUnknown() {
		m.PublicIPAddress = types.StringNull()
	}
	m.CreatedAt = stringOrNull(lb.CreatedAt, m.CreatedAt)
}

// setStrings flattens a set of strings; null or unknown yields nil.
func setStrings(ctx context.Context, set types.Set) ([]string, diag.Diagnostics) {
	var diags diag.Diagnostics
	if set.IsNull() || set.IsUnknown() {
		return nil, diags
	}
	var out []string
	diags.Append(set.ElementsAs(ctx, &out, false)...)
	return out, diags
}

// diffStrings returns what to add to have to reach want, and what to remove.
func diffStrings(have, want []string) (add, remove []string) {
	in := func(list []string, s string) bool {
		for _, v := range list {
			if v == s {
				return true
			}
		}
		return false
	}
	for _, w := range want {
		if !in(have, w) {
			add = append(add, w)
		}
	}
	for _, h := range have {
		if !in(want, h) {
			remove = append(remove, h)
		}
	}
	sort.Strings(add)
	sort.Strings(remove)
	return add, remove
}

func keys(m map[string]int64) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// oneOfValidator rejects a string outside a fixed set at plan time, before
// the API turns it into a less specific error.
type oneOfValidator struct{ values []string }

func (v oneOfValidator) Description(context.Context) string {
	return "must be one of: " + strings.Join(v.values, ", ")
}

func (v oneOfValidator) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (v oneOfValidator) ValidateString(ctx context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	got := req.ConfigValue.ValueString()
	for _, want := range v.values {
		if got == want {
			return
		}
	}
	resp.Diagnostics.AddAttributeError(req.Path, "Invalid value",
		fmt.Sprintf("%q %s.", got, v.Description(ctx)))
}

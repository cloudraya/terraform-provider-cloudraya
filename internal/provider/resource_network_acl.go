package provider

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cloudraya/terraform-provider-cloudraya/internal/client"
)

var (
	_ resource.Resource                = (*networkACLResource)(nil)
	_ resource.ResourceWithConfigure   = (*networkACLResource)(nil)
	_ resource.ResourceWithImportState = (*networkACLResource)(nil)
)

func NewNetworkACLResource() resource.Resource { return &networkACLResource{} }

type networkACLResource struct {
	client *client.Client
}

type networkACLModel struct {
	ID    types.String `tfsdk:"id"`
	VPCID types.String `tfsdk:"vpc_id"`
	Name  types.String `tfsdk:"name"`

	// Computed
	CreatedAt types.String `tfsdk:"created_at"`
}

// networkACLAPI mirrors the "data" object of GET /v1/acls/{id}, verified on
// staging (Nov 2026). Create and update answer {"acl_id": "..."} only.
type networkACLAPI struct {
	ID         string              `json:"id"`
	VPCID      *string             `json:"vpc_id"`
	Name       *string             `json:"name"`
	StatusText *string             `json:"status_text"`
	CreatedAt  *string             `json:"created_at"`
	Rules      []networkACLRuleAPI `json:"rules"`
}

func (r *networkACLResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_network_acl"
}

func (r *networkACLResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A network ACL in a CloudRaya VPC. The ACL is created empty; manage its rules " +
			"with `cloudraya_network_acl_rule`, and attach it to a subnet through " +
			"`cloudraya_vpc_network`'s `network_acl_id`.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "ACL identifier.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"vpc_id": schema.StringAttribute{
				MarkdownDescription: "VPC that owns the ACL. Changing this forces a new ACL.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "ACL name. Changing this renames the ACL in place.",
				Required:            true,
			},
			"created_at": schema.StringAttribute{
				MarkdownDescription: "Creation timestamp.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *networkACLResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *networkACLResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan networkACLModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Rules are managed by cloudraya_network_acl_rule, so the ACL starts empty.
	// The API accepts an empty list.
	body := map[string]any{
		"vpc_id": plan.VPCID.ValueString(),
		"name":   plan.Name.ValueString(),
		"rules":  []any{},
	}

	var created struct {
		ACLID string `json:"acl_id"`
	}
	if err := r.client.Do(ctx, http.MethodPost, client.ServiceNetwork, "/v1/acls", body, &created); err != nil {
		resp.Diagnostics.AddError("Unable to create network ACL", err.Error())
		return
	}
	if created.ACLID == "" {
		resp.Diagnostics.AddError("Unable to create network ACL",
			"The API accepted the request but returned no ACL id, so the resource cannot be tracked. "+
				"Check VPC "+plan.VPCID.ValueString()+" in the CloudRaya console for an orphaned ACL named "+
				plan.Name.ValueString()+".")
		return
	}

	// Create is asynchronous ("Processing create Network ACL data..."): rules
	// cannot be added until the ACL reports Active.
	acl, err := r.waitForActive(ctx, created.ACLID, 10*time.Minute)
	if err != nil {
		resp.Diagnostics.AddError("Network ACL did not finish provisioning", err.Error()+
			"\n\nThe ACL was created with id "+created.ACLID+" and is now tracked by Terraform.")
		r.apply(&networkACLAPI{ID: created.ACLID}, &plan)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	r.apply(acl, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *networkACLResource) waitForActive(ctx context.Context, id string, timeout time.Duration) (*networkACLAPI, error) {
	var acl networkACLAPI
	err := pollUntil(ctx, timeout, func() (bool, error) {
		acl = networkACLAPI{}
		if err := r.client.Do(ctx, http.MethodGet, client.ServiceNetwork, "/v1/acls/"+id, nil, &acl); err != nil {
			return false, err
		}
		return !isProvisioning(acl.StatusText), nil
	})
	if err != nil {
		return nil, fmt.Errorf("waiting for network ACL %s: %w", id, err)
	}
	return &acl, nil
}

func (r *networkACLResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state networkACLModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var acl networkACLAPI
	err := r.client.Do(ctx, http.MethodGet, client.ServiceNetwork, "/v1/acls/"+state.ID.ValueString(), nil, &acl)
	if err != nil {
		// Deleted outside Terraform: drop it from state so the next plan recreates it.
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read network ACL", err.Error())
		return
	}

	r.apply(&acl, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *networkACLResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state networkACLModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	id := state.ID.ValueString()
	// vpc_id forces replacement, so a rename is the only change that reaches here.
	if !plan.Name.Equal(state.Name) {
		err := retryWhileBusy(ctx, 5*time.Minute, func() error {
			return r.client.Do(ctx, http.MethodPut, client.ServiceNetwork, "/v1/acls/"+id,
				map[string]any{"name": plan.Name.ValueString()}, nil)
		})
		if err != nil {
			resp.Diagnostics.AddError("Unable to rename network ACL", err.Error())
			return
		}
	}

	acl, err := r.waitForActive(ctx, id, 10*time.Minute)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read network ACL after update", err.Error())
		return
	}
	r.apply(acl, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *networkACLResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state networkACLModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Terraform deletes the ACL's rules first, and each rule delete is
	// asynchronous, so the ACL delete commonly arrives while one is settling.
	err := retryWhileBusy(ctx, 10*time.Minute, func() error {
		return r.client.Do(ctx, http.MethodDelete, client.ServiceNetwork, "/v1/acls/"+state.ID.ValueString(), nil, nil)
	})
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Unable to delete network ACL", err.Error())
		return
	}
}

func (r *networkACLResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func (r *networkACLResource) apply(acl *networkACLAPI, m *networkACLModel) {
	m.ID = types.StringValue(acl.ID)
	setIfPresent(&m.VPCID, acl.VPCID)
	setIfPresent(&m.Name, acl.Name)
	m.CreatedAt = stringOrNull(acl.CreatedAt, m.CreatedAt)
}

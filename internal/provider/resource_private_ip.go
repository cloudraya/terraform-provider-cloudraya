package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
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
	_ resource.Resource                = (*privateIPResource)(nil)
	_ resource.ResourceWithConfigure   = (*privateIPResource)(nil)
	_ resource.ResourceWithImportState = (*privateIPResource)(nil)
)

func NewPrivateIPResource() resource.Resource { return &privateIPResource{} }

type privateIPResource struct {
	client *client.Client
}

type privateIPModel struct {
	ID               types.String `tfsdk:"id"`
	VirtualMachineID types.String `tfsdk:"virtual_machine_id"`
	ProjectID        types.String `tfsdk:"project_id"`

	// Computed
	Address    types.String `tfsdk:"address"`
	PublicIPID types.String `tfsdk:"public_ip_id"`
	RegionID   types.String `tfsdk:"region_id"`
	CreatedAt  types.String `tfsdk:"created_at"`
}

// privateIPAPI mirrors GET /v1/ips/private/{id}, verified on test-v2 (Nov
// 2026). While provisioning, "address" holds the literal "Provisioning".
type privateIPAPI struct {
	ID               string  `json:"id"`
	ProjectID        *string `json:"project_id"`
	RegionID         *string `json:"region_id"`
	VirtualMachineID *string `json:"virtual_machine_id"`
	PublicIPID       *string `json:"public_ip_id"`
	Address          *string `json:"address"`
	IsDefault        int64   `json:"is_default"`
	StatusLabel      *string `json:"status_label"`
	CreatedAt        *string `json:"created_at"`
}

func (r *privateIPResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_private_ip"
}

func (r *privateIPResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "An additional private IP address on a CloudRaya virtual machine, taken " +
			"from the VM's subnet. Give it a public address with `cloudraya_public_ip`, or add it to a " +
			"`cloudraya_load_balancer`. The VM's default private IP is created with the VM and cannot " +
			"be managed here.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Private IP identifier.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"virtual_machine_id": schema.StringAttribute{
				MarkdownDescription: "VM to add the address to. Changing this forces a new address.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"project_id": schema.StringAttribute{
				MarkdownDescription: "Project that owns the address. Defaults to the provider's `project_id`. " +
					"Changing this forces a new address.",
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace(), stringplanmodifier.UseStateForUnknown()},
			},
			"address": schema.StringAttribute{
				MarkdownDescription: "The allocated IPv4 address.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"public_ip_id": schema.StringAttribute{
				MarkdownDescription: "Public IP currently attached to this address, or null.",
				Computed:            true,
			},
			"region_id": schema.StringAttribute{
				MarkdownDescription: "Region of the address.",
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

func (r *privateIPResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *privateIPResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan privateIPModel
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

	var created struct {
		ID string `json:"id"`
	}
	// The VM refuses a second network change while one is in flight, which
	// is the normal case when several addresses are created in one apply.
	err := retryWhileBusy(ctx, 10*time.Minute, func() error {
		return r.client.Do(ctx, http.MethodPost, client.ServiceNetwork, "/v1/ips/private",
			map[string]any{"project_id": projectID, "virtual_machine_id": plan.VirtualMachineID.ValueString()}, &created)
	})
	if err != nil {
		resp.Diagnostics.AddError("Unable to acquire private IP", err.Error())
		return
	}
	if created.ID == "" {
		resp.Diagnostics.AddError("Unable to acquire private IP",
			"The API accepted the request but returned no private IP id, so the resource cannot be tracked. "+
				"Check VM "+plan.VirtualMachineID.ValueString()+" in the CloudRaya console for an orphaned address.")
		return
	}
	plan.ProjectID = types.StringValue(projectID)

	ip, err := waitForPrivateIP(ctx, r.client, created.ID, projectID, 10*time.Minute)
	if err != nil {
		resp.Diagnostics.AddError("Private IP did not finish provisioning", err.Error()+
			"\n\nThe address was acquired with id "+created.ID+" and is now tracked by Terraform.")
		r.apply(&privateIPAPI{ID: created.ID}, &plan)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	r.apply(ip, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func getPrivateIP(ctx context.Context, c *client.Client, id, projectID string) (*privateIPAPI, error) {
	var ip privateIPAPI
	endpoint := "/v1/ips/private/" + id
	if projectID != "" {
		endpoint += "?" + url.Values{"project_id": {projectID}}.Encode()
	}
	if err := c.Do(ctx, http.MethodGet, client.ServiceNetwork, endpoint, nil, &ip); err != nil {
		return nil, err
	}
	return &ip, nil
}

// waitForPrivateIP polls until the address leaves its provisioning state. Until
// then the API reports the placeholder "Provisioning" as the address.
func waitForPrivateIP(ctx context.Context, c *client.Client, id, projectID string, timeout time.Duration) (*privateIPAPI, error) {
	var ip *privateIPAPI
	err := pollUntil(ctx, timeout, func() (bool, error) {
		var err error
		ip, err = getPrivateIP(ctx, c, id, projectID)
		if err != nil {
			return false, err
		}
		return !isProvisioning(ip.StatusLabel), nil
	})
	if err != nil {
		return nil, fmt.Errorf("waiting for private IP %s: %w", id, err)
	}
	return ip, nil
}

func (r *privateIPResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state privateIPModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ip, err := getPrivateIP(ctx, r.client, state.ID.ValueString(), optionalString(state.ProjectID))
	if err != nil {
		// Released outside Terraform, or its VM was destroyed.
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read private IP", err.Error())
		return
	}

	r.apply(ip, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update is never reached with a real change: every configurable attribute
// forces replacement.
func (r *privateIPResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Private IPs cannot be updated in place",
		"Every configurable attribute is marked RequiresReplace, so Terraform should never call Update. "+
			"Reaching this point indicates a provider bug. Please report it.")
}

func (r *privateIPResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state privateIPModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	endpoint := "/v1/ips/private/" + state.ID.ValueString()
	if p := optionalString(state.ProjectID); p != "" {
		endpoint += "?" + url.Values{"project_id": {p}}.Encode()
	}
	// A public IP detached just before is still settling ("Detaching") on the
	// platform side; release is refused until it has.
	err := retryWhileBusy(ctx, 10*time.Minute, func() error {
		return r.client.Do(ctx, http.MethodDelete, client.ServiceNetwork, endpoint, nil, nil)
	})
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Unable to release private IP", err.Error())
		return
	}
}

func (r *privateIPResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func (r *privateIPResource) apply(ip *privateIPAPI, m *privateIPModel) {
	m.ID = types.StringValue(ip.ID)
	setIfPresent(&m.VirtualMachineID, ip.VirtualMachineID)
	setIfPresent(&m.ProjectID, ip.ProjectID)
	if m.ProjectID.IsUnknown() {
		m.ProjectID = types.StringNull()
	}
	if ip.Address != nil && !isProvisioning(ip.Address) {
		m.Address = nullableString(ip.Address)
	} else if m.Address.IsUnknown() {
		m.Address = types.StringNull()
	}
	m.PublicIPID = nullableString(ip.PublicIPID)
	m.RegionID = stringOrNull(ip.RegionID, m.RegionID)
	m.CreatedAt = stringOrNull(ip.CreatedAt, m.CreatedAt)
}

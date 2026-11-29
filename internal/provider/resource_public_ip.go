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
	_ resource.Resource                = (*publicIPResource)(nil)
	_ resource.ResourceWithConfigure   = (*publicIPResource)(nil)
	_ resource.ResourceWithImportState = (*publicIPResource)(nil)
)

func NewPublicIPResource() resource.Resource { return &publicIPResource{} }

type publicIPResource struct {
	client *client.Client
}

type publicIPModel struct {
	ID               types.String `tfsdk:"id"`
	VPCID            types.String `tfsdk:"vpc_id"`
	VirtualMachineID types.String `tfsdk:"virtual_machine_id"`
	PrivateIPID      types.String `tfsdk:"private_ip_id"`
	ProjectID        types.String `tfsdk:"project_id"`

	// Computed
	Address   types.String `tfsdk:"address"`
	RegionID  types.String `tfsdk:"region_id"`
	CreatedAt types.String `tfsdk:"created_at"`
}

// publicIPAPI mirrors GET /v1/ips/public/{id}, verified on test-v2 (Nov 2026).
// The status label is nested under "status_object"; the spec's flat
// "status_label" is kept as a fallback.
type publicIPAPI struct {
	ID           string  `json:"id"`
	ProjectID    *string `json:"project_id"`
	RegionID     *string `json:"region_id"`
	VPCID        *string `json:"vpc_id"`
	ResourceType *string `json:"resource_type"`
	ResourceID   *string `json:"resource_id"`
	Address      *string `json:"address"`
	CreatedAt    *string `json:"created_at"`
	StatusLabel  *string `json:"status_label"`
	StatusObject *struct {
		Label string `json:"label"`
	} `json:"status_object"`
}

func (p *publicIPAPI) status() *string {
	if p.StatusObject != nil && p.StatusObject.Label != "" {
		return &p.StatusObject.Label
	}
	return p.StatusLabel
}

// privateKeyOwnsPrivateIP marks, in the resource's private state, that the
// private IP was acquired by this resource (no private_ip_id was configured)
// and must therefore be released with it.
const privateKeyOwnsPrivateIP = "owns_private_ip"

func (r *publicIPResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_public_ip"
}

func (r *publicIPResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A public IPv4 address, statically NATed to a private IP of a CloudRaya " +
			"virtual machine. CloudRaya acquires and attaches the address in one step, so it always " +
			"belongs to a VM; every attribute forces a new address.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Public IP identifier.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"vpc_id": schema.StringAttribute{
				MarkdownDescription: "VPC of the VM. Changing this forces a new address.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"virtual_machine_id": schema.StringAttribute{
				MarkdownDescription: "VM to attach the address to. Changing this forces a new address.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"private_ip_id": schema.StringAttribute{
				MarkdownDescription: "Private IP of the VM to NAT the address to, such as a " +
					"`cloudraya_private_ip`. When omitted, CloudRaya acquires a new private IP on the VM " +
					"for it, and destroying this resource releases that private IP too. Changing this " +
					"forces a new address.",
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace(), stringplanmodifier.UseStateForUnknown()},
			},
			"project_id": schema.StringAttribute{
				MarkdownDescription: "Project that owns the address. Defaults to the provider's `project_id`. " +
					"Changing this forces a new address.",
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace(), stringplanmodifier.UseStateForUnknown()},
			},
			"address": schema.StringAttribute{
				MarkdownDescription: "The public IPv4 address.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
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

func (r *publicIPResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *publicIPResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan publicIPModel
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

	privateIPID := optionalString(plan.PrivateIPID)
	body := map[string]any{
		"project_id":         projectID,
		"vpc_id":             plan.VPCID.ValueString(),
		"virtual_machine_id": plan.VirtualMachineID.ValueString(),
	}
	if privateIPID != "" {
		body["private_ip_id"] = privateIPID
	}

	// The spec documents {"id"}; the live API answers with both halves of the
	// pair it attached.
	var created struct {
		PublicIPID  string `json:"public_ip_id"`
		PrivateIPID string `json:"private_ip_id"`
	}
	err := retryWhileBusy(ctx, 10*time.Minute, func() error {
		return r.client.Do(ctx, http.MethodPost, client.ServiceNetwork, "/v1/ips/public", body, &created)
	})
	if err != nil {
		resp.Diagnostics.AddError("Unable to acquire public IP", err.Error())
		return
	}
	if created.PublicIPID == "" {
		resp.Diagnostics.AddError("Unable to acquire public IP",
			"The API accepted the request but returned no public IP id, so the resource cannot be tracked. "+
				"Check VM "+plan.VirtualMachineID.ValueString()+" in the CloudRaya console for an orphaned address.")
		return
	}

	owns := privateIPID == ""
	resp.Diagnostics.Append(resp.Private.SetKey(ctx, privateKeyOwnsPrivateIP, []byte(fmt.Sprintf("%t", owns)))...)
	if privateIPID == "" {
		privateIPID = created.PrivateIPID
	}
	plan.ProjectID = types.StringValue(projectID)
	plan.PrivateIPID = stringOrNullValue(privateIPID)

	ip, err := r.waitForActive(ctx, created.PublicIPID, 10*time.Minute)
	if err != nil {
		resp.Diagnostics.AddError("Public IP did not finish attaching", err.Error()+
			"\n\nThe address was acquired with id "+created.PublicIPID+" and is now tracked by Terraform.")
		r.apply(&publicIPAPI{ID: created.PublicIPID}, &plan)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	r.apply(ip, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *publicIPResource) get(ctx context.Context, id string) (*publicIPAPI, error) {
	var ip publicIPAPI
	if err := r.client.Do(ctx, http.MethodGet, client.ServiceNetwork, "/v1/ips/public/"+id, nil, &ip); err != nil {
		return nil, err
	}
	return &ip, nil
}

func (r *publicIPResource) waitForActive(ctx context.Context, id string, timeout time.Duration) (*publicIPAPI, error) {
	var ip *publicIPAPI
	err := pollUntil(ctx, timeout, func() (bool, error) {
		var err error
		ip, err = r.get(ctx, id)
		if err != nil {
			return false, err
		}
		return !isProvisioning(ip.status()), nil
	})
	if err != nil {
		return nil, fmt.Errorf("waiting for public IP %s: %w", id, err)
	}
	return ip, nil
}

func (r *publicIPResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state publicIPModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	ip, err := r.get(ctx, state.ID.ValueString())
	if err != nil {
		// Released outside Terraform.
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read public IP", err.Error())
		return
	}

	r.apply(ip, &state)
	// Only the create call names the private IP. After an import, find it on
	// the VM by the public IP it carries.
	if state.PrivateIPID.IsNull() && !state.VirtualMachineID.IsNull() {
		if id, err := r.findPrivateIP(ctx, state.VirtualMachineID.ValueString(), ip.ID, optionalString(state.ProjectID)); err != nil {
			resp.Diagnostics.AddWarning("Could not recover the public IP's private IP", err.Error()+
				"\n\nprivate_ip_id stays unset.")
		} else {
			state.PrivateIPID = stringOrNullValue(id)
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *publicIPResource) findPrivateIP(ctx context.Context, vmID, publicIPID, projectID string) (string, error) {
	var list struct {
		PrivateIPs []struct {
			ID         string  `json:"id"`
			PublicIPID *string `json:"public_ip_id"`
		} `json:"private_ips"`
	}
	q := url.Values{"virtual_machine_id": {vmID}}
	if projectID != "" {
		q.Set("project_id", projectID)
	}
	if err := r.client.Do(ctx, http.MethodGet, client.ServiceNetwork, "/v1/ips/private?"+q.Encode(), nil, &list); err != nil {
		return "", fmt.Errorf("listing the VM's private IPs: %w", err)
	}
	for _, p := range list.PrivateIPs {
		if p.PublicIPID != nil && *p.PublicIPID == publicIPID {
			return p.ID, nil
		}
	}
	return "", nil
}

// Update is never reached with a real change: every configurable attribute
// forces replacement.
func (r *publicIPResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Public IPs cannot be updated in place",
		"Every configurable attribute is marked RequiresReplace, so Terraform should never call Update. "+
			"Reaching this point indicates a provider bug. Please report it.")
}

func (r *publicIPResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state publicIPModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Release the private IP only if this resource acquired it. An imported
	// address has no record of that, so its private IP is kept.
	owned, diags := req.Private.GetKey(ctx, privateKeyOwnsPrivateIP)
	resp.Diagnostics.Append(diags...)
	ownsPrivate := string(owned) == "true"

	id := state.ID.ValueString()
	privateIPID := optionalString(state.PrivateIPID)

	var err error
	if privateIPID != "" {
		// Detaching with keep_public=false releases the public address as well;
		// a public IP attached to a VM cannot be released directly.
		body := map[string]any{
			"project_id":    optionalString(state.ProjectID),
			"public_ip_id":  id,
			"private_ip_id": privateIPID,
			"keep_public":   false,
			"keep_private":  !ownsPrivate,
		}
		err = retryWhileBusy(ctx, 10*time.Minute, func() error {
			return r.client.Do(ctx, http.MethodDelete, client.ServiceNetwork, "/v1/ips/detach", body, nil)
		})
	} else {
		endpoint := "/v1/ips/public/" + id
		if p := optionalString(state.ProjectID); p != "" {
			endpoint += "?" + url.Values{"project_id": {p}}.Encode()
		}
		err = retryWhileBusy(ctx, 10*time.Minute, func() error {
			return r.client.Do(ctx, http.MethodDelete, client.ServiceNetwork, endpoint, nil, nil)
		})
	}
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Unable to release public IP", err.Error())
		return
	}

	// Releasing an owned private IP finishes asynchronously; wait so that a
	// VM destroyed next in the same apply does not collide with it.
	if ownsPrivate && privateIPID != "" {
		err := pollUntil(ctx, 10*time.Minute, func() (bool, error) {
			_, err := getPrivateIP(ctx, r.client, privateIPID, optionalString(state.ProjectID))
			if client.IsNotFound(err) {
				return true, nil
			}
			return false, err
		})
		if err != nil {
			resp.Diagnostics.AddWarning("Private IP release not confirmed",
				"The public IP was released, but private IP "+privateIPID+" was still present: "+err.Error())
		}
	}
}

func (r *publicIPResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func (r *publicIPResource) apply(ip *publicIPAPI, m *publicIPModel) {
	m.ID = types.StringValue(ip.ID)
	setIfPresent(&m.VPCID, ip.VPCID)
	setIfPresent(&m.ProjectID, ip.ProjectID)
	if ip.ResourceType != nil && *ip.ResourceType == "vm" {
		setIfPresent(&m.VirtualMachineID, ip.ResourceID)
	}
	if m.ProjectID.IsUnknown() {
		m.ProjectID = types.StringNull()
	}
	if m.PrivateIPID.IsUnknown() {
		m.PrivateIPID = types.StringNull()
	}
	m.Address = stringOrNull(ip.Address, m.Address)
	m.RegionID = stringOrNull(ip.RegionID, m.RegionID)
	m.CreatedAt = stringOrNull(ip.CreatedAt, m.CreatedAt)
}

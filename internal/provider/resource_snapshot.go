package provider

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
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
	_ resource.Resource                = (*snapshotResource)(nil)
	_ resource.ResourceWithConfigure   = (*snapshotResource)(nil)
	_ resource.ResourceWithImportState = (*snapshotResource)(nil)
)

func NewSnapshotResource() resource.Resource { return &snapshotResource{} }

type snapshotResource struct {
	client *client.Client
}

type snapshotModel struct {
	ID        types.String `tfsdk:"id"`
	Name      types.String `tfsdk:"name"`
	VolumeID  types.String `tfsdk:"volume_id"`
	ProductID types.String `tfsdk:"product_id"`
	ProjectID types.String `tfsdk:"project_id"`

	// Computed
	RegionID       types.String  `tfsdk:"region_id"`
	VirtualSizeGB  types.Float64 `tfsdk:"virtual_size_gb"`
	PhysicalSizeGB types.Float64 `tfsdk:"physical_size_gb"`
	CreatedAt      types.String  `tfsdk:"created_at"`
}

// snapshotAPI mirrors GET /v1/snapshots/{id} on the storage service — an
// endpoint the spec does not list, verified on test-v2 (Nov 2026). Sizes are
// decimal strings ("10.000") and stay null until the snapshot is taken.
type snapshotAPI struct {
	ID             string      `json:"id"`
	Name           *string     `json:"name"`
	VolumeID       *string     `json:"volume_id"`
	ProductID      *string     `json:"product_id"`
	ProjectID      *string     `json:"project_id"`
	RegionID       *string     `json:"region_id"`
	VirtualSizeGB  *flexString `json:"virtual_size_gb"`
	PhysicalSizeGB *flexString `json:"physical_size_gb"`
	CreatedAt      *string     `json:"created_at"`
	ActionMessage  *string     `json:"action_message"`
	Status         *struct {
		Label string `json:"label"`
	} `json:"status"`
}

func (s *snapshotAPI) statusLabel() *string {
	if s.Status == nil {
		return nil
	}
	return &s.Status.Label
}

func (r *snapshotResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_snapshot"
}

func (r *snapshotResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A point-in-time snapshot of a CloudRaya volume — a VM's root disk or an " +
			"attached `cloudraya_vm_storage`. A data disk must be attached to a VM to be snapshotted. " +
			"The API has no update call, so every attribute forces a new snapshot.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Snapshot identifier.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Snapshot name. Changing this forces a new snapshot.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"volume_id": schema.StringAttribute{
				MarkdownDescription: "Volume to snapshot. Changing this forces a new snapshot.",
				Required:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"product_id": schema.StringAttribute{
				MarkdownDescription: "Snapshot storage package, for example from the " +
					"`cloudraya_snapshot_package` data source. Changing this forces a new snapshot.",
				Required:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
			},
			"project_id": schema.StringAttribute{
				MarkdownDescription: "Project that owns the snapshot. Defaults to the provider's `project_id`. " +
					"Changing this forces a new snapshot.",
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace(), stringplanmodifier.UseStateForUnknown()},
			},
			"region_id": schema.StringAttribute{
				MarkdownDescription: "Region of the snapshot.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"virtual_size_gb": schema.Float64Attribute{
				MarkdownDescription: "Size of the snapshotted volume, in GB.",
				Computed:            true,
			},
			"physical_size_gb": schema.Float64Attribute{
				MarkdownDescription: "Storage the snapshot occupies, in GB.",
				Computed:            true,
			},
			"created_at": schema.StringAttribute{
				MarkdownDescription: "Creation timestamp.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *snapshotResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *snapshotResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan snapshotModel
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

	body := map[string]any{
		"name":       plan.Name.ValueString(),
		"volume_id":  plan.VolumeID.ValueString(),
		"product_id": plan.ProductID.ValueString(),
		"project_id": projectID,
	}
	var created struct {
		ID string `json:"id"`
	}
	// A volume takes one snapshot at a time.
	err := retryWhileBusy(ctx, 30*time.Minute, func() error {
		return r.client.Do(ctx, http.MethodPost, client.ServiceStorage, "/v1/snapshots", body, &created)
	})
	if err != nil {
		resp.Diagnostics.AddError("Unable to create snapshot", err.Error())
		return
	}
	if created.ID == "" {
		resp.Diagnostics.AddError("Unable to create snapshot",
			"The API accepted the request but returned no snapshot id, so the resource cannot be tracked. "+
				"Check the CloudRaya console for an orphaned snapshot named "+plan.Name.ValueString()+".")
		return
	}
	plan.ProjectID = types.StringValue(projectID)

	// "Snapshot creation is in progress": the snapshot cannot be reverted to or
	// deleted until it is taken, which on a large disk can take a while.
	snap, err := r.waitForActive(ctx, created.ID, 60*time.Minute)
	if err != nil {
		resp.Diagnostics.AddError("Snapshot did not finish", err.Error()+
			"\n\nThe snapshot was created with id "+created.ID+" and is now tracked by Terraform.")
		r.apply(&snapshotAPI{ID: created.ID}, &plan)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	r.apply(snap, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *snapshotResource) get(ctx context.Context, id string) (*snapshotAPI, error) {
	var snap snapshotAPI
	if err := r.client.Do(ctx, http.MethodGet, client.ServiceStorage, "/v1/snapshots/"+id, nil, &snap); err != nil {
		return nil, err
	}
	return &snap, nil
}

func (r *snapshotResource) waitForActive(ctx context.Context, id string, timeout time.Duration) (*snapshotAPI, error) {
	var snap *snapshotAPI
	err := pollUntil(ctx, timeout, func() (bool, error) {
		var err error
		snap, err = r.get(ctx, id)
		if err != nil {
			return false, err
		}
		return !isProvisioning(snap.statusLabel()), nil
	})
	if err != nil {
		return nil, fmt.Errorf("waiting for snapshot %s: %w", id, err)
	}
	return snap, nil
}

func (r *snapshotResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state snapshotModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	snap, err := r.get(ctx, state.ID.ValueString())
	if err != nil {
		// Deleted outside Terraform, or pruned by a backup schedule's retention.
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read snapshot", err.Error())
		return
	}

	r.apply(snap, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update is never reached with a real change: every configurable attribute
// forces replacement.
func (r *snapshotResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Snapshots cannot be updated in place",
		"Every configurable attribute is marked RequiresReplace, so Terraform should never call Update. "+
			"Reaching this point indicates a provider bug. Please report it.")
}

func (r *snapshotResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state snapshotModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := retryWhileBusy(ctx, 10*time.Minute, func() error {
		return r.client.Do(ctx, http.MethodDelete, client.ServiceStorage, "/v1/snapshots/"+state.ID.ValueString(), nil, nil)
	})
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Unable to delete snapshot", err.Error())
		return
	}
}

func (r *snapshotResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func (r *snapshotResource) apply(s *snapshotAPI, m *snapshotModel) {
	m.ID = types.StringValue(s.ID)
	setIfPresent(&m.Name, s.Name)
	setIfPresent(&m.VolumeID, s.VolumeID)
	setIfPresent(&m.ProductID, s.ProductID)
	setIfPresent(&m.ProjectID, s.ProjectID)
	if m.ProjectID.IsUnknown() {
		m.ProjectID = types.StringNull()
	}
	m.RegionID = stringOrNull(s.RegionID, m.RegionID)
	m.VirtualSizeGB = gbOrNull(s.VirtualSizeGB)
	m.PhysicalSizeGB = gbOrNull(s.PhysicalSizeGB)
	m.CreatedAt = stringOrNull(s.CreatedAt, m.CreatedAt)
}

// gbOrNull parses a decimal size such as "10.000". Absent or unparseable
// becomes null rather than a misleading zero.
func gbOrNull(v *flexString) types.Float64 {
	if v == nil || v.Value == "" {
		return types.Float64Null()
	}
	f, err := strconv.ParseFloat(v.Value, 64)
	if err != nil {
		return types.Float64Null()
	}
	return types.Float64Value(f)
}

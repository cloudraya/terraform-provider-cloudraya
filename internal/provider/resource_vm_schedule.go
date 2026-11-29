package provider

import (
	"context"
	"fmt"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cloudraya/terraform-provider-cloudraya/internal/client"
)

var (
	_ resource.Resource                   = (*vmScheduleResource)(nil)
	_ resource.ResourceWithConfigure      = (*vmScheduleResource)(nil)
	_ resource.ResourceWithImportState    = (*vmScheduleResource)(nil)
	_ resource.ResourceWithValidateConfig = (*vmScheduleResource)(nil)
)

func NewVMScheduleResource() resource.Resource { return &vmScheduleResource{} }

type vmScheduleResource struct {
	client *client.Client
}

type vmScheduleModel struct {
	ID               types.String `tfsdk:"id"`
	VirtualMachineID types.String `tfsdk:"virtual_machine_id"`
	Day              types.String `tfsdk:"day"`
	Time             types.String `tfsdk:"time"`
	Action           types.String `tfsdk:"action"`

	// Computed
	Timezone  types.String `tfsdk:"timezone"`
	CreatedAt types.String `tfsdk:"created_at"`
}

// vmScheduleAPI mirrors one entry of GET /v1/virtual-machines/{id}/schedules,
// verified on test-v2 (Nov 2026). There is no single-schedule GET.
type vmScheduleAPI struct {
	ID        string  `json:"id"`
	Day       *string `json:"day"`
	Hour      *string `json:"hour"`
	Action    *string `json:"action"`
	Timezone  *string `json:"timezone"`
	CreatedAt *string `json:"created_at"`
}

func (r *vmScheduleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_vm_schedule"
}

func (r *vmScheduleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "A weekly power schedule entry that starts or stops a CloudRaya virtual " +
			"machine. Times are in the platform's timezone (see `timezone`). CloudRaya allows a limited " +
			"number of starts and stops per day per VM, and one entry per day and time. The API has no " +
			"update call, so every attribute forces a new entry.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Schedule entry identifier.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"virtual_machine_id": schema.StringAttribute{
				MarkdownDescription: "VM to start or stop. Changing this forces a new entry.",
				Required:            true,
				PlanModifiers:       replace,
			},
			"day": schema.StringAttribute{
				MarkdownDescription: "Capitalised weekday, for example `Monday`. Changing this forces a new entry.",
				Required:            true,
				PlanModifiers:       replace,
				Validators: []validator.String{oneOfValidator{[]string{
					"Friday", "Monday", "Saturday", "Sunday", "Thursday", "Tuesday", "Wednesday",
				}}},
			},
			"time": schema.StringAttribute{
				MarkdownDescription: "Time of day, `HH:MM` in 24-hour form. Changing this forces a new entry.",
				Required:            true,
				PlanModifiers:       replace,
			},
			"action": schema.StringAttribute{
				MarkdownDescription: "`start` or `stop`. Changing this forces a new entry.",
				Required:            true,
				PlanModifiers:       replace,
				Validators:          []validator.String{oneOfValidator{[]string{"start", "stop"}}},
			},
			"timezone": schema.StringAttribute{
				MarkdownDescription: "Timezone the platform evaluates `time` in, for example `Asia/Jakarta`.",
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

func (r *vmScheduleResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var t types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("time"), &t)...)
	if !t.IsNull() && !t.IsUnknown() && !validClock(t.ValueString()) {
		resp.Diagnostics.AddAttributeError(path.Root("time"), "Invalid time",
			fmt.Sprintf("`time` must be HH:MM in 24-hour form, for example \"07:30\"; got %q.", t.ValueString()))
	}
}

func (r *vmScheduleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *vmScheduleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan vmScheduleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	vmID := plan.VirtualMachineID.ValueString()
	body := map[string]any{
		"day":    plan.Day.ValueString(),
		"hour":   plan.Time.ValueString(),
		"action": plan.Action.ValueString(),
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := r.client.Do(ctx, http.MethodPost, client.ServiceVM, "/v1/virtual-machines/"+vmID+"/schedules", body, &created); err != nil {
		resp.Diagnostics.AddError("Unable to create VM schedule", err.Error())
		return
	}
	if created.ID == "" {
		resp.Diagnostics.AddError("Unable to create VM schedule",
			"The API accepted the request but returned no schedule id, so the resource cannot be tracked. "+
				"Check VM "+vmID+" in the CloudRaya console for an orphaned schedule.")
		return
	}
	plan.ID = types.StringValue(created.ID)

	s, err := r.find(ctx, vmID, created.ID)
	if err != nil || s == nil {
		if err == nil {
			err = fmt.Errorf("schedule %s is not listed on VM %s", created.ID, vmID)
		}
		resp.Diagnostics.AddError("Unable to read VM schedule after create", err.Error())
		plan.Timezone, plan.CreatedAt = types.StringNull(), types.StringNull()
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}
	r.apply(s, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// find returns the schedule entry, or nil when the VM exists but the entry
// does not. The list carries the timezone once, at the top level.
func (r *vmScheduleResource) find(ctx context.Context, vmID, id string) (*vmScheduleAPI, error) {
	var list struct {
		Schedules []vmScheduleAPI `json:"schedules"`
		Timezone  *string         `json:"timezone"`
	}
	if err := r.client.Do(ctx, http.MethodGet, client.ServiceVM, "/v1/virtual-machines/"+vmID+"/schedules", nil, &list); err != nil {
		return nil, err
	}
	for i := range list.Schedules {
		if list.Schedules[i].ID == id {
			s := list.Schedules[i]
			if s.Timezone == nil {
				s.Timezone = list.Timezone
			}
			return &s, nil
		}
	}
	return nil, nil
}

func (r *vmScheduleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state vmScheduleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	s, err := r.find(ctx, state.VirtualMachineID.ValueString(), state.ID.ValueString())
	if err != nil {
		// The VM is gone, taking its schedule with it.
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read VM schedule", err.Error())
		return
	}
	if s == nil {
		resp.State.RemoveResource(ctx)
		return
	}

	r.apply(s, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

// Update is never reached with a real change: every configurable attribute
// forces replacement.
func (r *vmScheduleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("VM schedules cannot be updated in place",
		"Every configurable attribute is marked RequiresReplace, so Terraform should never call Update. "+
			"Reaching this point indicates a provider bug. Please report it.")
}

func (r *vmScheduleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state vmScheduleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.client.Do(ctx, http.MethodDelete, client.ServiceVM,
		"/v1/virtual-machines/"+state.VirtualMachineID.ValueString()+"/schedules/"+state.ID.ValueString(), nil, nil)
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Unable to delete VM schedule", err.Error())
		return
	}
}

// ImportState takes "vm_id/schedule_id": schedules are only listed per VM.
func (r *vmScheduleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	vmID, id, err := splitImportID(req.ID, "vm_id/schedule_id")
	if err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("virtual_machine_id"), vmID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), id)...)
}

func (r *vmScheduleResource) apply(s *vmScheduleAPI, m *vmScheduleModel) {
	m.ID = types.StringValue(s.ID)
	setIfPresent(&m.Day, s.Day)
	setIfPresent(&m.Time, s.Hour)
	setIfPresent(&m.Action, s.Action)
	m.Timezone = stringOrNull(s.Timezone, m.Timezone)
	m.CreatedAt = stringOrNull(s.CreatedAt, m.CreatedAt)
}

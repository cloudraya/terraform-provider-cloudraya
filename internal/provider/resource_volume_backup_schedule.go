package provider

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cloudraya/terraform-provider-cloudraya/internal/client"
)

var (
	_ resource.Resource                   = (*volumeBackupScheduleResource)(nil)
	_ resource.ResourceWithConfigure      = (*volumeBackupScheduleResource)(nil)
	_ resource.ResourceWithImportState    = (*volumeBackupScheduleResource)(nil)
	_ resource.ResourceWithValidateConfig = (*volumeBackupScheduleResource)(nil)
)

func NewVolumeBackupScheduleResource() resource.Resource { return &volumeBackupScheduleResource{} }

type volumeBackupScheduleResource struct {
	client *client.Client
}

type volumeBackupScheduleModel struct {
	ID         types.String `tfsdk:"id"`
	VolumeID   types.String `tfsdk:"volume_id"`
	Frequency  types.String `tfsdk:"frequency"`
	Retention  types.Int64  `tfsdk:"retention"`
	Time       types.String `tfsdk:"time"`
	DayOfWeek  types.String `tfsdk:"day_of_week"`
	DayOfMonth types.Int64  `tfsdk:"day_of_month"`
	Enabled    types.Bool   `tfsdk:"enabled"`

	// Computed
	CreatedAt types.String `tfsdk:"created_at"`
}

// volumeBackupScheduleAPI mirrors GET /v1/volumes/{volume_id}/schedule-backup
// on the storage service, verified on test-v2 (Nov 2026). A volume has at most
// one schedule, and the endpoint answers "data": null when it has none.
type volumeBackupScheduleAPI struct {
	ID        string      `json:"id"`
	Frequency *string     `json:"frequency"`
	Retention *flexString `json:"retention"`
	IsActive  *int64      `json:"is_active"`
	CreatedAt *string     `json:"created_at"`
	Schedules *struct {
		Time      *string     `json:"time"`
		DayOfWeek *string     `json:"day_of_week"`
		Day       *flexString `json:"day"`
	} `json:"schedules"`
}

func (r *volumeBackupScheduleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_volume_backup_schedule"
}

func (r *volumeBackupScheduleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		MarkdownDescription: "An automatic snapshot schedule for a CloudRaya volume. A volume has at most " +
			"one. The API can only pause and resume a schedule, so `enabled` updates in place and every " +
			"other attribute forces a new schedule.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Schedule identifier.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"volume_id": schema.StringAttribute{
				MarkdownDescription: "Volume to back up: a VM's root disk or a `cloudraya_vm_storage`. " +
					"Changing this forces a new schedule.",
				Required:      true,
				PlanModifiers: replace,
			},
			"frequency": schema.StringAttribute{
				MarkdownDescription: "`daily`, `weekly` or `monthly`. Changing this forces a new schedule.",
				Required:            true,
				PlanModifiers:       replace,
				Validators:          []validator.String{oneOfValidator{[]string{"daily", "monthly", "weekly"}}},
			},
			"retention": schema.Int64Attribute{
				MarkdownDescription: "Number of scheduled snapshots to keep, 1 to 4. Changing this forces a new schedule.",
				Required:            true,
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"time": schema.StringAttribute{
				MarkdownDescription: "Time of day to take the snapshot, `HH:MM` in 24-hour form. " +
					"Changing this forces a new schedule.",
				Required:      true,
				PlanModifiers: replace,
			},
			"day_of_week": schema.StringAttribute{
				MarkdownDescription: "Lower-case weekday, for example `sunday`. Required when `frequency` " +
					"is `weekly`, and not allowed otherwise. Changing this forces a new schedule.",
				Optional:      true,
				PlanModifiers: replace,
				Validators: []validator.String{oneOfValidator{[]string{
					"friday", "monday", "saturday", "sunday", "thursday", "tuesday", "wednesday",
				}}},
			},
			"day_of_month": schema.Int64Attribute{
				MarkdownDescription: "Day of the month. Required when `frequency` is `monthly`, and not " +
					"allowed otherwise. Changing this forces a new schedule.",
				Optional:      true,
				PlanModifiers: []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"enabled": schema.BoolAttribute{
				MarkdownDescription: "Whether the schedule runs. Defaults to `true`. Changing this pauses " +
					"or resumes the schedule in place.",
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(true),
			},
			"created_at": schema.StringAttribute{
				MarkdownDescription: "Creation timestamp.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

// ValidateConfig catches the frequency-dependent fields at plan time.
func (r *volumeBackupScheduleResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg volumeBackupScheduleModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() || cfg.Frequency.IsUnknown() {
		return
	}
	freq := cfg.Frequency.ValueString()
	check := func(attr string, set, unknown, wanted bool) {
		switch {
		case unknown:
		case wanted && !set:
			resp.Diagnostics.AddAttributeError(path.Root(attr), "Missing attribute",
				fmt.Sprintf("`%s` is required when `frequency` is %q.", attr, freq))
		case !wanted && set:
			resp.Diagnostics.AddAttributeError(path.Root(attr), "Unexpected attribute",
				fmt.Sprintf("`%s` is only used when `frequency` is %q.", attr, map[string]string{
					"day_of_week": "weekly", "day_of_month": "monthly",
				}[attr]))
		}
	}
	check("day_of_week", !cfg.DayOfWeek.IsNull(), cfg.DayOfWeek.IsUnknown(), freq == "weekly")
	check("day_of_month", !cfg.DayOfMonth.IsNull(), cfg.DayOfMonth.IsUnknown(), freq == "monthly")

	if !cfg.Retention.IsNull() && !cfg.Retention.IsUnknown() {
		if n := cfg.Retention.ValueInt64(); n < 1 || n > 4 {
			resp.Diagnostics.AddAttributeError(path.Root("retention"), "Invalid retention",
				fmt.Sprintf("`retention` must be between 1 and 4, got %d.", n))
		}
	}
	if !cfg.Time.IsNull() && !cfg.Time.IsUnknown() && !validClock(cfg.Time.ValueString()) {
		resp.Diagnostics.AddAttributeError(path.Root("time"), "Invalid time",
			fmt.Sprintf("`time` must be HH:MM in 24-hour form, for example \"03:00\"; got %q.", cfg.Time.ValueString()))
	}
}

// validClock reports whether s is a zero-padded 24-hour HH:MM, the only form
// the API accepts (Laravel's date_format:H:i).
func validClock(s string) bool {
	h, m, ok := strings.Cut(s, ":")
	if !ok || len(h) != 2 || len(m) != 2 {
		return false
	}
	hh, err1 := strconv.Atoi(h)
	mm, err2 := strconv.Atoi(m)
	return err1 == nil && err2 == nil && hh >= 0 && hh < 24 && mm >= 0 && mm < 60
}

func (r *volumeBackupScheduleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *volumeBackupScheduleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan volumeBackupScheduleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	schedules := map[string]any{"time": plan.Time.ValueString()}
	if !plan.DayOfWeek.IsNull() {
		schedules["day_of_week"] = plan.DayOfWeek.ValueString()
	}
	if !plan.DayOfMonth.IsNull() {
		schedules["day"] = plan.DayOfMonth.ValueInt64()
	}
	body := map[string]any{
		"volume_id": plan.VolumeID.ValueString(),
		"frequency": plan.Frequency.ValueString(),
		"retention": plan.Retention.ValueInt64(),
		"schedules": schedules,
	}

	var created volumeBackupScheduleAPI
	if err := r.client.Do(ctx, http.MethodPost, client.ServiceStorage, "/v1/volumes/schedule-backups", body, &created); err != nil {
		resp.Diagnostics.AddError("Unable to create volume backup schedule", err.Error())
		return
	}
	if created.ID == "" {
		resp.Diagnostics.AddError("Unable to create volume backup schedule",
			"The API accepted the request but returned no schedule id, so the resource cannot be tracked. "+
				"Check volume "+plan.VolumeID.ValueString()+" in the CloudRaya console.")
		return
	}
	plan.ID = types.StringValue(created.ID)

	// New schedules start active; pause it straight away if asked to.
	if !plan.Enabled.ValueBool() {
		if err := r.setActive(ctx, created.ID, false); err != nil {
			resp.Diagnostics.AddError("Unable to pause volume backup schedule", err.Error()+
				"\n\nThe schedule was created with id "+created.ID+" and is active.")
			plan.Enabled = types.BoolValue(true)
			plan.CreatedAt = stringOrNull(created.CreatedAt, plan.CreatedAt)
			resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
			return
		}
	}

	s, err := r.get(ctx, plan.VolumeID.ValueString())
	if err != nil || s == nil {
		if err == nil {
			err = fmt.Errorf("the volume reports no schedule")
		}
		resp.Diagnostics.AddError("Unable to read volume backup schedule after create", err.Error())
		plan.CreatedAt = stringOrNull(created.CreatedAt, plan.CreatedAt)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}
	r.apply(s, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

// get returns the volume's schedule, or nil when it has none.
func (r *volumeBackupScheduleResource) get(ctx context.Context, volumeID string) (*volumeBackupScheduleAPI, error) {
	var s *volumeBackupScheduleAPI
	if err := r.client.Do(ctx, http.MethodGet, client.ServiceStorage, "/v1/volumes/"+volumeID+"/schedule-backup", nil, &s); err != nil {
		return nil, err
	}
	if s == nil || s.ID == "" {
		return nil, nil
	}
	return s, nil
}

// setActive pauses or resumes a schedule. The spec places this under
// /v1/snapshots/schedule-backups, which does not exist; the live route is
// under /v1/volumes.
func (r *volumeBackupScheduleResource) setActive(ctx context.Context, id string, active bool) error {
	v := 0
	if active {
		v = 1
	}
	return r.client.Do(ctx, http.MethodPatch, client.ServiceStorage, "/v1/volumes/schedule-backups/"+id+"/change-status",
		map[string]any{"is_active": v}, nil)
}

func (r *volumeBackupScheduleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state volumeBackupScheduleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	s, err := r.get(ctx, state.VolumeID.ValueString())
	if err != nil {
		// The volume itself is gone, taking its schedule with it.
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read volume backup schedule", err.Error())
		return
	}
	// Deleted outside Terraform, or replaced by a different schedule: either
	// way the one in state no longer exists. An import has no id yet and
	// adopts whichever schedule the volume has.
	if s == nil || (!state.ID.IsNull() && state.ID.ValueString() != "" && s.ID != state.ID.ValueString()) {
		resp.State.RemoveResource(ctx)
		return
	}

	r.apply(s, &state)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *volumeBackupScheduleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state volumeBackupScheduleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// Every other attribute forces replacement, so only enabled reaches here.
	if !plan.Enabled.Equal(state.Enabled) {
		if err := r.setActive(ctx, state.ID.ValueString(), plan.Enabled.ValueBool()); err != nil {
			resp.Diagnostics.AddError("Unable to change volume backup schedule status", err.Error())
			return
		}
	}

	s, err := r.get(ctx, state.VolumeID.ValueString())
	if err != nil || s == nil {
		if err == nil {
			err = fmt.Errorf("the volume reports no schedule")
		}
		resp.Diagnostics.AddError("Unable to read volume backup schedule after update", err.Error())
		return
	}
	r.apply(s, &plan)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *volumeBackupScheduleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state volumeBackupScheduleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	// The spec places this under /v1/snapshots/schedule-backups, which does
	// not exist; the live route is under /v1/volumes.
	err := r.client.Do(ctx, http.MethodDelete, client.ServiceStorage, "/v1/volumes/schedule-backups/"+state.ID.ValueString(), nil, nil)
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Unable to delete volume backup schedule", err.Error())
		return
	}
}

// ImportState takes the volume id: the API looks schedules up by volume.
func (r *volumeBackupScheduleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("volume_id"), req.ID)...)
}

func (r *volumeBackupScheduleResource) apply(s *volumeBackupScheduleAPI, m *volumeBackupScheduleModel) {
	m.ID = types.StringValue(s.ID)
	setIfPresent(&m.Frequency, s.Frequency)
	if s.Retention != nil {
		if n, err := strconv.ParseInt(s.Retention.Value, 10, 64); err == nil {
			m.Retention = types.Int64Value(n)
		}
	}
	if s.Schedules != nil {
		setIfPresent(&m.Time, s.Schedules.Time)
		m.DayOfWeek = nullableString(s.Schedules.DayOfWeek)
		m.DayOfMonth = types.Int64Null()
		if s.Schedules.Day != nil {
			if n, err := strconv.ParseInt(s.Schedules.Day.Value, 10, 64); err == nil {
				m.DayOfMonth = types.Int64Value(n)
			}
		}
	}
	if s.IsActive != nil {
		m.Enabled = types.BoolValue(*s.IsActive == 1)
	}
	m.CreatedAt = stringOrNull(s.CreatedAt, m.CreatedAt)
}

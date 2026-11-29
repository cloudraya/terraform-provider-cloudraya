package provider

import (
	"context"
	"fmt"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cloudraya/terraform-provider-cloudraya/internal/client"
)

var (
	_ resource.Resource                = (*securityProfileResource)(nil)
	_ resource.ResourceWithConfigure   = (*securityProfileResource)(nil)
	_ resource.ResourceWithImportState = (*securityProfileResource)(nil)
)

func NewSecurityProfileResource() resource.Resource { return &securityProfileResource{} }

type securityProfileResource struct {
	client *client.Client
}

type securityProfileModel struct {
	ID        types.String `tfsdk:"id"`
	ProjectID types.String `tfsdk:"project_id"`
	Name      types.String `tfsdk:"name"`
	Rules     types.Set    `tfsdk:"rules"`

	// Computed
	CreatedAt types.String `tfsdk:"created_at"`
}

type securityProfileRuleModel struct {
	Protocol   types.String `tfsdk:"protocol"`
	SourceCIDR types.String `tfsdk:"source_cidr"`
	StartPort  types.String `tfsdk:"start_port"`
	EndPort    types.String `tfsdk:"end_port"`
	ICMPType   types.String `tfsdk:"icmp_type"`
	ICMPCode   types.String `tfsdk:"icmp_code"`
}

var securityProfileRuleAttrTypes = map[string]attr.Type{
	"protocol":    types.StringType,
	"source_cidr": types.StringType,
	"start_port":  types.StringType,
	"end_port":    types.StringType,
	"icmp_type":   types.StringType,
	"icmp_code":   types.StringType,
}

// securityProfileAPI mirrors GET /v1/security-profiles/{id}, verified on
// staging (Nov 2026). The detail reports no project_id. Create answers
// {"security_profile_id": "..."}.
type securityProfileAPI struct {
	ID        string  `json:"id"`
	Name      *string `json:"name"`
	CreatedAt *string `json:"created_at"`
	Rules     []struct {
		Protocol   *string     `json:"protocol"`
		SourceCIDR *string     `json:"source_cidr"`
		StartPort  *flexString `json:"start_port"`
		EndPort    *flexString `json:"end_port"`
		ICMPType   *flexString `json:"icmp_type"`
		ICMPCode   *flexString `json:"icmp_code"`
	} `json:"rules"`
}

func (r *securityProfileResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_security_profile"
}

func (r *securityProfileResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A CloudRaya security profile: a reusable set of inbound firewall rules for " +
			"virtual machines. The name and the rules update in place; the rules are always replaced " +
			"as a whole.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				MarkdownDescription: "Security profile identifier.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"project_id": schema.StringAttribute{
				MarkdownDescription: "Project that owns the profile. Defaults to the provider's `project_id`. " +
					"Changing this forces a new profile.",
				Optional:      true,
				Computed:      true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace(), stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				MarkdownDescription: "Profile name, unique within the project. Changing this renames the profile in place.",
				Required:            true,
			},
			"rules": schema.SetNestedAttribute{
				MarkdownDescription: "Inbound rules. Traffic matching any rule is allowed. Omit or leave " +
					"empty for a profile that allows nothing.",
				Optional: true,
				NestedObject: schema.NestedAttributeObject{
					Attributes: map[string]schema.Attribute{
						"protocol":    schema.StringAttribute{MarkdownDescription: "`TCP`, `UDP` or `ICMP`.", Required: true},
						"source_cidr": schema.StringAttribute{MarkdownDescription: "Source CIDR, for example `0.0.0.0/0`.", Required: true},
						"start_port":  schema.StringAttribute{MarkdownDescription: "First port of the range, as a string. Required for `TCP` and `UDP`.", Optional: true},
						"end_port":    schema.StringAttribute{MarkdownDescription: "Last port of the range, as a string. Required for `TCP` and `UDP`.", Optional: true},
						"icmp_type":   schema.StringAttribute{MarkdownDescription: "ICMP type, as a string. Required for `ICMP`.", Optional: true},
						"icmp_code":   schema.StringAttribute{MarkdownDescription: "ICMP code, as a string. Required for `ICMP`.", Optional: true},
					},
				},
			},
			"created_at": schema.StringAttribute{
				MarkdownDescription: "Creation timestamp.",
				Computed:            true,
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *securityProfileResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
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

func (r *securityProfileResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan securityProfileModel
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

	rules, diags := securityProfileRulesBody(ctx, plan.Rules)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}

	body := map[string]any{
		"project_id": projectID,
		"name":       plan.Name.ValueString(),
		"rules":      rules,
	}
	var created struct {
		SecurityProfileID string `json:"security_profile_id"`
	}
	if err := r.client.Do(ctx, http.MethodPost, client.ServiceNetwork, "/v1/security-profiles", body, &created); err != nil {
		resp.Diagnostics.AddError("Unable to create security profile", err.Error())
		return
	}
	if created.SecurityProfileID == "" {
		resp.Diagnostics.AddError("Unable to create security profile",
			"The API accepted the request but returned no profile id, so the resource cannot be tracked. "+
				"Check the CloudRaya console for an orphaned profile named "+plan.Name.ValueString()+".")
		return
	}
	plan.ProjectID = types.StringValue(projectID)

	// Create is synchronous: the profile and its rules are readable at once.
	sp, err := r.get(ctx, created.SecurityProfileID)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read security profile after create", err.Error()+
			"\n\nThe profile was created with id "+created.SecurityProfileID+".")
		plan.ID = types.StringValue(created.SecurityProfileID)
		plan.CreatedAt = types.StringNull()
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
		return
	}

	resp.Diagnostics.Append(r.apply(sp, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *securityProfileResource) get(ctx context.Context, id string) (*securityProfileAPI, error) {
	var sp securityProfileAPI
	if err := r.client.Do(ctx, http.MethodGet, client.ServiceNetwork, "/v1/security-profiles/"+id, nil, &sp); err != nil {
		return nil, err
	}
	return &sp, nil
}

func (r *securityProfileResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state securityProfileModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	sp, err := r.get(ctx, state.ID.ValueString())
	if err != nil {
		// Deleted outside Terraform: drop it from state so the next plan recreates it.
		if client.IsNotFound(err) {
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError("Unable to read security profile", err.Error())
		return
	}

	// The detail does not name the project. After an import, assume the
	// provider's default rather than leave it unset, which would plan a
	// replacement of the profile.
	if state.ProjectID.IsNull() && r.client.ProjectID() != "" {
		state.ProjectID = types.StringValue(r.client.ProjectID())
	}

	resp.Diagnostics.Append(r.apply(sp, &state)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &state)...)
}

func (r *securityProfileResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state securityProfileModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	id := state.ID.ValueString()
	if !plan.Name.Equal(state.Name) {
		if err := r.client.Do(ctx, http.MethodPatch, client.ServiceNetwork, "/v1/security-profiles/"+id,
			map[string]any{"name": plan.Name.ValueString()}, nil); err != nil {
			resp.Diagnostics.AddError("Unable to rename security profile", err.Error())
			return
		}
	}

	if !plan.Rules.Equal(state.Rules) {
		rules, diags := securityProfileRulesBody(ctx, plan.Rules)
		resp.Diagnostics.Append(diags...)
		if resp.Diagnostics.HasError() {
			return
		}
		// "Manage" replaces the profile's whole rule list.
		if err := r.client.Do(ctx, http.MethodPost, client.ServiceNetwork, "/v1/security-profiles/"+id+"/rules",
			map[string]any{"rules": rules}, nil); err != nil {
			resp.Diagnostics.AddError("Unable to update security profile rules", err.Error())
			return
		}
	}

	sp, err := r.get(ctx, id)
	if err != nil {
		resp.Diagnostics.AddError("Unable to read security profile after update", err.Error())
		return
	}
	resp.Diagnostics.Append(r.apply(sp, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *securityProfileResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state securityProfileModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	err := r.client.Do(ctx, http.MethodDelete, client.ServiceNetwork, "/v1/security-profiles/"+state.ID.ValueString(), nil, nil)
	if err != nil && !client.IsNotFound(err) {
		resp.Diagnostics.AddError("Unable to delete security profile", err.Error())
		return
	}
}

func (r *securityProfileResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func (r *securityProfileResource) apply(sp *securityProfileAPI, m *securityProfileModel) diag.Diagnostics {
	var diags diag.Diagnostics
	m.ID = types.StringValue(sp.ID)
	setIfPresent(&m.Name, sp.Name)
	m.CreatedAt = stringOrNull(sp.CreatedAt, m.CreatedAt)
	if m.ProjectID.IsUnknown() {
		m.ProjectID = types.StringNull()
	}

	// An unconfigured rule set stays null while the profile has no rules, so
	// "omitted" and "empty" do not show up as a diff against each other.
	if len(sp.Rules) == 0 && m.Rules.IsNull() {
		return diags
	}
	elems := make([]attr.Value, 0, len(sp.Rules))
	for _, rule := range sp.Rules {
		obj, d := types.ObjectValue(securityProfileRuleAttrTypes, map[string]attr.Value{
			"protocol":    nullableString(rule.Protocol),
			"source_cidr": nullableString(rule.SourceCIDR),
			"start_port":  nullableString(flexValue(rule.StartPort)),
			"end_port":    nullableString(flexValue(rule.EndPort)),
			"icmp_type":   nullableString(flexValue(rule.ICMPType)),
			"icmp_code":   nullableString(flexValue(rule.ICMPCode)),
		})
		diags.Append(d...)
		elems = append(elems, obj)
	}
	set, d := types.SetValue(types.ObjectType{AttrTypes: securityProfileRuleAttrTypes}, elems)
	diags.Append(d...)
	m.Rules = set
	return diags
}

// securityProfileRulesBody renders the rules for the create and manage calls.
// Both require the "rules" key, so a null set is sent as an empty list.
func securityProfileRulesBody(ctx context.Context, set types.Set) ([]map[string]any, diag.Diagnostics) {
	var diags diag.Diagnostics
	out := make([]map[string]any, 0)
	if set.IsNull() || set.IsUnknown() {
		return out, diags
	}
	var rules []securityProfileRuleModel
	diags.Append(set.ElementsAs(ctx, &rules, false)...)
	for _, rule := range rules {
		out = append(out, map[string]any{
			"protocol":    rule.Protocol.ValueString(),
			"source_cidr": rule.SourceCIDR.ValueString(),
			"start_port":  optionalString(rule.StartPort),
			"end_port":    optionalString(rule.EndPort),
			"icmp_type":   optionalString(rule.ICMPType),
			"icmp_code":   optionalString(rule.ICMPCode),
		})
	}
	return out, diags
}

package provider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"

	"github.com/cloudraya/terraform-provider-cloudraya/internal/client"
)

var (
	_ datasource.DataSource              = (*snapshotPackageDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*snapshotPackageDataSource)(nil)
)

func NewSnapshotPackageDataSource() datasource.DataSource { return &snapshotPackageDataSource{} }

type snapshotPackageDataSource struct {
	client *client.Client
}

func (d *snapshotPackageDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_snapshot_package"
}

func (d *snapshotPackageDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Looks up a CloudRaya snapshot storage package by name, for a `cloudraya_snapshot`'s `product_id`.",
		Attributes: map[string]schema.Attribute{
			"name": schema.StringAttribute{
				MarkdownDescription: "Snapshot package name.",
				Required:            true,
			},
			"region_id": schema.StringAttribute{
				MarkdownDescription: "Region the package must be active in. Optional: omit to match by name alone.",
				Optional:            true,
			},
			"project_id": schema.StringAttribute{
				MarkdownDescription: "Project to query under. Defaults to the provider's `project_id`.",
				Optional:            true,
				Computed:            true,
			},
			"id":          schema.StringAttribute{MarkdownDescription: "Package identifier (ULID), usable as a snapshot `product_id`.", Computed: true},
			"status_text": schema.StringAttribute{MarkdownDescription: "Package status.", Computed: true},
		},
	}
}

func (d *snapshotPackageDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	c, ok := req.ProviderData.(*client.Client)
	if !ok {
		resp.Diagnostics.AddError("Unexpected provider data",
			fmt.Sprintf("Expected *client.Client, got %T.", req.ProviderData))
		return
	}
	d.client = c
}

func (d *snapshotPackageDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	readProductLookup(ctx, d.client, req, resp, "snapshot")
}

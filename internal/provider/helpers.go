package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// moveFromRenamed lets a `moved` block carry state over from the name a
// resource had before it was renamed. The schema did not change with the name,
// so the old state is copied across unchanged.
func moveFromRenamed(ctx context.Context, r resource.Resource, oldTypeName string) []resource.StateMover {
	var s resource.SchemaResponse
	r.Schema(ctx, resource.SchemaRequest{}, &s)
	return []resource.StateMover{{
		SourceSchema: &s.Schema,
		StateMover: func(_ context.Context, req resource.MoveStateRequest, resp *resource.MoveStateResponse) {
			if req.SourceTypeName != oldTypeName || !strings.HasSuffix(req.SourceProviderAddress, "cloudraya/cloudraya") {
				return
			}
			resp.TargetState.Raw = req.SourceState.Raw
		},
	}}
}

// stringListValues flattens a types.List of strings. A null or unknown list
// yields an empty slice rather than an error: callers treat "not set" and
// "empty" the same way.
func stringListValues(ctx context.Context, list types.List) ([]string, diag.Diagnostics) {
	var diags diag.Diagnostics
	if list.IsNull() || list.IsUnknown() {
		return nil, diags
	}
	var out []string
	diags.Append(list.ElementsAs(ctx, &out, false)...)
	return out, diags
}

// optionalString returns the value of an optional attribute, or "" when unset.
func optionalString(v types.String) string {
	if v.IsNull() || v.IsUnknown() {
		return ""
	}
	return v.ValueString()
}

// splitCIDR splits "10.20.64.0/19" into its address and prefix length.
func splitCIDR(cidr string) (ip, size string, ok bool) {
	ip, size, ok = strings.Cut(cidr, "/")
	return ip, size, ok && ip != "" && size != ""
}

// fillIfEmpty sets an attribute only when it holds no value yet. Read uses it
// for attributes the API reports under a different name: after an import they
// are empty and must be recovered, but otherwise the configured value stands.
func fillIfEmpty(dst *types.String, v string) {
	if v != "" && (dst.IsNull() || dst.IsUnknown()) {
		*dst = types.StringValue(v)
	}
}

// pollInterval is how often the waiters below re-read an object that is still
// settling. Tests shorten it.
var pollInterval = 10 * time.Second

// pollUntil calls check until it reports done, returns an error, the timeout
// passes, or ctx is cancelled.
func pollUntil(ctx context.Context, timeout time.Duration, check func() (bool, error)) error {
	deadline := time.Now().Add(timeout)
	for {
		done, err := check()
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// isProvisioning reports a status label meaning "an operation is still
// settling". A missing status counts as settled: there is nothing to wait for.
func isProvisioning(label *string) bool {
	if label == nil {
		return false
	}
	switch strings.ToLower(*label) {
	case "provisioning", "processing", "updating", "pending", "attaching", "detaching":
		return true
	}
	return false
}

// nullableString maps an API value the platform reports as null or "" for
// "not set" (ports on an ICMP rule, ICMP fields on a TCP rule) onto a null
// attribute, so an unconfigured optional attribute never flips between null
// and "".
func nullableString(v *string) types.String {
	if v == nil || *v == "" {
		return types.StringNull()
	}
	return types.StringValue(*v)
}

// splitImportID splits a two-part "parent/child" import ID.
func splitImportID(id, want string) (string, string, error) {
	parent, child, ok := strings.Cut(id, "/")
	if !ok || parent == "" || child == "" || strings.Contains(child, "/") {
		return "", "", fmt.Errorf("expected %q, got %q", want, id)
	}
	return parent, child, nil
}

// resolveProjectID returns the resource's own project_id, falling back to the
// provider's, or "" when neither is set.
func resolveProjectID(v types.String, providerDefault string) string {
	if p := optionalString(v); p != "" {
		return p
	}
	return providerDefault
}

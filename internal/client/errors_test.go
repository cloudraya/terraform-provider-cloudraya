package client

import (
	"net/http"
	"strings"
	"testing"
)

// The bodies below were captured from the live API (production for 401/404/405,
// staging for the rest) by sending deliberately invalid create requests.
func TestNewErrorMessages(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		body        string
		wantMessage string
		wantInError []string
	}{
		{
			name:   "422 validation lists the fields, not the generic message",
			status: http.StatusUnprocessableEntity,
			body: `{"code":422,"error":[{"message":"The hostname field must not be greater than 30 characters.","field":"hostname"},` +
				`{"message":"The region id field must be a valid ULID.","field":"region_id"}],"message":"Please Check Your Request"}`,
			wantMessage: "hostname: The hostname field must not be greater than 30 characters.; region_id: The region id field must be a valid ULID.",
			wantInError: []string{"cloudraya: invalid request (HTTP 422): hostname:", "Fix the fields listed above"},
		},
		{
			name:        "422 duplicate name gets the import hint",
			status:      http.StatusUnprocessableEntity,
			body:        `{"code":422,"error":[{"message":"The name has already been taken.","field":"name"}],"message":"Please Check Your Request"}`,
			wantMessage: "name: The name has already been taken.",
			wantInError: []string{"terraform import"},
		},
		{
			name:        "400 insufficient balance",
			status:      http.StatusBadRequest,
			body:        `{"code":400,"error":null,"message":"Your current balance must be at least 50,000"}`,
			wantMessage: "Your current balance must be at least 50,000",
			wantInError: []string{"request rejected (HTTP 400)", "Top up the account balance"},
		},
		{
			name:        "400 invalid project",
			status:      http.StatusBadRequest,
			body:        `{"code":400,"error":null,"message":"Invalid selected project"}`,
			wantMessage: "Invalid selected project",
			wantInError: []string{"Check project_id"},
		},
		{
			name:        "400 inactive region",
			status:      http.StatusBadRequest,
			body:        `{"code":400,"error":null,"message":"The region you selected is either inactive or not supported."}`,
			wantMessage: "The region you selected is either inactive or not supported.",
			wantInError: []string{"cloudraya_region data source"},
		},
		{
			name:        "401 bad token",
			status:      http.StatusUnauthorized,
			body:        `{"code":401,"error":null,"message":"Not valid token provider"}`,
			wantMessage: "Not valid token provider",
			wantInError: []string{"authentication failed (HTTP 401)", "CLOUDRAYA_EMAIL"},
		},
		{
			name:        "404 missing model is named",
			status:      http.StatusNotFound,
			body:        `{"code":404,"error":"No query results for model [App\\Models\\NetworkAcl] 01hzzzzzzzzzzzzzzzzzzzzzzz","message":"The requested resource could not be found."}`,
			wantMessage: "network acl 01hzzzzzzzzzzzzzzzzzzzzzzz does not exist",
			wantInError: []string{"not found (HTTP 404)", "deleted outside Terraform"},
		},
		{
			name:        "404 unknown route points at base_url",
			status:      http.StatusNotFound,
			body:        `{"code":404,"error":"The route v1\/virtual-machinez could not be found.","message":"The requested resource could not be found."}`,
			wantMessage: "The route v1/virtual-machinez could not be found.",
			wantInError: []string{"base_url"},
		},
		{
			name:        "405 Laravel default body",
			status:      http.StatusMethodNotAllowed,
			body:        `{"message": "The PUT method is not supported for route v1/vpcs. Supported methods: GET, HEAD, POST."}`,
			wantMessage: "The PUT method is not supported for route v1/vpcs. Supported methods: GET, HEAD, POST.",
			wantInError: []string{"operation not supported by this endpoint (HTTP 405)", "report it"},
		},
		{
			name:        "500 unparseable SSH key (staging debug body)",
			status:      http.StatusInternalServerError,
			body:        `{"message":"Unable to read key","exception":"phpseclib3\\Exception\\NoKeyLoadedException","file":"/app/x.php","line":64,"trace":[]}`,
			wantMessage: "Unable to read key",
			wantInError: []string{"CloudRaya API internal error (HTTP 500)", "OpenSSH public key"},
		},
		{
			name:        "image-registry uses errors, not error",
			status:      http.StatusUnprocessableEntity,
			body:        `{"code":422,"errors":[{"field":"name","message":"The name field is required."}],"message":"Please Check Your Request"}`,
			wantMessage: "name: The name field is required.",
		},
		{
			name:        "nginx HTML page",
			status:      http.StatusBadGateway,
			body:        "<html>\n<head><title>502 Bad Gateway</title></head>\n<body></body></html>",
			wantMessage: "",
			wantInError: []string{`CloudRaya API unavailable (HTTP 502): gateway returned "502 Bad Gateway"`, "terraform plan"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newError(tt.status, []byte(tt.body))
			if e.Message != tt.wantMessage {
				t.Errorf("Message = %q, want %q", e.Message, tt.wantMessage)
			}
			got := e.Error()
			for _, want := range tt.wantInError {
				if !strings.Contains(got, want) {
					t.Errorf("Error() = %q, want it to contain %q", got, want)
				}
			}
			if strings.Contains(got, "<html") {
				t.Errorf("Error() leaks the HTML body: %q", got)
			}
		})
	}
}

package client

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// envelope is the shape every CloudRaya endpoint responds with:
//
//	{"code":422,"message":"Please Check Your Request","error":[{"field":"hostname","message":"..."}]}
//
// Error responses observed on the live API (production and staging, Nov 2026):
//
//   - 422: "message" is always the generic "Please Check Your Request"; the
//     useful part is "error", a list of {field, message}.
//   - 400: a specific "message" (insufficient balance, invalid project,
//     inactive region) with "error": null.
//   - 404: "message" is the generic "The requested resource could not be
//     found." and "error" is a string naming the missing model or route.
//   - 401: "Not valid token provider", "error": null.
//   - 405 and 500: Laravel's default body, {"message": "..."} with no "code";
//     staging also adds "exception", "file" and "trace".
//   - The image-registry service names the member "errors" instead of "error".
//   - The gateway can answer with an nginx HTML page instead of JSON.
type envelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
	// "error" is a list of per-field objects on a 422 but a bare string on a
	// 404, so it is decoded lazily rather than into one fixed shape.
	Errors    json.RawMessage `json:"error"`
	ErrorsAlt json.RawMessage `json:"errors"`
}

type fieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// fieldErrors renders the "error" member whichever shape it arrived in.
func (e envelope) fieldErrors() string {
	raw := e.Errors
	if isEmptyJSON(raw) {
		raw = e.ErrorsAlt
	}
	if isEmptyJSON(raw) {
		return ""
	}
	var list []fieldError
	if err := json.Unmarshal(raw, &list); err == nil {
		parts := make([]string, 0, len(list))
		for _, fe := range list {
			switch {
			case fe.Field != "" && fe.Message != "":
				parts = append(parts, fe.Field+": "+fe.Message)
			case fe.Message != "":
				parts = append(parts, fe.Message)
			}
		}
		return strings.Join(parts, "; ")
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return describeMissingModel(s)
	}
	return ""
}

func isEmptyJSON(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}

// genericMessages carry no information beyond the status code. When the
// response also has details, the details replace them.
var genericMessages = map[string]bool{
	"Please Check Your Request":                  true,
	"The requested resource could not be found.": true,
}

var (
	missingModel  = regexp.MustCompile(`^No query results for model \[(?:[A-Za-z]+\\)*([A-Za-z]+)\]\s*(.*)$`)
	camelBoundary = regexp.MustCompile(`([a-z])([A-Z])`)
)

// describeMissingModel turns Laravel's "No query results for model
// [App\Models\NetworkAcl] 01h..." into "network acl 01h... does not exist".
func describeMissingModel(s string) string {
	m := missingModel.FindStringSubmatch(s)
	if m == nil {
		return s
	}
	name := strings.ToLower(camelBoundary.ReplaceAllString(m[1], "$1 $2"))
	if id := strings.TrimSpace(m[2]); id != "" {
		return fmt.Sprintf("%s %s does not exist", name, id)
	}
	return name + " does not exist"
}

// Error is a non-2xx answer from the API. It carries the HTTP status so
// callers can distinguish "gone" (404) from a real failure: Terraform reads
// must remove state on 404 rather than error.
type Error struct {
	StatusCode int
	// Message is what the API said, with per-field validation details folded
	// in. It is empty when the body was not the JSON envelope.
	Message string
	// Body is the raw response body, truncated.
	Body string
	// Hint suggests what the operator can do about it. It may be empty.
	Hint string
}

func (e *Error) Error() string {
	detail := e.Message
	if detail == "" {
		detail = bodySummary(e.Body)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "cloudraya: %s (HTTP %d)", statusSummary(e.StatusCode), e.StatusCode)
	if detail != "" {
		b.WriteString(": ")
		b.WriteString(detail)
	}
	if e.Hint != "" {
		b.WriteString("\n\n")
		b.WriteString(e.Hint)
	}
	return b.String()
}

// newError builds the Error for a non-2xx response.
func newError(status int, raw []byte) *Error {
	e := &Error{StatusCode: status, Body: truncate(string(raw), 500)}
	var env envelope
	if err := json.Unmarshal(raw, &env); err == nil {
		e.Message = env.Message
		if details := env.fieldErrors(); details != "" && details != env.Message {
			if genericMessages[env.Message] || env.Message == "" {
				e.Message = details
			} else {
				e.Message = env.Message + " (" + details + ")"
			}
		}
	}
	e.Hint = hintFor(status, e.Message)
	return e
}

// statusSummary is the one-line meaning of a status, as the CloudRaya API
// uses it.
func statusSummary(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "request rejected"
	case http.StatusUnauthorized:
		return "authentication failed"
	case http.StatusForbidden:
		return "access denied"
	case http.StatusNotFound:
		return "not found"
	case http.StatusMethodNotAllowed:
		return "operation not supported by this endpoint"
	case http.StatusConflict:
		return "conflict with the current state of the resource"
	case http.StatusRequestEntityTooLarge:
		return "request too large"
	case http.StatusUnprocessableEntity:
		return "invalid request"
	case http.StatusTooManyRequests:
		return "rate limited"
	case http.StatusInternalServerError:
		return "CloudRaya API internal error"
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return "CloudRaya API unavailable"
	case http.StatusGatewayTimeout:
		return "CloudRaya API timed out"
	}
	switch {
	case status >= 500:
		return "CloudRaya API server error"
	case status >= 400:
		return "request failed"
	}
	return http.StatusText(status)
}

// messageHints match known API messages to a concrete fix. They are checked
// before the per-status hints, case-insensitively.
var messageHints = []struct{ contains, hint string }{
	{"balance must be at least",
		"Top up the account balance in the CloudRaya panel (Billing > Top Up), then apply again."},
	{"invalid selected project",
		"Check project_id: it must be a project this account owns or is a member of."},
	{"region you selected is either inactive or not supported",
		"Use an active region_id, for example from the cloudraya_region data source."},
	{"invalid selected virtual machine",
		"Check the virtual machine ID: the VM must exist and belong to the same project."},
	{"has already been taken",
		"Names must be unique within the project. Choose another name, or import the existing resource with `terraform import`."},
	{"unable to read key",
		"public_key could not be parsed. Use a single-line OpenSSH public key, such as \"ssh-ed25519 AAAA...\" or \"ssh-rsa AAAA...\"."},
	{"the route ",
		"The endpoint does not exist on this API host. Check that base_url points at the CloudRaya v2 API (default https://api-v2.cloudraya.com)."},
	{"wrong email or password",
		"Check the provider's email and password, or CLOUDRAYA_EMAIL and CLOUDRAYA_PASSWORD."},
}

func hintFor(status int, message string) string {
	lower := strings.ToLower(message)
	for _, h := range messageHints {
		if strings.Contains(lower, h.contains) {
			return h.hint
		}
	}
	switch status {
	case http.StatusBadRequest:
		return "The API refused the request as it stands; the message above says why."
	case http.StatusUnauthorized:
		return "The provider signed in again and was still refused. Check the email and password " +
			"(or CLOUDRAYA_EMAIL and CLOUDRAYA_PASSWORD) and that the account is active."
	case http.StatusForbidden:
		return "The account is signed in but may not do this, usually because it is not a member " +
			"of the project or its role lacks the permission."
	case http.StatusNotFound:
		return "A referenced ID does not exist, belongs to another project, or was deleted outside Terraform."
	case http.StatusMethodNotAllowed:
		return "This is a mismatch between the provider and the API version. Please report it with the provider version."
	case http.StatusConflict:
		return "The resource may still be provisioning or busy with another operation. Wait for it to settle and apply again."
	case http.StatusUnprocessableEntity:
		return "Fix the fields listed above and apply again."
	case http.StatusTooManyRequests:
		return "Too many requests. Wait a moment and apply again, or lower -parallelism."
	}
	if status >= 500 {
		return "This is a failure on the CloudRaya side, usually temporary. Run `terraform plan` before " +
			"applying again: a create that timed out may still have gone through. Contact CloudRaya " +
			"support if it persists."
	}
	return ""
}

var htmlTitle = regexp.MustCompile(`(?is)<title>\s*(.*?)\s*</title>`)

// bodySummary describes a body that was not the JSON envelope, such as an
// nginx error page, without dumping the HTML.
func bodySummary(body string) string {
	if m := htmlTitle.FindStringSubmatch(body); m != nil {
		return "gateway returned \"" + m[1] + "\""
	}
	return strings.TrimSpace(body)
}

func IsNotFound(err error) bool {
	var apiErr *Error
	if ok := asError(err, &apiErr); ok {
		return apiErr.StatusCode == http.StatusNotFound
	}
	return false
}

func asError(err error, target **Error) bool {
	for err != nil {
		if e, ok := err.(*Error); ok {
			*target = e
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

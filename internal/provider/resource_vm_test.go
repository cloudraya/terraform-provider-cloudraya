package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cloudraya/terraform-provider-cloudraya/internal/client"
)

const (
	testProject = "01pppppppppppppppppppppppp"
	testVM      = "01vvvvvvvvvvvvvvvvvvvvvvvv"
)

// publicIPClient serves /network/v1/ips/public with body, after checking that
// the request is filtered to the VM's own addresses.
func publicIPClient(t *testing.T, body string) *client.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/core/v1/auth/login":
			payload, _ := json.Marshal(map[string]any{"exp": time.Now().Add(time.Hour).Unix()})
			token := "h." + base64.RawURLEncoding.EncodeToString(payload) + ".s"
			fmt.Fprintf(w, `{"code":200,"data":{"token":%q}}`, token)
		case "/network/v1/ips/public":
			q := r.URL.Query()
			if q.Get("project_id") != testProject || q.Get("resource_id") != testVM || q.Get("resource_type") != "vm" {
				t.Errorf("unexpected query %q", r.URL.RawQuery)
			}
			w.Write([]byte(body))
		default:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"code":404,"message":"not found"}`))
		}
	}))
	t.Cleanup(srv.Close)

	c, err := client.New(client.Config{Email: "dev@example.com", Password: "secret", BaseURL: srv.URL})
	if err != nil {
		t.Fatalf("client.New() error = %v", err)
	}
	return c
}

func TestPublicIPs(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "sorted",
			body: `{"code":200,"data":{"public_ips":[{"address":"203.0.113.20"},{"address":"203.0.113.3"}],"total":2}}`,
			want: []string{"203.0.113.20", "203.0.113.3"},
		},
		{
			name: "none",
			body: `{"code":200,"data":{"public_ips":[],"total":0}}`,
			want: []string{},
		},
		{
			name: "blank address skipped",
			body: `{"code":200,"data":{"public_ips":[{"address":""},{"address":"203.0.113.9"}],"total":2}}`,
			want: []string{"203.0.113.9"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &virtualMachineResource{client: publicIPClient(t, tt.body)}
			got, err := r.publicIPs(context.Background(), testVM, testProject)
			if err != nil {
				t.Fatalf("publicIPs() error = %v", err)
			}
			if got.IsNull() || got.IsUnknown() {
				t.Fatalf("publicIPs() = %v, want a known list", got)
			}
			var addrs []string
			for _, v := range got.Elements() {
				addrs = append(addrs, v.String())
			}
			if len(addrs) != len(tt.want) {
				t.Fatalf("publicIPs() = %v, want %v", addrs, tt.want)
			}
			for i := range addrs {
				if want := fmt.Sprintf("%q", tt.want[i]); addrs[i] != want {
					t.Errorf("publicIPs()[%d] = %s, want %s", i, addrs[i], want)
				}
			}
		})
	}
}

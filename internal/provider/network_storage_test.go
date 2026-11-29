package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/cloudraya/terraform-provider-cloudraya/internal/client"
)

// fakeAPI serves the login call plus the given "METHOD /service/path"
// handlers; anything else answers 404 the way the API does for a missing route.
func fakeAPI(t *testing.T, routes map[string]http.HandlerFunc) *client.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/core/v1/auth/login" {
			payload, _ := json.Marshal(map[string]any{"exp": time.Now().Add(time.Hour).Unix()})
			token := "h." + base64.RawURLEncoding.EncodeToString(payload) + ".s"
			fmt.Fprintf(w, `{"code":200,"data":{"token":%q}}`, token)
			return
		}
		if h, ok := routes[r.Method+" "+r.URL.Path]; ok {
			h(w, r)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprintf(w, `{"code":404,"error":"The route %s could not be found.","message":"The requested resource could not be found."}`, r.URL.Path)
	}))
	t.Cleanup(srv.Close)

	c, err := client.New(client.Config{Email: "dev@example.com", Password: "secret", BaseURL: srv.URL, ProjectID: testProject})
	if err != nil {
		t.Fatalf("client.New() error = %v", err)
	}
	return c
}

func reply(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(body)) }
}

func TestDiffStrings(t *testing.T) {
	add, remove := diffStrings([]string{"a", "b", "c"}, []string{"c", "d", "a"})
	if !reflect.DeepEqual(add, []string{"d"}) || !reflect.DeepEqual(remove, []string{"b"}) {
		t.Errorf("diffStrings() = %v, %v; want [d], [b]", add, remove)
	}
	add, remove = diffStrings(nil, nil)
	if add != nil || remove != nil {
		t.Errorf("diffStrings(nil, nil) = %v, %v; want nil, nil", add, remove)
	}
}

func TestValidClock(t *testing.T) {
	for s, want := range map[string]bool{
		"00:00": true, "03:10": true, "23:59": true,
		"24:00": false, "3:10": false, "03:60": false, "0310": false, "": false, "ab:cd": false,
	} {
		if got := validClock(s); got != want {
			t.Errorf("validClock(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestIsProvisioning(t *testing.T) {
	label := func(s string) *string { return &s }
	for _, s := range []string{"Provisioning", "processing", "Detaching"} {
		if !isProvisioning(label(s)) {
			t.Errorf("isProvisioning(%q) = false, want true", s)
		}
	}
	for _, s := range []*string{nil, label("Active"), label("Suspend")} {
		if isProvisioning(s) {
			t.Errorf("isProvisioning(%v) = true, want false", s)
		}
	}
}

func TestLoadBalancerAlgorithmRoundTrip(t *testing.T) {
	for name, code := range loadBalancerAlgorithms {
		if got := loadBalancerAlgorithmName(code); got != name {
			t.Errorf("loadBalancerAlgorithmName(%d) = %q, want %q", code, got, name)
		}
	}
	if got := loadBalancerAlgorithmName(9); got != "" {
		t.Errorf("loadBalancerAlgorithmName(9) = %q, want empty", got)
	}
}

// An ACL rule's unused fields come back as "" on create and null after an
// update; both must map to null so an unconfigured attribute shows no diff.
func TestNetworkACLRuleApplyNormalisesUnusedFields(t *testing.T) {
	var rule networkACLRuleAPI
	err := json.Unmarshal([]byte(`{"id":"r1","protocol":"TCP","action":"Allow","traffic_type":"Ingress",
		"source_cidr":"0.0.0.0/0","start_port":"22","end_port":"22","icmp_type":"","icmp_code":null,"sort_number":3}`), &rule)
	if err != nil {
		t.Fatal(err)
	}
	m := networkACLRuleModel{RuleNumber: types.Int64Unknown()}
	(&networkACLRuleResource{}).apply(&rule, &m)

	if m.StartPort.ValueString() != "22" || !m.ICMPType.IsNull() || !m.ICMPCode.IsNull() {
		t.Errorf("ports/icmp = %v %v %v, want 22 null null", m.StartPort, m.ICMPType, m.ICMPCode)
	}
	if m.RuleNumber.ValueInt64() != 3 {
		t.Errorf("rule_number = %v, want 3", m.RuleNumber)
	}
}

func TestNetworkACLRuleFind(t *testing.T) {
	c := fakeAPI(t, map[string]http.HandlerFunc{
		"GET /network/v1/acls/acl1": reply(`{"code":200,"data":{"id":"acl1","rules":[{"id":"r1"},{"id":"r2","sort_number":7}]}}`),
	})
	r := &networkACLRuleResource{client: c}

	got, err := r.find(context.Background(), "acl1", "r2")
	if err != nil || got == nil || *got.SortNumber != 7 {
		t.Fatalf("find(r2) = %+v, %v", got, err)
	}
	if got, err := r.find(context.Background(), "acl1", "gone"); err != nil || got != nil {
		t.Errorf("find(gone) = %+v, %v; want nil, nil", got, err)
	}
	if _, err := r.find(context.Background(), "missing", "r1"); !client.IsNotFound(err) {
		t.Errorf("find on a missing ACL: err = %v, want a 404", err)
	}
}

func TestSecurityProfileRulesBodySendsEmptyList(t *testing.T) {
	rules, diags := securityProfileRulesBody(context.Background(),
		types.SetNull(types.ObjectType{AttrTypes: securityProfileRuleAttrTypes}))
	if diags.HasError() {
		t.Fatal(diags)
	}
	b, _ := json.Marshal(map[string]any{"rules": rules})
	if string(b) != `{"rules":[]}` {
		t.Errorf("body = %s, want the rules key with an empty list", b)
	}
}

func TestSecurityProfileApplyKeepsNullRules(t *testing.T) {
	m := securityProfileModel{
		Rules:     types.SetNull(types.ObjectType{AttrTypes: securityProfileRuleAttrTypes}),
		ProjectID: types.StringUnknown(),
		CreatedAt: types.StringUnknown(),
	}
	diags := (&securityProfileResource{}).apply(&securityProfileAPI{ID: "sp1"}, &m)
	if diags.HasError() {
		t.Fatal(diags)
	}
	if !m.Rules.IsNull() {
		t.Errorf("rules = %v, want null for an unconfigured, empty rule set", m.Rules)
	}

	var sp securityProfileAPI
	json.Unmarshal([]byte(`{"id":"sp1","rules":[{"protocol":"ICMP","source_cidr":"0.0.0.0/0",
		"start_port":null,"end_port":null,"icmp_type":"8","icmp_code":"0"}]}`), &sp)
	diags = (&securityProfileResource{}).apply(&sp, &m)
	if diags.HasError() {
		t.Fatal(diags)
	}
	var rules []securityProfileRuleModel
	m.Rules.ElementsAs(context.Background(), &rules, false)
	if len(rules) != 1 || !rules[0].StartPort.IsNull() || rules[0].ICMPType.ValueString() != "8" {
		t.Errorf("rules = %+v, want one ICMP rule with null ports", rules)
	}
}

func TestVolumeBackupScheduleGetTreatsNullAsNone(t *testing.T) {
	c := fakeAPI(t, map[string]http.HandlerFunc{
		"GET /storage/v1/volumes/v1/schedule-backup": reply(`{"code":200,"data":null,"message":"ok"}`),
		"GET /storage/v1/volumes/v2/schedule-backup": reply(`{"code":200,"data":{"id":"s2","frequency":"weekly","retention":2,
			"is_active":0,"schedules":{"time":"03:00","day_of_week":"sunday"}}}`),
	})
	r := &volumeBackupScheduleResource{client: c}

	if s, err := r.get(context.Background(), "v1"); err != nil || s != nil {
		t.Errorf("get(v1) = %+v, %v; want nil, nil", s, err)
	}
	s, err := r.get(context.Background(), "v2")
	if err != nil || s == nil {
		t.Fatalf("get(v2) = %+v, %v", s, err)
	}
	m := volumeBackupScheduleModel{CreatedAt: types.StringUnknown()}
	r.apply(s, &m)
	if m.Retention.ValueInt64() != 2 || m.Enabled.ValueBool() || m.DayOfWeek.ValueString() != "sunday" || !m.DayOfMonth.IsNull() {
		t.Errorf("model = %+v", m)
	}
}

func TestVMScheduleFindFillsTimezone(t *testing.T) {
	c := fakeAPI(t, map[string]http.HandlerFunc{
		"GET /vm/v1/virtual-machines/vm1/schedules": reply(`{"code":200,"data":{"schedules":[
			{"id":"s1","day":"Monday","hour":"03:10","action":"stop"}],"timezone":"Asia/Jakarta"}}`),
	})
	s, err := (&vmScheduleResource{client: c}).find(context.Background(), "vm1", "s1")
	if err != nil || s == nil || s.Timezone == nil || *s.Timezone != "Asia/Jakarta" {
		t.Fatalf("find() = %+v, %v; want the entry with the list's timezone", s, err)
	}
}

// The public IP create call answers with both halves of the attached pair,
// not the {"id"} the spec documents; the private IP it chose must be recorded.
func TestPublicIPCreateResponseShape(t *testing.T) {
	var body map[string]any
	c := fakeAPI(t, map[string]http.HandlerFunc{
		"POST /network/v1/ips/public": func(w http.ResponseWriter, r *http.Request) {
			json.NewDecoder(r.Body).Decode(&body)
			w.Write([]byte(`{"code":200,"data":{"private_ip_id":"priv1","public_ip_id":"pub1"}}`))
		},
	})
	var created struct {
		PublicIPID  string `json:"public_ip_id"`
		PrivateIPID string `json:"private_ip_id"`
	}
	err := c.Do(context.Background(), http.MethodPost, client.ServiceNetwork, "/v1/ips/public",
		map[string]any{"vpc_id": "vpc1", "virtual_machine_id": "vm1"}, &created)
	if err != nil || created.PublicIPID != "pub1" || created.PrivateIPID != "priv1" {
		t.Fatalf("created = %+v, %v", created, err)
	}
	if _, ok := body["private_ip_id"]; ok {
		t.Errorf("request carried private_ip_id although none was configured: %v", body)
	}
}

func TestPollUntil(t *testing.T) {
	defer func(d time.Duration) { pollInterval = d }(pollInterval)
	pollInterval = time.Millisecond

	calls := 0
	err := pollUntil(context.Background(), time.Second, func() (bool, error) {
		calls++
		return calls == 3, nil
	})
	if err != nil || calls != 3 {
		t.Errorf("pollUntil() = %v after %d calls, want nil after 3", err, calls)
	}

	err = pollUntil(context.Background(), 5*time.Millisecond, func() (bool, error) { return false, nil })
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Errorf("pollUntil() = %v, want a timeout", err)
	}
}

func TestSplitImportID(t *testing.T) {
	if a, b, err := splitImportID("acl/rule", "acl_id/rule_id"); err != nil || a != "acl" || b != "rule" {
		t.Errorf("splitImportID() = %q, %q, %v", a, b, err)
	}
	for _, bad := range []string{"acl", "acl/", "/rule", "a/b/c"} {
		if _, _, err := splitImportID(bad, "acl_id/rule_id"); err == nil {
			t.Errorf("splitImportID(%q) accepted a malformed id", bad)
		}
	}
}

func TestNetworkACLRuleBodyOmitsUnsetFields(t *testing.T) {
	m := networkACLRuleModel{
		Protocol: types.StringValue("TCP"), Action: types.StringValue("Allow"),
		TrafficType: types.StringValue("Ingress"), SourceCIDR: types.StringValue("0.0.0.0/0"),
		StartPort: types.StringValue("22"), EndPort: types.StringValue("22"),
		ICMPType: types.StringNull(), ICMPCode: types.StringNull(), RuleNumber: types.Int64Unknown(),
	}
	b := m.body()
	for _, k := range []string{"icmp_type", "icmp_code", "sort_number"} {
		if _, ok := b[k]; ok {
			t.Errorf("body has %q although it is unset: %v", k, b)
		}
	}
	if b["start_port"] != "22" {
		t.Errorf("start_port = %v, want 22", b["start_port"])
	}
}

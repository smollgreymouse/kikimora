package control

import (
	"encoding/json"
	"testing"
)

// 09G-W3.4: the wire decode of the canonical import and the structured
// OpenConnect payloads. Literal snake_case objects must decode into every
// multi-word field (AuthGroup, AuthMethod) and keep every single-word field
// unchanged.
func TestImportRequestJSONDecode(t *testing.T) {
	payload := `{"version":3,"id":"probe","method":"ImportTunnel","import":{` +
		`"raw":"vless://uuid@host:443?sni=sni.example&pbk=pk#probe",` +
		`"name":"probe-role","profile":"work"}}`
	var request Request
	if err := json.Unmarshal([]byte(payload), &request); err != nil {
		t.Fatalf("decode ImportTunnel: %v", err)
	}
	if request.Import == nil {
		t.Fatal("the import payload did not decode")
	}
	if request.Import.Raw != "vless://uuid@host:443?sni=sni.example&pbk=pk#probe" ||
		request.Import.Name != "probe-role" || request.Import.Profile != "work" {
		t.Fatalf("import payload fields: %+v", request.Import)
	}

	oc := `{"version":3,"id":"probe2","method":"CreateOpenConnectTunnel","openconnect":{` +
		`"name":"oc-role","profile":"work","gateway":"vpn.example","username":"tester",` +
		`"auth_group":"staff","auth_method":"password","secret":"s3cret"}}`
	var ocRequest Request
	if err := json.Unmarshal([]byte(oc), &ocRequest); err != nil {
		t.Fatalf("decode CreateOpenConnectTunnel: %v", err)
	}
	form := ocRequest.CreateOpenConnectTunnel()
	if form == nil {
		t.Fatal("the OpenConnect payload did not decode")
	}
	if form.Name != "oc-role" || form.Profile != "work" || form.Gateway != "vpn.example" ||
		form.Username != "tester" || form.AuthGroup != "staff" ||
		form.AuthMethod != "password" || form.Secret != "s3cret" {
		t.Fatalf("OpenConnect payload fields: %+v", form)
	}
}

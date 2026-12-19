package geoip

import (
	"os"
	"path/filepath"
	"testing"
)

// TestDisplayJoinsKnownParts asserts that empty fields are omitted and the order stays
// country -> region -> city.
func TestDisplayJoinsKnownParts(t *testing.T) {
	cases := []struct {
		loc  Location
		want string
	}{
		{Location{Country: "中国", Region: "广东", City: "深圳"}, "中国 · 广东 · 深圳"},
		{Location{Country: "日本", City: "东京"}, "日本 · 东京"},
		{Location{City: "  "}, ""},
	}
	for _, tc := range cases {
		if got := tc.loc.Display(); got != tc.want {
			t.Errorf("%+v.Display() = %q, want %q", tc.loc, got, tc.want)
		}
	}
}

// TestPublicAddrRejectsNonPublicAddresses asserts that loopback, private, link-local, multicast
// and invalid addresses never reach the database lookup.
func TestPublicAddrRejectsNonPublicAddresses(t *testing.T) {
	bad := []string{
		"", "not-an-ip", "127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1",
		"169.254.1.1", "224.0.0.1", "::1", "fc00::1", "fe80::1", "ff02::1", "0.0.0.0",
	}
	for _, raw := range bad {
		if _, ok := publicAddr(raw); ok {
			t.Errorf("publicAddr(%q) accepted a non-public address", raw)
		}
	}
	for _, raw := range []string{"203.0.113.7", "2001:db8::1", "::ffff:203.0.113.7"} {
		if _, ok := publicAddr(raw); !ok {
			t.Errorf("publicAddr(%q) rejected a public address", raw)
		}
	}
}

// TestLocalizedFallsBack asserts the documented language fallback chain and that an unknown
// locale still produces a deterministic non-empty name.
func TestLocalizedFallsBack(t *testing.T) {
	names := map[string]string{
		"en":    "China",
		"zh-CN": "中国",
		"fr":    "Chine",
	}
	if got := localized(names, "zh-CN"); got != "中国" {
		t.Errorf("localized(zh-CN) = %q, want 中国", got)
	}
	if got := localized(names, "fr-CA"); got != "Chine" {
		t.Errorf("localized(fr-CA) = %q, want the base-language fallback  Chine", got)
	}
	if got := localized(names, "de"); got != "China" {
		t.Errorf("localized(de) = %q, want the English fallback China", got)
	}
	if got := localized(map[string]string{"ja": "中国"}, "de"); got != "中国" {
		t.Errorf("localized(de) with no English name = %q, want a deterministic fallback", got)
	}
	if got := localized(nil, "en"); got != "" {
		t.Errorf("localized(nil) = %q, want empty", got)
	}
}

// TestOpenRejectsMissingOrInvalidFile asserts startup errors for a nonexistent file and a file
// that is not an MMDB database.
func TestOpenRejectsMissingOrInvalidFile(t *testing.T) {
	if _, err := Open("", nil); err == nil {
		t.Error("Open(\"\") succeeded, want an error")
	}
	if _, err := Open(filepath.Join(t.TempDir(), "missing.mmdb"), nil); err == nil {
		t.Error("Open(missing file) succeeded, want an error")
	}
	bad := filepath.Join(t.TempDir(), "bad.mmdb")
	if err := os.WriteFile(bad, []byte("not an mmdb database"), 0o600); err != nil {
		t.Fatalf("write invalid database: %v", err)
	}
	if _, err := Open(bad, nil); err == nil {
		t.Error("Open(invalid file) succeeded, want an error")
	}
}

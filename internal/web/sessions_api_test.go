package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"git.nite07.com/nite/engram/internal/auth"
	"git.nite07.com/nite/engram/internal/geoip"
	"git.nite07.com/nite/engram/internal/store"
)

// stubGeo is a deterministic GeoLocator for tests that checks the exact address looked up.
type stubGeo map[string]geoip.Location

func (g stubGeo) Lookup(ip, _ string) (geoip.Location, bool) {
	loc, ok := g[ip]
	return loc, ok
}

// issueTestSession starts a session from a request carrying the given client address and
// User-Agent, and returns the cookie and the session-bound CSRF token.
func issueTestSession(t *testing.T, srv *Server, userID uint64, ip, ua string) (*http.Cookie, string, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.RemoteAddr = ip + ":41234"
	req.Header.Set("User-Agent", ua)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	sess, err := srv.sessions.StartSession(context.Background(), c, userID)
	if err != nil {
		t.Fatalf("StartSession() error = %v", err)
	}
	cookie := findCookie(rec, srv.sessions.CookieName())
	if cookie == nil {
		t.Fatal("StartSession() issued no session cookie")
	}
	return cookie, sess.CSRFToken, sess.ID
}

// sessionRequest issues a request with cookies, optional CSRF header and optional bearer header.
func sessionRequest(t *testing.T, srv *Server, method, target string, cookies []*http.Cookie, csrf, bearer string) *httptest.ResponseRecorder {
	t.Helper()
	var body *bytes.Reader
	if method == http.MethodPost {
		body = bytes.NewReader([]byte("{}"))
	} else {
		body = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, target, body)
	if method != http.MethodGet {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" {
		req.Header.Set(auth.CSRFHeaderName, csrf)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

type sessionsTestItem struct {
	ID        string `json:"id"`
	Current   bool   `json:"current"`
	Device    string `json:"device"`
	IP        string `json:"ip"`
	Location  string `json:"location"`
	Revocable bool   `json:"revocable"`
}

type sessionsTestResponse struct {
	Sessions    []sessionsTestItem `json:"sessions"`
	TestAccount bool               `json:"test_account"`
}

func decodeSessions(t *testing.T, rec *httptest.ResponseRecorder) sessionsTestResponse {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET sessions status = %d, want 200 (body %s)", rec.Code, snippet(rec.Body.String()))
	}
	var got sessionsTestResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode sessions response: %v (body %s)", err, snippet(rec.Body.String()))
	}
	return got
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v (body %s)", err, snippet(rec.Body.String()))
	}
	return body.Error.Code
}

const (
	testChromeMac  = "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	testFirefoxWin = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:132.0) Gecko/20100101 Firefox/132.0"
)

// TestSessionsAPIListGeoAndRevoke covers the ownership boundary, the opaque handle, the geo
// display, single-session revocation, revoke-others, CSRF and browser-session-only access.
func TestSessionsAPIListGeoAndRevoke(t *testing.T) {
	geo := stubGeo{
		"203.0.113.10":  {Country: "中国", Region: "广东", City: "深圳"},
		"198.51.100.20": {Country: "美国", Region: "加利福尼亚", City: "洛杉矶"},
	}
	srv, _ := newAuthServerWithOptions(t, nil, geo)
	alice := createTestUser(t, srv, "alice_sessions", "Password123!", store.RoleUser, true)
	bob := createTestUser(t, srv, "bob_sessions", "Password123!", store.RoleUser, true)

	c1, csrf1, id1 := issueTestSession(t, srv, alice.ID, "203.0.113.10", testChromeMac)
	c2, _, id2 := issueTestSession(t, srv, alice.ID, "198.51.100.20", testFirefoxWin)
	bobCookie, _, bobID := issueTestSession(t, srv, bob.ID, "192.0.2.5", testChromeMac)

	rec := getWithCookies(t, srv, "/api/v1/settings/sessions", []*http.Cookie{c1})
	got := decodeSessions(t, rec)
	if len(got.Sessions) != 2 {
		t.Fatalf("sessions len = %d, want 2 (only alice's active sessions)", len(got.Sessions))
	}
	if got.TestAccount {
		t.Error("normal account reported test_account=true")
	}
	if got.Sessions[0].ID != srv.sessions.SessionHandle(id1) || !got.Sessions[0].Current {
		t.Errorf("first session = %+v, want the current session first with its opaque handle", got.Sessions[0])
	}
	if got.Sessions[0].Device != "Chrome · macOS" || got.Sessions[0].IP != "203.0.113.10" || got.Sessions[0].Location != "中国 · 广东 · 深圳" {
		t.Errorf("current session = %+v, want Chrome · macOS at 203.0.113.10 中国 · 广东 · 深圳", got.Sessions[0])
	}
	if got.Sessions[0].Revocable {
		t.Error("current session is revocable")
	}
	other := got.Sessions[1]
	if other.ID != srv.sessions.SessionHandle(id2) || other.Current || !other.Revocable {
		t.Errorf("second session = %+v, want non-current revocable session", other)
	}
	if other.Device != "Firefox · Windows" || other.Location != "美国 · 加利福尼亚 · 洛杉矶" {
		t.Errorf("second session = %+v, want Firefox · Windows at the routed location", other)
	}
	body := rec.Body.String()
	for _, secret := range []string{id1, id2, bobID, csrf1} {
		if strings.Contains(body, secret) {
			t.Errorf("sessions response leaked a credential %q", secret)
		}
	}
	if strings.Contains(body, "192.0.2.5") {
		t.Error("sessions response included another user's session")
	}

	// Mutating calls need CSRF: missing header is refused before any revocation.
	if rec := sessionRequest(t, srv, http.MethodDelete, "/api/v1/settings/sessions/"+other.ID, []*http.Cookie{c1}, "", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("DELETE without CSRF = %d, want 403", rec.Code)
	}
	// The current session cannot be revoked through this endpoint.
	if rec := sessionRequest(t, srv, http.MethodDelete, "/api/v1/settings/sessions/"+got.Sessions[0].ID, []*http.Cookie{c1}, csrf1, ""); rec.Code != http.StatusBadRequest || errorCode(t, rec) != "current_session" {
		t.Fatalf("DELETE current session = %d (%s), want 400 current_session", rec.Code, snippet(rec.Body.String()))
	}
	// A foreign handle is indistinguishable from an unknown one and changes nothing.
	if rec := sessionRequest(t, srv, http.MethodDelete, "/api/v1/settings/sessions/"+srv.sessions.SessionHandle(bobID), []*http.Cookie{c1}, csrf1, ""); rec.Code != http.StatusNotFound || errorCode(t, rec) != "session_not_found" {
		t.Fatalf("DELETE foreign session = %d (%s), want 404 session_not_found", rec.Code, snippet(rec.Body.String()))
	}
	if rec := getWithCookies(t, srv, "/api/v1/settings/sessions", []*http.Cookie{bobCookie}); rec.Code != http.StatusOK {
		t.Fatalf("bob's session after alice's foreign delete = %d, want 200", rec.Code)
	}
	// Revoking alice's second session succeeds and that cookie stops authenticating.
	if rec := sessionRequest(t, srv, http.MethodDelete, "/api/v1/settings/sessions/"+other.ID, []*http.Cookie{c1}, csrf1, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE other session = %d, want 204 (body %s)", rec.Code, snippet(rec.Body.String()))
	}
	if rec := getWithCookies(t, srv, "/api/v1/settings/sessions", []*http.Cookie{c2}); rec.Code != http.StatusUnauthorized {
		t.Errorf("revoked session still authenticates: GET sessions = %d, want 401", rec.Code)
	}
	// Repeating the revoke reports not found rather than acting twice.
	if rec := sessionRequest(t, srv, http.MethodDelete, "/api/v1/settings/sessions/"+other.ID, []*http.Cookie{c1}, csrf1, ""); rec.Code != http.StatusNotFound {
		t.Errorf("DELETE already revoked session = %d, want 404", rec.Code)
	}

	// Revoke-others signs out every other session and leaves the caller signed in.
	c3, _, _ := issueTestSession(t, srv, alice.ID, "198.51.100.30", testFirefoxWin)
	if rec := sessionRequest(t, srv, http.MethodPost, "/api/v1/settings/sessions/revoke-others", []*http.Cookie{c1}, csrf1, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("POST revoke-others = %d, want 204 (body %s)", rec.Code, snippet(rec.Body.String()))
	}
	if rec := getWithCookies(t, srv, "/api/v1/settings/sessions", []*http.Cookie{c3}); rec.Code != http.StatusUnauthorized {
		t.Errorf("other session after revoke-others = %d, want 401", rec.Code)
	}
	if rec := getWithCookies(t, srv, "/api/v1/settings/sessions", []*http.Cookie{c1}); rec.Code != http.StatusOK {
		t.Errorf("current session after revoke-others = %d, want 200", rec.Code)
	}

	// Browser sessions only: bearer credentials are rejected even with a session cookie present.
	if rec := sessionRequest(t, srv, http.MethodGet, "/api/v1/settings/sessions", []*http.Cookie{c1}, "", "not-a-session"); rec.Code != http.StatusForbidden {
		t.Errorf("GET sessions with bearer = %d, want 403", rec.Code)
	}
	if rec := get(t, srv, "/api/v1/settings/sessions", nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous GET sessions = %d, want 401", rec.Code)
	}
}

// TestSessionsAPITestAccountRedactsAndIsReadOnly asserts that test accounts never receive a full
// IP, get only the country as location, and cannot revoke sessions through this API.
func TestSessionsAPITestAccountRedactsAndIsReadOnly(t *testing.T) {
	geo := stubGeo{
		"203.0.113.10":  {Country: "中国", Region: "广东", City: "深圳"},
		"198.51.100.20": {Country: "美国", Region: "加利福尼亚", City: "洛杉矶"},
	}
	srv, _ := newAuthServerWithOptions(t, nil, geo)
	user := createTestUser(t, srv, "tester_sessions", "Password123!", store.RoleUser, true)
	if err := srv.users.SetTestAccount(context.Background(), user.ID, true); err != nil {
		t.Fatalf("SetTestAccount() error = %v", err)
	}
	c1, csrf1, _ := issueTestSession(t, srv, user.ID, "203.0.113.10", testChromeMac)
	_, _, otherID := issueTestSession(t, srv, user.ID, "198.51.100.20", testFirefoxWin)

	rec := getWithCookies(t, srv, "/api/v1/settings/sessions", []*http.Cookie{c1})
	got := decodeSessions(t, rec)
	if !got.TestAccount {
		t.Fatal("test account response test_account=false")
	}
	if len(got.Sessions) != 2 {
		t.Fatalf("sessions len = %d, want 2", len(got.Sessions))
	}
	body := rec.Body.String()
	for _, raw := range []string{"203.0.113.10", "198.51.100.20", "深圳", "洛杉矶", "广东", "加利福尼亚"} {
		if strings.Contains(body, raw) {
			t.Errorf("test-account sessions response leaked %q: %s", raw, snippet(body))
		}
	}
	byIP := map[string]sessionsTestItem{}
	for _, item := range got.Sessions {
		byIP[item.IP] = item
		if item.Revocable {
			t.Errorf("test-account session %+v is revocable", item)
		}
	}
	if item, ok := byIP["203.0.113.*"]; !ok || item.Location != "中国" {
		t.Errorf("masked current session = %+v, want IP 203.0.113.* and location 中国", byIP)
	}
	if item, ok := byIP["198.51.100.*"]; !ok || item.Location != "美国" {
		t.Errorf("masked other session = %+v, want IP 198.51.100.* and location 美国", byIP)
	}

	handle := srv.sessions.SessionHandle(otherID)
	if rec := sessionRequest(t, srv, http.MethodDelete, "/api/v1/settings/sessions/"+handle, []*http.Cookie{c1}, csrf1, ""); rec.Code != http.StatusForbidden || errorCode(t, rec) != "test_account_readonly" {
		t.Errorf("test-account DELETE session = %d (%s), want 403 test_account_readonly", rec.Code, snippet(rec.Body.String()))
	}
	if rec := sessionRequest(t, srv, http.MethodPost, "/api/v1/settings/sessions/revoke-others", []*http.Cookie{c1}, csrf1, ""); rec.Code != http.StatusForbidden || errorCode(t, rec) != "test_account_readonly" {
		t.Errorf("test-account revoke-others = %d (%s), want 403 test_account_readonly", rec.Code, snippet(rec.Body.String()))
	}
}

// TestAdminAuditLocation asserts that the audit read path resolves the recorded IP to a location
// in the viewing administrator's language, without changing the persisted detail.
func TestAdminAuditLocation(t *testing.T) {
	geo := stubGeo{"203.0.113.10": {Country: "中国", Region: "广东", City: "深圳"}}
	srv, _ := newAuthServerWithOptions(t, nil, geo)
	admin := createTestUser(t, srv, "audit_admin", "Password123!", store.RoleAdmin, true)
	cookie, _, _ := issueTestSession(t, srv, admin.ID, "192.0.2.1", testChromeMac)
	srv.auditor.Record(context.Background(), store.AuditEntry{
		UserID: store.Ptr(admin.ID), Action: store.ActionUserLoginSucceeded,
		Detail: map[string]any{"ip": "203.0.113.10"},
	})
	rec := getWithCookies(t, srv, "/api/v1/admin/audit?action=user.login_succeeded", []*http.Cookie{cookie})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET admin audit = %d, want 200 (body %s)", rec.Code, snippet(rec.Body.String()))
	}
	var body struct {
		Rows []struct {
			Action   string `json:"action"`
			Detail   string `json:"detail"`
			Location string `json:"location"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode audit response: %v", err)
	}
	if len(body.Rows) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(body.Rows))
	}
	if body.Rows[0].Location != "中国 · 广东 · 深圳" {
		t.Errorf("audit location = %q, want 中国 · 广东 · 深圳", body.Rows[0].Location)
	}
	if strings.Contains(body.Rows[0].Detail, "location") {
		t.Errorf("persisted audit detail was mutated: %s", body.Rows[0].Detail)
	}
}

func TestMaskClientIPAndDeviceLabel(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"203.0.113.10", "203.0.113.*"},
		{"2001:db8:abcd:12::1", "2001:db8:abcd:*"},
		{"not-an-ip", ""},
	} {
		if got := maskClientIP(tc.in); got != tc.want {
			t.Errorf("maskClientIP(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, tc := range []struct{ in, want string }{
		{testChromeMac, "Chrome · macOS"},
		{testFirefoxWin, "Firefox · Windows"},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Version/18.0 Mobile/15E148 Safari/604.1", "Safari · iOS"},
		{"curl/8.0", ""},
	} {
		if got := deviceLabel(tc.in); got != tc.want {
			t.Errorf("deviceLabel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

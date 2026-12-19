package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"git.nite07.com/nite/engram/internal/mail"
	"git.nite07.com/nite/engram/internal/store"
)

// TestSecurityMailNewDeviceIncludesLocation asserts the GeoLite2 location is rendered in the
// built-in new-device mail while the raw IP line remains intact.
func TestSecurityMailNewDeviceIncludesLocation(t *testing.T) {
	ts := newSecurityServer(t, true)
	ts.srv.geo = stubGeo{"203.0.113.10": {Country: "中国", Region: "广东", City: "深圳"}}
	owner, err := ts.srv.users.ByID(context.Background(), ts.ownerID)
	if err != nil {
		t.Fatalf("load owner: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.RemoteAddr = "203.0.113.10:4321"
	req.Header.Set("User-Agent", "GeoTest/1.0")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	before := len(outboxByType(t, ts.db, mail.TypeNewDeviceLogin))
	ts.srv.notifyNewDeviceLogin(c, owner)
	rows := outboxByType(t, ts.db, mail.TypeNewDeviceLogin)
	if len(rows) != before+1 {
		t.Fatalf("new_device_login rows = %d, want %d", len(rows), before+1)
	}
	row := rows[len(rows)-1]
	if !strings.Contains(row.TextBody, "203.0.113.10") {
		t.Errorf("new-device mail text body lacks IP: %s", snippet(row.TextBody))
	}
	if !strings.Contains(row.TextBody, "中国 · 广东 · 深圳") {
		t.Errorf("new-device mail text body lacks location: %s", snippet(row.TextBody))
	}
	if !strings.Contains(row.HTMLBody, "中国 · 广东 · 深圳") {
		t.Error("new-device mail HTML body lacks the location")
	}
}

// TestTestAccountSecurityMailSuppressedAndEmailFlowsBlocked covers the test-account policy:
// every seeded class-A trigger produces no outbox row, password reset issues no token, email
// change/resend endpoints return test_account, and settings report the flag.
func TestTestAccountSecurityMailSuppressedAndEmailFlowsBlocked(t *testing.T) {
	ts := newSecurityServer(t, true)
	db := ts.db
	ctx := context.Background()
	owner, err := ts.srv.users.ByID(ctx, ts.ownerID)
	if err != nil {
		t.Fatalf("load owner: %v", err)
	}
	if err := ts.srv.users.SetTestAccount(ctx, owner.ID, true); err != nil {
		t.Fatalf("SetTestAccount() error = %v", err)
	}
	owner, err = ts.srv.users.ByID(ctx, owner.ID)
	if err != nil || !owner.IsTestAccount() {
		t.Fatalf("owner after SetTestAccount = %+v, err %v", owner, err)
	}

	counts := func(typ mail.Type) int { return len(outboxByType(t, db, typ)) }
	devicesBefore := counts(mail.TypeNewDeviceLogin)
	credentialBefore := counts(mail.TypeCredentialChanged)
	statusBefore := counts(mail.TypeAccountStatus)
	resetBefore := counts(mail.TypePasswordReset)

	// New device / new IP alert: a fresh fingerprint is recorded but no mail is enqueued.
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.RemoteAddr = "203.0.113.77:1234"
	req.Header.Set("User-Agent", "NewDevice/1.0")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req
	ts.srv.notifyNewDeviceLogin(c, owner)
	if got := counts(mail.TypeNewDeviceLogin); got != devicesBefore {
		t.Errorf("new_device_login rows rose from %d to %d for a test account", devicesBefore, got)
	}
	// Credential changed and account status: both suppressed too, including a deletion notice
	// raised with the pre-delete user value after the row is already gone.
	ts.srv.notifyCredentialChanged(ctx, owner, "password")
	ts.srv.notifyAccountStatus(ctx, owner, "deleted")
	if got := counts(mail.TypeCredentialChanged); got != credentialBefore {
		t.Errorf("credential_changed rows rose from %d to %d for a test account", credentialBefore, got)
	}
	if got := counts(mail.TypeAccountStatus); got != statusBefore {
		t.Errorf("account_status rows rose from %d to %d for a test account", statusBefore, got)
	}

	// Forgot password stays a generic success but issues no token and enqueues no mail.
	var tokensBefore int64
	if err := db.Table("action_tokens").Where("user_id = ?", owner.ID).Count(&tokensBefore).Error; err != nil {
		t.Fatalf("count action tokens before: %v", err)
	}
	preCookie, headers := preSessionPair(t, ts.srv, "/forgot-password")
	forgot := postJSON(ts.srv, "/api/v1/auth/forgot-password", map[string]string{"email": owner.Email}, []*http.Cookie{preCookie}, headers)
	if forgot.Code != http.StatusOK {
		t.Fatalf("forgot-password for test account = %d, want 200 (body %s)", forgot.Code, snippet(forgot.Body.String()))
	}
	var tokensAfter int64
	if err := db.Table("action_tokens").Where("user_id = ?", owner.ID).Count(&tokensAfter).Error; err != nil {
		t.Fatalf("count action tokens after: %v", err)
	}
	if tokensAfter != tokensBefore {
		t.Errorf("action tokens rose from %d to %d for test-account password reset", tokensBefore, tokensAfter)
	}
	if got := counts(mail.TypePasswordReset); got != resetBefore {
		t.Errorf("password_reset rows rose from %d to %d for a test account", resetBefore, got)
	}

	// Email settings reports the flag and both email-changing endpoints refuse explicitly.
	settings := getWithCookies(t, ts.srv, "/api/v1/settings/email", ts.cookies)
	if settings.Code != http.StatusOK {
		t.Fatalf("GET settings/email = %d, want 200", settings.Code)
	}
	var emailSettings struct {
		Email       string `json:"email"`
		TestAccount bool   `json:"test_account"`
	}
	decodeJSON(t, settings, &emailSettings)
	if !emailSettings.TestAccount || emailSettings.Email != owner.Email {
		t.Errorf("email settings = %+v, want test_account=true email=%q", emailSettings, owner.Email)
	}
	change := postJSONWithCSRF(t, ts.srv, "/api/v1/settings/email", map[string]string{
		"email": "new@example.com", "password": "Sup3rSecret!",
	}, ts.cookies, ts.csrf)
	if change.Code != http.StatusBadRequest || apiErrorCode(t, change) != "test_account" {
		t.Errorf("email change for test account = %d %s, want 400 test_account", change.Code, apiErrorCode(t, change))
	}
	resend := postJSONWithCSRF(t, ts.srv, "/api/v1/settings/verify-email", map[string]any{}, ts.cookies, ts.csrf)
	if resend.Code != http.StatusBadRequest || apiErrorCode(t, resend) != "test_account" {
		t.Errorf("resend verification for test account = %d %s, want 400 test_account", resend.Code, apiErrorCode(t, resend))
	}
	// A pending email-change token issued before the account became a test account cannot move the mailbox.
	tok, err := ts.srv.tokens.Issue(ctx, owner.ID, store.ActionTokenEmailChange, "pending@example.com", time.Hour)
	if err != nil {
		t.Fatalf("issue email-change token: %v", err)
	}
	preCookie2, headers2 := preSessionPair(t, ts.srv, "/confirm-email-change")
	confirm := postJSON(ts.srv, "/api/v1/auth/confirm-email-change", map[string]string{"token": tok}, []*http.Cookie{preCookie2}, headers2)
	if confirm.Code != http.StatusBadRequest || apiErrorCode(t, confirm) != "test_account" {
		t.Errorf("confirm email change for test account = %d %s, want 400 test_account", confirm.Code, apiErrorCode(t, confirm))
	}
	if after, err := ts.srv.users.ByID(ctx, owner.ID); err != nil || after.Email != owner.Email {
		t.Errorf("test-account email changed after rejected confirmation: %+v (err %v)", after, err)
	}
}

// TestAdminTestAccountToggleAndGuards covers marking/unmarking through the admin API, the audit
// row, the user-list field, admin-only access, and the mutual exclusion with the admin role.
func TestAdminTestAccountToggleAndGuards(t *testing.T) {
	srv, db, ownerID, cookies, csrf := newNotesServer(t)
	ctx := context.Background()
	target := createTestUser(t, srv, "toggle_target", "Password123!", store.RoleUser, true)
	users := store.NewUserStore(db)

	path := "/api/v1/admin/users/" + target.PublicID + "/test-account"
	rec := adminPostJSON(t, srv, path, map[string]bool{"enabled": true}, cookies, csrf)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("mark test account = %d, want 204 (body %s)", rec.Code, snippet(rec.Body.String()))
	}
	fresh, err := users.ByID(ctx, target.ID)
	if err != nil || !fresh.IsTestAccount() {
		t.Fatalf("target after marking = %+v, err %v", fresh, err)
	}
	if n, err := store.NewAuditStore(db).CountByAction(ctx, store.ActionUserTestAccount); err != nil || n != 1 {
		t.Errorf("user.test_account audit count = (%d, %v), want 1", n, err)
	}
	// The admin list exposes the flag on the row.
	list := getWithCookies(t, srv, "/api/v1/admin/users?q=toggle_target", cookies)
	if list.Code != http.StatusOK {
		t.Fatalf("GET admin users = %d, want 200", list.Code)
	}
	var listed struct {
		Users []struct {
			ID          string `json:"id"`
			TestAccount bool   `json:"test_account"`
		} `json:"users"`
	}
	decodeJSON(t, list, &listed)
	if len(listed.Users) != 1 || listed.Users[0].ID != target.PublicID || !listed.Users[0].TestAccount {
		t.Errorf("admin user list = %+v, want target with test_account=true", listed.Users)
	}

	// CSRF is required for this write.
	noCSRF := adminPostJSON(t, srv, path, map[string]bool{"enabled": false}, cookies, "")
	if noCSRF.Code != http.StatusForbidden {
		t.Errorf("test-account toggle without CSRF = %d, want 403", noCSRF.Code)
	}
	// A non-admin session is refused.
	nonAdminCookies, nonAdminCSRF := loginJSON(t, srv, db, "toggle_target", "Password123!")
	denied := adminPostJSON(t, srv, path, map[string]bool{"enabled": false}, nonAdminCookies, nonAdminCSRF)
	if denied.Code != http.StatusForbidden {
		t.Errorf("non-admin test-account toggle = %d, want 403", denied.Code)
	}

	// A test account cannot be promoted to administrator.
	promote := adminPostJSON(t, srv, "/api/v1/admin/users/"+target.PublicID+"/role",
		map[string]any{"role": store.RoleAdmin, "confirm": true}, cookies, csrf)
	if promote.Code != http.StatusBadRequest || errorCode(t, promote) != "test_account_admin" {
		t.Errorf("promote test account = %d (%s), want 400 test_account_admin", promote.Code, snippet(promote.Body.String()))
	}
	if after, _ := users.ByID(ctx, target.ID); after.Role != store.RoleUser {
		t.Errorf("role after rejected promotion = %q, want user", after.Role)
	}
	// The administrator account itself cannot be marked as a test account.
	owner, err := users.ByID(ctx, ownerID)
	if err != nil {
		t.Fatalf("load owner: %v", err)
	}
	markAdmin := adminPostJSON(t, srv, "/api/v1/admin/users/"+owner.PublicID+"/test-account",
		map[string]bool{"enabled": true}, cookies, csrf)
	if markAdmin.Code != http.StatusBadRequest || errorCode(t, markAdmin) != "test_account_admin" {
		t.Errorf("mark admin as test account = %d (%s), want 400 test_account_admin", markAdmin.Code, snippet(markAdmin.Body.String()))
	}

	// Unmarking succeeds again and clears the directory field.
	unmark := adminPostJSON(t, srv, path, map[string]bool{"enabled": false}, cookies, csrf)
	if unmark.Code != http.StatusNoContent {
		t.Fatalf("unmark test account = %d, want 204", unmark.Code)
	}
	if after, _ := users.ByID(ctx, target.ID); after.IsTestAccount() {
		t.Error("target still marked as test account after unmark")
	}
}

// TestAuditDetailIPExtraction pins the read-time enrichment parser: only a JSON object with a
// string ip yields an address, and malformed details are ignored.
func TestAuditDetailIPExtraction(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{`{"ip":"203.0.113.7"}`, "203.0.113.7"},
		{`{"ip":" 203.0.113.7 ","reason":"x"}`, "203.0.113.7"},
		{`{"username":"a"}`, ""},
		{`not json`, ""},
		{``, ""},
	} {
		if got := auditDetailIP(tc.raw); got != tc.want {
			t.Errorf("auditDetailIP(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

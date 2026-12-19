package web

import (
	"crypto/subtle"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"git.nite07.com/nite/engram/internal/auth"
	"git.nite07.com/nite/engram/internal/store"
)

// This file is the user's own active-session view: the SPA's security page reads the list and
// can sign out one other session or every other session. It never exposes the session ID or the
// CSRF token; each row carries only an HMAC handle that is re-derived when a revoke arrives.

// sessionInfo is one active session as shown on the security page.
type sessionInfo struct {
	ID        string     `json:"id"`
	Current   bool       `json:"current"`
	Device    string     `json:"device,omitempty"`
	IP        string     `json:"ip,omitempty"`
	Location  string     `json:"location,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	LastSeen  *time.Time `json:"last_seen_at,omitempty"`
	ExpiresAt time.Time  `json:"expires_at"`
	Revocable bool       `json:"revocable"`
}

// sessionsResponse lists only the caller's active sessions; test_account tells the page to keep
// the list read-only.
type sessionsResponse struct {
	Sessions    []sessionInfo `json:"sessions"`
	TestAccount bool          `json:"test_account"`
}

// registerSessionAPIRoutes mounts the active-session JSON endpoints. Reads and writes accept
// browser sessions only (profileSessionOnly rejects API keys and bearer tokens), and writes carry
// the session-bound CSRF token.
func (s *Server) registerSessionAPIRoutes(router *gin.Engine) {
	if s.sessions == nil || s.users == nil {
		return
	}
	g := router.Group("/api/v1/settings/sessions")
	g.GET("", s.sessionsList)
	g.POST("/revoke-others", s.sessions.CSRFMiddleware(), s.sessionsRevokeOthers)
	g.DELETE("/:id", s.sessions.CSRFMiddleware(), s.sessionsRevoke)
}

// sessionsList returns the caller's active sessions, current session first and then by descending
// last activity. Test accounts never receive a full IP and get only the country as location.
func (s *Server) sessionsList(c *gin.Context) {
	user, ok := s.profileSessionOnly(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	now := time.Now().UTC()
	rows, err := store.NewSessionStore(s.db).ListActiveForUser(ctx, user.ID, now)
	if err != nil {
		s.logger.Error("list active sessions failed", "user_id", user.ID, "error", err)
		sessionAPIError(c, http.StatusInternalServerError, "internal_error", "An internal error occurred.")
		return
	}
	current, _ := auth.CurrentSession(c)
	currentID := ""
	if current != nil {
		currentID = current.ID
	}
	testAccount := user.IsTestAccount()
	sort.SliceStable(rows, func(i, j int) bool {
		iCurrent, jCurrent := rows[i].ID == currentID, rows[j].ID == currentID
		if iCurrent != jCurrent {
			return iCurrent
		}
		iSeen, jSeen := sessionLastSeen(rows[i]), sessionLastSeen(rows[j])
		if !iSeen.Equal(jSeen) {
			return iSeen.After(jSeen)
		}
		return rows[i].CreatedAt.After(rows[j].CreatedAt)
	})
	out := make([]sessionInfo, 0, len(rows))
	for i := range rows {
		row := rows[i]
		ua := ""
		if row.UserAgent != nil {
			ua = *row.UserAgent
		}
		ip := ""
		if row.IP != nil {
			ip = strings.TrimSpace(*row.IP)
		}
		item := sessionInfo{
			ID:        s.sessions.SessionHandle(row.ID),
			Current:   row.ID == currentID,
			Device:    deviceLabel(ua),
			CreatedAt: row.CreatedAt,
			LastSeen:  row.LastSeenAt,
			ExpiresAt: row.ExpiresAt,
			Revocable: !testAccount && row.ID != currentID,
		}
		if ip != "" {
			if testAccount {
				item.IP = maskClientIP(ip)
				item.Location = s.countryText(ip, user.Locale)
			} else {
				item.IP = ip
				item.Location = s.locationText(ip, user.Locale)
			}
		}
		out = append(out, item)
	}
	c.JSON(http.StatusOK, sessionsResponse{Sessions: out, TestAccount: testAccount})
}

// sessionsRevoke signs out one other session of the caller. The handle must match an active
// session owned by the caller; unknown or foreign handles look identical and return 404.
func (s *Server) sessionsRevoke(c *gin.Context) {
	user, ok := s.profileSessionOnly(c)
	if !ok {
		return
	}
	if user.IsTestAccount() {
		sessionAPIError(c, http.StatusForbidden, "test_account_readonly", "Test accounts cannot revoke sessions.")
		return
	}
	handle := strings.TrimSpace(c.Param("id"))
	current, _ := auth.CurrentSession(c)
	ctx := c.Request.Context()
	now := time.Now().UTC()
	rows, err := store.NewSessionStore(s.db).ListActiveForUser(ctx, user.ID, now)
	if err != nil {
		s.logger.Error("list active sessions for revoke failed", "user_id", user.ID, "error", err)
		sessionAPIError(c, http.StatusInternalServerError, "internal_error", "An internal error occurred.")
		return
	}
	var matched *store.Session
	for i := range rows {
		got := s.sessions.SessionHandle(rows[i].ID)
		if handle != "" && subtle.ConstantTimeCompare([]byte(got), []byte(handle)) == 1 {
			matched = &rows[i]
			break
		}
	}
	if matched == nil {
		sessionAPIError(c, http.StatusNotFound, "session_not_found", "That session is no longer active.")
		return
	}
	if current != nil && matched.ID == current.ID {
		sessionAPIError(c, http.StatusBadRequest, "current_session", "Sign out the current session with the normal sign-out action.")
		return
	}
	if err := store.NewSessionStore(s.db).Revoke(ctx, matched.ID, now); err != nil {
		s.logger.Error("revoke active session failed", "user_id", user.ID, "error", err)
		sessionAPIError(c, http.StatusInternalServerError, "internal_error", "An internal error occurred.")
		return
	}
	c.Status(http.StatusNoContent)
}

// sessionsRevokeOthers signs out every active session of the caller except the current one.
func (s *Server) sessionsRevokeOthers(c *gin.Context) {
	user, ok := s.profileSessionOnly(c)
	if !ok {
		return
	}
	if user.IsTestAccount() {
		sessionAPIError(c, http.StatusForbidden, "test_account_readonly", "Test accounts cannot revoke sessions.")
		return
	}
	current, ok := auth.CurrentSession(c)
	if !ok || current == nil {
		sessionAPIError(c, http.StatusUnauthorized, "unauthorized", "Authentication required.")
		return
	}
	if err := store.NewSessionStore(s.db).RevokeAllForUserExcept(c.Request.Context(), user.ID, current.ID, time.Now().UTC()); err != nil {
		s.logger.Error("revoke other sessions failed", "user_id", user.ID, "error", err)
		sessionAPIError(c, http.StatusInternalServerError, "internal_error", "An internal error occurred.")
		return
	}
	c.Status(http.StatusNoContent)
}

// sessionAPIError writes the stable-code error envelope used by the session endpoints.
func sessionAPIError(c *gin.Context, status int, code, message string) {
	c.AbortWithStatusJSON(status, gin.H{"error": gin.H{"code": code, "message": message}})
}

func sessionLastSeen(s store.Session) time.Time {
	if s.LastSeenAt != nil {
		return *s.LastSeenAt
	}
	return s.CreatedAt
}

// maskClientIP keeps only the network prefix of an address: the first three octets for IPv4 and
// the first three 16-bit groups for IPv6. A test account's active-session response must never
// contain the full address, so the server masks it before serialization.
func maskClientIP(raw string) string {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	addr = addr.Unmap()
	if addr.Is4() {
		b := addr.As4()
		return fmt.Sprintf("%d.%d.%d.*", b[0], b[1], b[2])
	}
	b := addr.As16()
	return fmt.Sprintf("%x:%x:%x:*",
		binary.BigEndian.Uint16(b[0:2]),
		binary.BigEndian.Uint16(b[2:4]),
		binary.BigEndian.Uint16(b[4:6]))
}

// deviceLabel reduces a User-Agent header to a short "browser · OS" label for display. It is a
// best-effort hint only, never used for any security decision; an unrecognized value yields empty
// so the page can show its localized "unknown device" copy.
func deviceLabel(ua string) string {
	lower := strings.ToLower(strings.TrimSpace(ua))
	if lower == "" {
		return ""
	}
	browser := ""
	switch {
	case strings.Contains(lower, "edg/") || strings.Contains(lower, "edgios/") || strings.Contains(lower, "edga/"):
		browser = "Edge"
	case strings.Contains(lower, "opr/") || strings.Contains(lower, "opera"):
		browser = "Opera"
	case strings.Contains(lower, "firefox/") || strings.Contains(lower, "fxios/"):
		browser = "Firefox"
	case strings.Contains(lower, "chrome/") || strings.Contains(lower, "crios/"):
		browser = "Chrome"
	case strings.Contains(lower, "safari/"):
		browser = "Safari"
	}
	osName := ""
	switch {
	case strings.Contains(lower, "windows nt"):
		osName = "Windows"
	case strings.Contains(lower, "iphone") || strings.Contains(lower, "ipad") || strings.Contains(lower, "ipod"):
		osName = "iOS"
	case strings.Contains(lower, "android"):
		osName = "Android"
	case strings.Contains(lower, "mac os x") || strings.Contains(lower, "macintosh"):
		osName = "macOS"
	case strings.Contains(lower, "cros"):
		osName = "ChromeOS"
	case strings.Contains(lower, "linux"):
		osName = "Linux"
	}
	switch {
	case browser != "" && osName != "":
		return browser + " · " + osName
	case browser != "":
		return browser
	default:
		return osName
	}
}

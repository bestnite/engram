package web

import (
	"strings"

	"git.nite07.com/nite/engram/internal/geoip"
)

// GeoLocator resolves an IP address to a display location. It is defined at the consumer so
// tests can inject a deterministic implementation and a missing database is simply nil.
type GeoLocator interface {
	Lookup(ip, locale string) (geoip.Location, bool)
}

// locationText returns the localized location for ip, or an empty string when no location is
// available. Geolocation is always presentation-only: callers must not require it.
func (s *Server) locationText(ip, locale string) string {
	if s.geo == nil || strings.TrimSpace(ip) == "" {
		return ""
	}
	if loc, ok := s.geo.Lookup(strings.TrimSpace(ip), strings.TrimSpace(locale)); ok {
		return loc.Display()
	}
	return ""
}

// countryText returns only the localized country for ip. Test-account sessions use it so the
// shared account reveals no city or region about a visitor.
func (s *Server) countryText(ip, locale string) string {
	if s.geo == nil || strings.TrimSpace(ip) == "" {
		return ""
	}
	if loc, ok := s.geo.Lookup(strings.TrimSpace(ip), strings.TrimSpace(locale)); ok {
		return strings.TrimSpace(loc.Country)
	}
	return ""
}

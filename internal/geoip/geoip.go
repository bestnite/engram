// Package geoip resolves IP addresses to an approximate geographic location from a local
// MaxMind GeoLite2-City database. It never calls an external service, and a missing or broken
// database makes every lookup return "unknown" instead of failing the caller.
package geoip

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"
)

// reloadInterval is how often an existing reader checks whether the database file was replaced.
// Updates are infrequent (a weekly or daily download), and a one-minute check keeps the file
// stat cost negligible while letting an operator swap the file without restarting the server.
const reloadInterval = time.Minute

// Location is the display-oriented part of one GeoLite2 record. Every field is already resolved
// to the caller's language, with empty strings for fields the database does not know.
type Location struct {
	Country string
	Region  string
	City    string
}

// Display joins the known parts in a coarse-to-fine order: country, region, city.
func (l Location) Display() string {
	parts := make([]string, 0, 3)
	for _, part := range []string{l.Country, l.Region, l.City} {
		if p := strings.TrimSpace(part); p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, " · ")
}

// DB is a reloadable reader over one MMDB file. Lookups are safe for concurrent use; the reader
// swaps its database handle when the file's modification time or size changes.
type DB struct {
	path   string
	logger *slog.Logger

	mu     sync.RWMutex
	reader *maxminddb.Reader
	mtime  time.Time
	size   int64

	nextCheck atomic.Int64
}

// Open opens the MMDB file at path. An empty path is an error; callers that treat geolocation as
// optional should only call Open when a path was configured.
func Open(path string, logger *slog.Logger) (*DB, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("geoip: database path is empty")
	}
	if logger == nil {
		logger = slog.Default()
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("geoip: stat database: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("geoip: database path is not a regular file")
	}
	reader, err := maxminddb.Open(path)
	if err != nil {
		return nil, fmt.Errorf("geoip: open database: %w", err)
	}
	d := &DB{
		path:   path,
		logger: logger,
		reader: reader,
		mtime:  info.ModTime(),
		size:   info.Size(),
	}
	d.nextCheck.Store(time.Now().Add(reloadInterval).UnixNano())
	return d, nil
}

// Lookup resolves ip to a location in locale's language. It returns false for an invalid or
// non-public address, for an address without a database record, and when no database is loaded.
func (d *DB) Lookup(ip, locale string) (Location, bool) {
	if d == nil {
		return Location{}, false
	}
	addr, ok := publicAddr(ip)
	if !ok {
		return Location{}, false
	}
	if time.Now().UnixNano() >= d.nextCheck.Load() {
		d.reloadIfChanged()
	}
	d.mu.RLock()
	reader := d.reader
	if reader == nil {
		d.mu.RUnlock()
		return Location{}, false
	}
	result := reader.Lookup(addr)
	var rec record
	decodeErr := result.Decode(&rec)
	found := result.Found()
	d.mu.RUnlock()
	if decodeErr != nil {
		d.logger.Error("geoip: decode address failed", "error", decodeErr)
		return Location{}, false
	}
	if !found {
		return Location{}, false
	}
	loc := Location{
		Country: localized(rec.Country.Names, locale),
		City:    localized(rec.City.Names, locale),
	}
	for i := len(rec.Subdivisions) - 1; i >= 0; i-- {
		if name := localized(rec.Subdivisions[i].Names, locale); name != "" {
			loc.Region = name
			break
		}
	}
	if loc.Country == "" && loc.Region == "" && loc.City == "" {
		return Location{}, false
	}
	return loc, true
}

// Close closes the current database reader. The DB must not be used after Close.
func (d *DB) Close() error {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.reader == nil {
		return nil
	}
	err := d.reader.Close()
	d.reader = nil
	return err
}

// reloadIfChanged checks the file at most once per reloadInterval and swaps in a newly opened
// reader. A failed reload keeps the previous reader and logs the cause; a later change is retried.
func (d *DB) reloadIfChanged() {
	now := time.Now().UnixNano()
	for {
		prev := d.nextCheck.Load()
		if now < prev {
			return
		}
		if d.nextCheck.CompareAndSwap(prev, now+int64(reloadInterval)) {
			break
		}
	}
	info, err := os.Stat(d.path)
	if err != nil {
		d.logger.Error("geoip: stat database failed", "path", d.path, "error", err)
		return
	}
	d.mu.RLock()
	unchanged := info.ModTime().Equal(d.mtime) && info.Size() == d.size
	d.mu.RUnlock()
	if unchanged {
		return
	}
	reader, err := maxminddb.Open(d.path)
	if err != nil {
		d.logger.Error("geoip: reload database failed", "path", d.path, "error", err)
		return
	}
	d.mu.Lock()
	old := d.reader
	d.reader = reader
	d.mtime = info.ModTime()
	d.size = info.Size()
	d.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	d.logger.Info("geoip: database reloaded", "path", d.path)
}

// record mirrors the subset of the GeoLite2-City record this package displays.
type record struct {
	Country struct {
		Names map[string]string `maxminddb:"names"`
	} `maxminddb:"country"`
	Subdivisions []struct {
		Names map[string]string `maxminddb:"names"`
	} `maxminddb:"subdivisions"`
	City struct {
		Names map[string]string `maxminddb:"names"`
	} `maxminddb:"city"`
}

// publicAddr parses an IP and rejects addresses that cannot belong to a public GeoIP record.
func publicAddr(raw string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return netip.Addr{}, false
	}
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return netip.Addr{}, false
	}
	return addr, true
}

// localized picks the name for locale, then its base language, then English, then the first name
// in sorted order so the output is deterministic for every database build.
func localized(names map[string]string, locale string) string {
	if len(names) == 0 {
		return ""
	}
	locale = strings.TrimSpace(locale)
	if locale != "" {
		if v := strings.TrimSpace(names[locale]); v != "" {
			return v
		}
		if base, _, ok := strings.Cut(locale, "-"); ok {
			if v := strings.TrimSpace(names[base]); v != "" {
				return v
			}
		}
	}
	if v := strings.TrimSpace(names["en"]); v != "" {
		return v
	}
	keys := make([]string, 0, len(names))
	for k := range names {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if v := strings.TrimSpace(names[k]); v != "" {
			return v
		}
	}
	return ""
}

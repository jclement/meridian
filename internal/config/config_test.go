package config

import (
	"maps"
	"strings"
	"testing"
)

func TestLoadOSMMirrors(t *testing.T) {
	t.Setenv("MERIDIAN_OSM_MIRRORS", "")
	cfg, err := Load()
	if err != nil || len(cfg.OSMMirrors) != 0 {
		t.Fatalf("default mirrors = %v, error = %v", cfg.OSMMirrors, err)
	}

	want := map[string]string{
		"north-america": "https://download.openstreetmap.fr/extracts/north-america-latest.osm.pbf",
		"us/california": "https://mirror.example.org/pbf?region=california",
	}
	t.Setenv("MERIDIAN_OSM_MIRRORS", "north-america="+want["north-america"]+", us/california = "+want["us/california"])
	cfg, err = Load()
	if err != nil || !maps.Equal(cfg.OSMMirrors, want) {
		t.Fatalf("mirrors = %v, error = %v, want %v", cfg.OSMMirrors, err, want)
	}
}

func TestLoadRejectsInvalidOSMMirrors(t *testing.T) {
	const valid = "north-america=https://mirror.example.org/north-america"
	for _, entry := range []string{
		"",
		"missing-equals",
		"=https://mirror.example.org/region",
		"two words=https://mirror.example.org/region",
		"region=",
		"region=/region",
		"region=https:/missing-host",
		"region=http://mirror.example.org/region",
		"region=https://user@mirror.example.org/region",
		"region=https://mirror.example.org/region#fragment",
		"region=https://mirror.example.org/%zz",
		"north-america=https://duplicate.example.org/region",
	} {
		t.Run(entry, func(t *testing.T) {
			t.Setenv("MERIDIAN_OSM_MIRRORS", valid+","+entry)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), "MERIDIAN_OSM_MIRRORS entry") || !strings.Contains(err.Error(), `"`+entry+`"`) {
				t.Fatalf("Load returned %v for invalid entry %q", err, entry)
			}
		})
	}
}

func TestGeocodeAddressesOptIn(t *testing.T) {
	t.Setenv("MERIDIAN_GEOCODE_ADDRESSES", "")
	if cfg, err := Load(); err != nil || cfg.GeocodeAddresses {
		t.Fatalf("default addresses = %v (%v)", cfg.GeocodeAddresses, err)
	}
	t.Setenv("MERIDIAN_GEOCODE_ADDRESSES", "1")
	if cfg, err := Load(); err != nil || !cfg.GeocodeAddresses {
		t.Fatalf("opt-in addresses = %v (%v)", cfg.GeocodeAddresses, err)
	}
}

// Runtime limits are stored with the dataset settings and used for new Valhalla generations.
package jobs

import (
	"context"
	"fmt"
	"strconv"
)

type Limits struct {
	Locations int `json:"route_max_locations"`
	Distance  int `json:"route_max_distance_m"`
	Contours  int `json:"isochrone_max_contours"`
	Minutes   int `json:"isochrone_max_minutes"`
	UsageDays int `json:"usage_retention_days"`
	HeatDays  int `json:"heat_retention_days"`
}

var settingNames = []string{"route_max_locations", "route_max_distance_m", "isochrone_max_contours", "isochrone_max_minutes", "usage_retention_days", "heat_retention_days"}

// Limits reads the persisted API and retention settings.
func (s Store) Limits(ctx context.Context) (Limits, error) {
	var limits Limits
	err := s.DB.QueryRowContext(ctx, `SELECT
		(SELECT value FROM settings WHERE name='route_max_locations'),
		(SELECT value FROM settings WHERE name='route_max_distance_m'),
		(SELECT value FROM settings WHERE name='isochrone_max_contours'),
		(SELECT value FROM settings WHERE name='isochrone_max_minutes'),
		(SELECT value FROM settings WHERE name='usage_retention_days'),
		(SELECT value FROM settings WHERE name='heat_retention_days')`).Scan(&limits.Locations, &limits.Distance, &limits.Contours, &limits.Minutes, &limits.UsageDays, &limits.HeatDays)
	return limits, err
}

// SetLimits persists validated service limits and retention intervals.
func (s Store) SetLimits(ctx context.Context, limits Limits) error {
	if limits.Locations < 2 || limits.Locations > 100 || limits.Distance < 1000 || limits.Distance > 5000000 ||
		limits.Contours < 1 || limits.Contours > 16 || limits.Minutes < 1 || limits.Minutes > 240 ||
		limits.UsageDays < 1 || limits.UsageDays > 3650 || limits.HeatDays < 1 || limits.HeatDays > 3650 {
		return fmt.Errorf("limits outside valid ranges")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i, value := range []int{limits.Locations, limits.Distance, limits.Contours, limits.Minutes, limits.UsageDays, limits.HeatDays} {
		if _, err := tx.ExecContext(ctx, "UPDATE settings SET value=? WHERE name=?", strconv.Itoa(value), settingNames[i]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

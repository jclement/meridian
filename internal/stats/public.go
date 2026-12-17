// Public usage reads totals only. It never selects a key, origin, or location.
package stats

import (
	"context"
	"time"
)

const publicChartHours = 7 * 24

type PublicHour struct {
	Hour     int64 `json:"hour"`
	Requests int64 `json:"requests"`
}

type PublicUsage struct {
	Today            int64        `json:"requests_today"`
	Last7Days        int64        `json:"requests_7d"`
	Last30Days       int64        `json:"requests_30d"`
	TilesServed      int64        `json:"tiles_served"`
	RoutesComputed   int64        `json:"routes_computed"`
	ElevationSamples int64        `json:"elevation_samples"`
	GeocodeResults   int64        `json:"geocode_results"`
	Hourly           []PublicHour `json:"hourly"`
}

func (a *Aggregator) PublicUsage(ctx context.Context, now time.Time) (PublicUsage, error) {
	unix := now.Unix()
	current := unix / hourSeconds * hourSeconds
	today := unix / daySeconds * daySeconds
	firstHour := current - (publicChartHours-1)*hourSeconds
	firstMonth := current - (30*24-1)*hourSeconds
	totals := PublicUsage{Hourly: make([]PublicHour, publicChartHours)}
	for i := range totals.Hourly {
		totals.Hourly[i].Hour = firstHour + int64(i)*hourSeconds
	}
	rows, err := a.reader.QueryContext(ctx, `SELECT hour,sum(requests),
		sum(CASE WHEN grp='tiles' THEN units ELSE 0 END),
		sum(CASE WHEN grp='routing' THEN units ELSE 0 END),
		sum(CASE WHEN grp='elevation' THEN units ELSE 0 END),
 sum(CASE WHEN grp='geocode' THEN units ELSE 0 END)
		FROM usage_hourly WHERE hour BETWEEN ? AND ? GROUP BY hour`, firstMonth, current)
	if err != nil {
		return PublicUsage{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var hour, requests, tiles, routes, samples, geocodes int64
		if err := rows.Scan(&hour, &requests, &tiles, &routes, &samples, &geocodes); err != nil {
			return PublicUsage{}, err
		}
		if hour >= today {
			totals.Today += requests
		}
		if hour >= firstHour {
			totals.Last7Days += requests
			totals.Hourly[(hour-firstHour)/hourSeconds].Requests += requests
		}
		totals.Last30Days += requests
		totals.TilesServed += tiles
		totals.RoutesComputed += routes
		totals.ElevationSamples += samples
		totals.GeocodeResults += geocodes
	}
	return totals, rows.Err()
}

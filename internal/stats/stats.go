// Package stats coalesces requests in memory and persists rollups in a single transaction.
package stats

import (
	"context"
	"database/sql"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/jclement/meridian/internal/geo"
)

const (
	heatZoom      = 8
	hourSeconds   = 3600
	daySeconds    = 86400
	flushInterval = time.Minute
)

type cell struct{ X, Y int }

type usageBucket struct {
	Hour, KeyID    int64
	Group, Country string
	Status         int
}

type heatBucket struct {
	Hour  int64
	Layer string
	Cell  cell
}

type counter struct{ Requests, Bytes, Units int64 }

type rollup struct {
	Usage map[usageBucket]counter
	Heat  map[heatBucket]int64
}

type Aggregator struct {
	db        *sql.DB
	reader    *sql.DB
	mu        sync.Mutex
	batch     rollup
	lastPrune int64
}

type event struct {
	KeyID          int64
	Group, Country string
	Status         int
	Bytes, Units   int64
	Layer          string
	Cell           cell
}

// New creates a stats aggregator for one gateway process.
func New(database, reader *sql.DB) *Aggregator {
	return &Aggregator{db: database, reader: reader, batch: emptyRollup()}
}

func emptyRollup() rollup { return rollup{map[usageBucket]counter{}, map[heatBucket]int64{}} }

func (a *Aggregator) add(at time.Time, e event) {
	hour := at.Unix() / hourSeconds * hourSeconds
	key := usageBucket{hour, e.KeyID, e.Group, e.Country, e.Status / 100}
	a.mu.Lock()
	defer a.mu.Unlock()
	value := a.batch.Usage[key]
	value.Requests++
	value.Bytes += e.Bytes
	value.Units += e.Units
	a.batch.Usage[key] = value
	if e.Layer != "" {
		a.batch.Heat[heatBucket{hour, e.Layer, e.Cell}]++
	}
}

func tileCell(z, x, y int) cell {
	if z >= heatZoom {
		return cell{x >> (z - heatZoom), y >> (z - heatZoom)}
	}
	scale := 1 << (heatZoom - z)
	return cell{x*scale + scale/2, y*scale + scale/2}
}

func pointCell(point geo.Point) cell {
	const width = 1 << heatZoom
	x := int((point.Lon + 180) / 360 * width)
	lat := math.Max(-85.05112878, math.Min(85.05112878, point.Lat)) * math.Pi / 180
	y := int((1 - math.Asinh(math.Tan(lat))/math.Pi) / 2 * width)
	return cell{max(0, min(width-1, x)), max(0, min(width-1, y))}
}

// Run flushes on schedule and again on shutdown. It returns after the final transaction.
func (a *Aggregator) Run(ctx context.Context) {
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()
	for {
		select {
		case now := <-ticker.C:
			a.flushAt(now)
		case <-ctx.Done():
			a.flushAt(time.Now())
			return
		}
	}
}

func (a *Aggregator) flushAt(now time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := a.flush(ctx); err != nil {
		slog.Error("flushing request totals", "error", err)
	}
	day := now.Unix() / daySeconds
	if a.lastPrune != day {
		if err := a.prune(ctx, day*daySeconds); err != nil {
			slog.Error("pruning request totals", "error", err)
		} else {
			a.lastPrune = day
		}
	}
}

func (a *Aggregator) flush(ctx context.Context) error {
	a.mu.Lock()
	snapshot := a.batch
	a.batch = emptyRollup()
	a.mu.Unlock()
	if len(snapshot.Usage) == 0 {
		return nil
	}
	if err := a.persist(ctx, snapshot); err != nil {
		a.restore(snapshot)
		return err
	}
	return nil
}

func (a *Aggregator) restore(snapshot rollup) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, value := range snapshot.Usage {
		existing := a.batch.Usage[key]
		a.batch.Usage[key] = counter{existing.Requests + value.Requests, existing.Bytes + value.Bytes, existing.Units + value.Units}
	}
	for key, value := range snapshot.Heat {
		a.batch.Heat[key] += value
	}
}

func (a *Aggregator) persist(ctx context.Context, batch rollup) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for key, count := range batch.Usage {
		if err := persistUsage(ctx, tx, key, count); err != nil {
			return err
		}
	}
	for key, count := range batch.Heat {
		if err := persistHeat(ctx, tx, key, count); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func persistUsage(ctx context.Context, tx *sql.Tx, key usageBucket, count counter) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO usage_hourly (hour,key_id,grp,status_class,country,requests,bytes,units) VALUES (?,nullif(?,0),?,?,?,?,?,?)
		ON CONFLICT DO UPDATE SET requests=requests+excluded.requests,bytes=bytes+excluded.bytes,units=units+excluded.units`,
		key.Hour, key.KeyID, key.Group, key.Status, key.Country, count.Requests, count.Bytes, count.Units)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO origin_country_daily (day,country,requests) VALUES (?,?,?)
		ON CONFLICT DO UPDATE SET requests=requests+excluded.requests`, key.Hour/daySeconds*daySeconds, key.Country, count.Requests)
	return err
}

func persistHeat(ctx context.Context, tx *sql.Tx, key heatBucket, count int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO heat_hourly (hour,layer,z8_x,z8_y,requests) VALUES (?,?,?,?,?)
		ON CONFLICT DO UPDATE SET requests=requests+excluded.requests`, key.Hour, key.Layer, key.Cell.X, key.Cell.Y, count)
	if err != nil {
		return err
	}
	table := "tile_heat"
	if key.Layer == "routes" {
		table = "route_heat"
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+table+` (day,z8_x,z8_y,requests) VALUES (?,?,?,?)
		ON CONFLICT DO UPDATE SET requests=requests+excluded.requests`, key.Hour/daySeconds*daySeconds, key.Cell.X, key.Cell.Y, count)
	return err
}

func (a *Aggregator) prune(ctx context.Context, today int64) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var usage, heat int64
	if err := tx.QueryRowContext(ctx, `SELECT
		(SELECT value FROM settings WHERE name='usage_retention_days'),
		(SELECT value FROM settings WHERE name='heat_retention_days')`).Scan(&usage, &heat); err != nil {
		return err
	}
	for _, item := range []struct {
		table, column string
		days          int64
	}{
		{"usage_hourly", "hour", usage}, {"tile_heat", "day", heat}, {"route_heat", "day", heat},
		{"origin_country_daily", "day", heat}, {"heat_hourly", "hour", 2},
	} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+item.table+" WHERE "+item.column+"<?", today-item.days*daySeconds); err != nil {
			return err
		}
	}
	return tx.Commit()
}

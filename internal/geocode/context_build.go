package geocode

import (
	"container/list"
	"context"
	"database/sql"
	"math"

	"github.com/jclement/meridian/internal/geo"
	"github.com/peterstace/simplefeatures/geom"
)

func buildContext(ctx context.Context, db *sql.DB, progress Progress) error {
	var total int64
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM features").Scan(&total); err != nil {
		return err
	}
	progress("Adding geocoding context", 0, total)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	update, err := tx.PrepareContext(ctx, `UPDATE features SET city=?,county=?,state=?,country=?,countrycode=?,label=?,settlement=?,kind=? WHERE id=?`)
	if err != nil {
		return err
	}
	defer update.Close()
	cache := buildContextCache{
		db:          tx,
		shapes:      contextLRU[int64, areaGeometry]{entries: make(map[int64]*list.Element), budget: contextShapeBudget},
		cells:       contextLRU[contextCell, spatialCell]{entries: make(map[contextCell]*list.Element), budget: contextCellBudget},
		activeCells: make(map[contextCell]nearbyContext),
		activeAreas: make(map[int64]area),
		updated:     make(map[int64]areaTags),
	}
	intersects := func(id int64, point geom.Geometry) (bool, error) {
		shape, err := cache.geometry(ctx, id)
		return err == nil && shape.intersects(point), err
	}
	var done, after int64
	for {
		batch, err := contextBatch(ctx, tx, after)
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}
		for _, r := range batch {
			nearby, err := cache.lookup(ctx, r.point)
			if err != nil {
				return err
			}
			local, err := nearby.resolve(r.point, r.level, r.CountryCode, r.Layer == "street", intersects)
			if err != nil {
				return err
			}
			kind := adminKind(r.level, r.Type, local.Code, local.State)
			label := displayLabel(r, local)
			if r.CountryCode != "" {
				local.Code = r.CountryCode
			}
			group := local.settlement
			if group == 0 {
				// Use the containing area where a road is beyond settlement range.
				group = -local.fallback
				if group == 0 {
					group = -1_000_000_000 - int64((r.point.Lat+90)*4)*1441 - int64((r.point.Lon+180)*4)
				}
			}
			if _, err := update.ExecContext(ctx, local.City, local.County, local.State, local.Country, local.Code, label, group, kind, r.id); err != nil {
				return err
			}
			if r.level != 0 && (kind != r.Type || local.Code != r.CountryCode) {
				cache.updated[r.id] = areaTags{kind, local.Code}
			}
			after = r.id
		}
		done += int64(len(batch))
		progress("Adding geocoding context", done, total)
	}
	return tx.Commit()
}

func contextBatch(ctx context.Context, db queryer, after int64) ([]record, error) {
	rows, err := db.QueryContext(ctx, `SELECT id,layer,name,lat,lon,admin_level,house,street,countrycode,kind
 FROM features WHERE id>? ORDER BY id LIMIT 1024`, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batch []record
	for rows.Next() {
		var r record
		if err := rows.Scan(&r.id, &r.Layer, &r.Name, &r.point.Lat, &r.point.Lon, &r.level, &r.HouseNumber, &r.Street, &r.CountryCode, &r.Type); err != nil {
			return nil, err
		}
		batch = append(batch, r)
	}
	return batch, rows.Err()
}

const (
	// Weigh shapes by their WKB size with headroom for decoded coordinates
	// and the prepared geometry's spatial indexes.
	contextShapeBudget = 768 << 20
	contextCellBudget  = 256 << 20

	// Large polygons use indexed point tests. A polygon-on-polygon
	// predicate near a boundary can fall back to a full topology calculation.
	maxCellPredicateWKB = 512 << 10
)

type contextCell [2]int

type cellArea struct {
	area
	outside bool
}

type spatialCell struct {
	areas       []cellArea
	settlements []settlement
}

type areaTags struct {
	kind, countryCode string
}

// Geometry and cell membership are immutable throughout context assignment.
// Admin tags can change as we enrich each row. Keep the original metadata
// snapshot windows so an unchanged input gets the same labels and road groups.
type buildContextCache struct {
	db          queryer
	shapes      contextLRU[int64, areaGeometry]
	cells       contextLRU[contextCell, spatialCell]
	activeCells map[contextCell]nearbyContext
	activeAreas map[int64]area
	updated     map[int64]areaTags
}

func (c *buildContextCache) lookup(ctx context.Context, point geo.Point) (nearbyContext, error) {
	cell := contextCell{int(math.Floor(point.Lon * 4)), int(math.Floor(point.Lat * 4))}
	if existing, ok := c.activeCells[cell]; ok {
		return existing, nil
	}
	if len(c.activeCells) >= 64 {
		clear(c.activeCells)
	}
	if len(c.activeAreas) >= 256 {
		clear(c.activeAreas)
	}
	spatial, ok := c.cells.get(cell)
	if !ok {
		var err error
		spatial, err = c.loadCell(ctx, cell)
		if err != nil {
			return nearbyContext{}, err
		}
	}
	nearby := nearbyContext{
		areas:       make([]area, 0, len(spatial.areas)),
		settlements: spatial.settlements,
	}
	for _, candidate := range spatial.areas {
		a, cached := c.activeAreas[candidate.id]
		if !cached {
			a = candidate.area
			if tags, ok := c.updated[a.id]; ok {
				a.kind, a.countryCode = tags.kind, tags.countryCode
			}
			c.activeAreas[a.id] = a
		}
		if !candidate.outside {
			a.coversCell = candidate.coversCell
			nearby.areas = append(nearby.areas, a)
		}
	}
	c.activeCells[cell] = nearby
	return nearby, nil
}

func (c *buildContextCache) loadCell(ctx context.Context, cell contextCell) (spatialCell, error) {
	west, south := float64(cell[0])/4, float64(cell[1])/4
	box := bounds{west, south, west + .25, south + .25}
	areas, err := queryAreas(ctx, c.db, box)
	if err != nil {
		return spatialCell{}, err
	}
	shape := geo.Rectangle([4]float64(box)).AsGeometry()
	spatial := spatialCell{areas: make([]cellArea, 0, len(areas))}
	weight := 256
	for _, a := range areas {
		if err := ctx.Err(); err != nil {
			return spatialCell{}, err
		}
		source, err := c.geometry(ctx, a.id)
		if err != nil {
			return spatialCell{}, err
		}
		candidate := cellArea{area: a}
		if source.prepared != nil && source.wkbBytes <= maxCellPredicateWKB {
			if covers, err := source.prepared.Covers(shape); err == nil && covers {
				candidate.coversCell = true
			} else if intersects, err := source.prepared.Intersects(shape); err == nil && !intersects {
				candidate.outside = true
			}
		}
		spatial.areas = append(spatial.areas, candidate)
		weight += 96 + len(a.name) + len(a.kind) + len(a.countryCode)
	}
	center := geo.Point{Lon: min(180, west+.125), Lat: min(90, south+.125)}
	spatial.settlements, err = nearestSettlements(ctx, c.db, center, settlementRadius+20000)
	if err != nil {
		return spatialCell{}, err
	}
	weight += cap(spatial.settlements) * 40
	for _, p := range spatial.settlements {
		weight += len(p.name)
	}
	c.cells.put(cell, spatial, weight)
	return spatial, nil
}

func (c *buildContextCache) geometry(ctx context.Context, id int64) (areaGeometry, error) {
	if found, ok := c.shapes.get(id); ok {
		return found, nil
	}
	shape, wkbBytes, err := loadAreaGeometry(ctx, c.db, id)
	if err != nil {
		return areaGeometry{}, err
	}
	geometry := areaGeometry{shape: shape, wkbBytes: wkbBytes}
	if prepared, err := geom.Prepare(shape); err == nil {
		geometry.prepared = &prepared
	}
	c.shapes.put(id, geometry, 1024+24*wkbBytes)
	return geometry, nil
}

type contextEntry[K comparable, V any] struct {
	key    K
	value  V
	weight int
}

type contextLRU[K comparable, V any] struct {
	entries map[K]*list.Element
	recency list.List
	used    int
	budget  int
}

func (c *contextLRU[K, V]) get(key K) (V, bool) {
	if item := c.entries[key]; item != nil {
		c.recency.MoveToFront(item)
		return item.Value.(contextEntry[K, V]).value, true
	}
	var zero V
	return zero, false
}

// put is called only on a miss. Oversize entries can be used once without
// displacing the cache.
func (c *contextLRU[K, V]) put(key K, value V, weight int) {
	if weight > c.budget {
		return
	}
	for c.used+weight > c.budget {
		oldest := c.recency.Back()
		entry := oldest.Value.(contextEntry[K, V])
		c.used -= entry.weight
		delete(c.entries, entry.key)
		c.recency.Remove(oldest)
	}
	c.entries[key] = c.recency.PushFront(contextEntry[K, V]{key, value, weight})
	c.used += weight
}

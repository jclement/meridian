package geocode

import (
	"context"
	"database/sql"
	"math"
	"slices"
	"strings"

	"github.com/jclement/meridian/internal/geo"
	"github.com/peterstace/simplefeatures/geom"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

const settlementRadius = 40000

type bounds [4]float64 // minLon, minLat, maxLon, maxLat

const overlap = "west<=? AND east>=? AND south<=? AND north>=?"

func (b bounds) overlapArgs() []any { return []any{b[2], b[0], b[3], b[1]} }

func radiusBoxes(point geo.Point, meters float64) []bounds {
	const rad = math.Pi / 180
	angle := meters / 6371008.8
	latitude := angle / rad
	south, north := max(-90, point.Lat-latitude), min(90, point.Lat+latitude)
	longitude := 180.0
	if south > -90 && north < 90 {
		longitude = math.Asin(min(1, math.Sin(angle)/math.Cos(point.Lat*rad))) / rad
	}
	if longitude >= 180 {
		return []bounds{{-180, south, 180, north}}
	}
	west, east := point.Lon-longitude, point.Lon+longitude
	switch {
	case west < -180:
		return []bounds{{-180, south, east, north}, {west + 360, south, 180, north}}
	case east > 180:
		return []bounds{{west, south, 180, north}, {-180, south, east - 360, north}}
	default:
		return []bounds{{west, south, east, north}}
	}
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type area struct {
	id                      int64
	level                   int
	name, kind, countryCode string
	shape                   geom.Geometry
	prepared                *geom.PreparedGeometry
}

func (a *area) contains(point geom.Geometry) bool {
	if a.prepared != nil {
		if within, err := a.prepared.Intersects(point); err == nil {
			return within
		}
	}
	return geom.Intersects(a.shape, point)
}

type settlement struct {
	id    int64
	name  string
	point geo.Point
}

type nearbyContext struct {
	areas       []*area
	settlements []settlement
	covering    map[int64]bool
}

type localContext struct {
	City, County, State, Country, Code string
	cityArea, placeArea, settlement    int64
	territory, fallback                int64
}

func adminKind(level int, hint, country, state string) string {
	// Canada uses both single- and two-tier municipal systems. Level 8
	// areas inside Alberta cities, for instance, are city districts.
	twoTier := country == "CA" && (state == "British Columbia" || state == "Ontario" ||
		state == "Québec" || state == "Quebec")
	switch level {
	case 2:
		return "country"
	case 4:
		return "state"
	case 6:
		if hint == "city" || country == "CA" && !twoTier && hint != "county" {
			return "city"
		}
		return "county"
	case 8:
		if hint == "district" || country == "CA" && !twoTier && hint != "city" {
			return "district"
		}
		return "city"
	default:
		return hint
	}
}

func (c nearbyContext) resolve(point geo.Point, level int, countryCode string, findSettlement bool) localContext {
	var result localContext
	var level6, level8, province *area
	position := geom.NewPointXY(point.Lon, point.Lat).AsGeometry()
	for _, a := range c.areas {
		if level != 0 && (a.level == 0 || a.level >= level) {
			continue
		}
		if !c.covering[a.id] && !a.contains(position) {
			continue
		}
		switch a.level {
		case 0:
			if result.placeArea == 0 {
				result.City, result.placeArea, result.settlement = a.name, a.id, a.id
			}
		case 8:
			if level8 == nil {
				level8 = a
			}
		case 6:
			if level6 == nil {
				level6 = a
			}
		case 4:
			if province == nil {
				province = a
				result.State, result.territory = a.name, a.id
			}
		case 2:
			if result.Country == "" {
				result.Country, result.Code = a.name, a.countryCode
				if result.territory == 0 {
					result.territory = a.id
				}
			}
		}
	}
	if result.Code == "" && province != nil {
		result.Code = province.countryCode
	}
	if result.Code == "" {
		result.Code = countryCode
	}
	if result.Country == "" && level != 2 && result.Code != "" {
		// Regional extracts may omit the national boundary but retain a subdivision ISO code.
		if region, err := language.ParseRegion(result.Code); err == nil && region.IsCountry() {
			result.Country = display.English.Regions().Name(region)
		}
	}

	var city *area
	if level6 != nil {
		if adminKind(6, level6.kind, result.Code, result.State) == "city" {
			city = level6
		} else {
			result.County = level6.name
		}
	}
	if level8 != nil && adminKind(8, level8.kind, result.Code, result.State) == "city" &&
		(city == nil || result.Code != "CA") {
		city = level8
	}
	if city != nil {
		result.cityArea = city.id
		if result.City == "" {
			result.City = city.name
		}
	}
	result.fallback = result.cityArea
	if result.fallback == 0 && level6 != nil {
		result.fallback = level6.id
	}
	if result.fallback == 0 {
		result.fallback = result.territory
	}
	if level == 0 && result.settlement == 0 && (result.City == "" || findSettlement) {
		nearest := closestSettlement(point, c.settlements)
		result.settlement = nearest.id
		if result.City == "" {
			result.City = nearest.name
		}
	}
	return result
}

func closestSettlement(point geo.Point, candidates []settlement) settlement {
	best := float64(settlementRadius)
	var nearest settlement
	for _, item := range candidates {
		distance := geo.Distance(point, item.point)
		if distance < best || distance == best && (nearest.id == 0 || item.id < nearest.id) {
			best, nearest = distance, item
		}
	}
	return nearest
}

type contextCache struct {
	cells  map[[2]int]nearbyContext
	shapes map[int64]*area
}

func (c *contextCache) lookup(ctx context.Context, db queryer, point geo.Point, settlements bool) (nearbyContext, error) {
	// Quarter-degree cells amortize spatial queries across neighboring features.
	const divisions = 4
	cell := [2]int{int(math.Floor(point.Lon * divisions)), int(math.Floor(point.Lat * divisions))}
	if existing, ok := c.cells[cell]; ok {
		return existing, nil
	}
	if len(c.cells) >= 64 {
		clear(c.cells)
	}
	if len(c.shapes) >= 256 {
		clear(c.shapes)
	}
	west, south := float64(cell[0])/divisions, float64(cell[1])/divisions
	box := bounds{west, south, west + 1.0/divisions, south + 1.0/divisions}
	result, err := c.query(ctx, db, box)
	if err != nil {
		return result, err
	}
	cellGeometry := geo.Rectangle([4]float64(box)).AsGeometry()
	result.covering = make(map[int64]bool)
	result.areas = slices.DeleteFunc(result.areas, func(a *area) bool {
		if a.prepared == nil {
			return false
		}
		if covers, err := a.prepared.Covers(cellGeometry); err == nil && covers {
			result.covering[a.id] = true
			return false
		}
		intersects, err := a.prepared.Intersects(cellGeometry)
		return err == nil && !intersects
	})
	if settlements {
		center := geo.Point{Lon: min(180, west+.125), Lat: min(90, south+.125)}
		result.settlements, err = nearestSettlements(ctx, db, center, settlementRadius+20000)
		if err != nil {
			return result, err
		}
	}
	if c.cells != nil {
		c.cells[cell] = result
	}
	return result, nil
}

func (c *contextCache) query(ctx context.Context, db queryer, box bounds) (nearbyContext, error) {
	var result nearbyContext
	rows, err := db.QueryContext(ctx, `SELECT f.id,f.admin_level,f.name,f.kind,f.countrycode
	 FROM (SELECT id FROM admin_bounds WHERE `+overlap+`) b CROSS JOIN admin_shapes s ON s.id=b.id
	 CROSS JOIN features f ON f.id=b.id ORDER BY f.admin_level DESC,s.area,f.id`, box.overlapArgs()...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	var uncached []*area
	for rows.Next() {
		var item area
		if err := rows.Scan(&item.id, &item.level, &item.name, &item.kind, &item.countryCode); err != nil {
			return result, err
		}
		if found := c.shapes[item.id]; found != nil {
			result.areas = append(result.areas, found)
			continue
		}
		uncached = append(uncached, &item)
		result.areas = append(result.areas, &item)
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	for _, item := range uncached {
		shape, err := db.QueryContext(ctx, "SELECT shape FROM admin_shapes WHERE id=?", item.id)
		if err != nil {
			return result, err
		}
		var raw []byte
		if shape.Next() {
			err = shape.Scan(&raw)
		}
		closeErr := shape.Close()
		if err != nil {
			return result, err
		}
		if closeErr != nil {
			return result, closeErr
		}
		item.shape, err = geom.UnmarshalWKB(raw, geom.NoValidate{})
		if err != nil {
			return result, err
		}
		if c.shapes != nil {
			if prepared, err := geom.Prepare(item.shape); err == nil {
				item.prepared = &prepared
			}
			c.shapes[item.id] = item
		}
	}
	return result, nil
}

func nearestSettlements(ctx context.Context, db queryer, point geo.Point, meters float64) ([]settlement, error) {
	var places []settlement
	for _, box := range radiusBoxes(point, meters) {
		rows, err := db.QueryContext(ctx, `SELECT f.id,f.name,f.lat,f.lon
		 FROM (SELECT id FROM settlements WHERE `+overlap+`) s CROSS JOIN features f ON f.id=s.id`, box.overlapArgs()...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var p settlement
			if err := rows.Scan(&p.id, &p.name, &p.point.Lat, &p.point.Lon); err != nil {
				rows.Close()
				return nil, err
			}
			places = append(places, p)
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return places, nil
}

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
	cache := contextCache{cells: make(map[[2]int]nearbyContext), shapes: make(map[int64]*area)}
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
			nearby, err := cache.lookup(ctx, tx, r.point, true)
			if err != nil {
				return err
			}
			local := nearby.resolve(r.point, r.level, r.CountryCode, r.Layer == "street")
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

func displayLabel(r record, local localContext) string {
	name := r.Name
	if r.Layer == "address" {
		name = r.HouseNumber + " " + r.Street
	}
	label := []string{name}
	tail := []string{local.City, local.State, local.Country}
	if local.City == "" && local.County != "" {
		tail[0] = local.County
	}
	for _, part := range tail {
		if part != "" && !slices.ContainsFunc(label, func(existing string) bool { return strings.EqualFold(existing, part) }) {
			label = append(label, part)
		}
	}
	return strings.Join(label, ", ")
}

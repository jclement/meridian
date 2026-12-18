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
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type area struct {
	id                      int64
	level                   int
	name, kind, countryCode string
	coversCell              bool
}

type areaGeometry struct {
	shape    geom.Geometry
	prepared *geom.PreparedGeometry
	wkbBytes int
}

func (a areaGeometry) intersects(point geom.Geometry) bool {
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
	areas       []area
	settlements []settlement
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

func (c nearbyContext) resolve(point geo.Point, level int, countryCode string, findSettlement bool,
	intersects func(int64, geom.Geometry) (bool, error)) (localContext, error) {
	var result localContext
	var level6, level8, province *area
	position := geom.NewPointXY(point.Lon, point.Lat).AsGeometry()
	for i := range c.areas {
		a := &c.areas[i]
		if level != 0 && (a.level == 0 || a.level >= level) {
			continue
		}
		if !a.coversCell {
			inside, err := intersects(a.id, position)
			if err != nil {
				return localContext{}, err
			}
			if !inside {
				continue
			}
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
	return result, nil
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

func queryAreas(ctx context.Context, db queryer, box bounds) ([]area, error) {
	rows, err := db.QueryContext(ctx, `SELECT f.id,f.admin_level,f.name,f.kind,f.countrycode
	 FROM (SELECT id FROM admin_bounds WHERE `+overlap+`) b CROSS JOIN admin_shapes s ON s.id=b.id
	 CROSS JOIN features f ON f.id=b.id ORDER BY f.admin_level DESC,s.area,f.id`, box.overlapArgs()...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var areas []area
	for rows.Next() {
		var a area
		if err := rows.Scan(&a.id, &a.level, &a.name, &a.kind, &a.countryCode); err != nil {
			return nil, err
		}
		areas = append(areas, a)
	}
	return areas, rows.Err()
}

func loadAreaGeometry(ctx context.Context, db queryer, id int64) (geom.Geometry, int, error) {
	var raw []byte
	if err := db.QueryRowContext(ctx, "SELECT shape FROM admin_shapes WHERE id=?", id).Scan(&raw); err != nil {
		return geom.Geometry{}, 0, err
	}
	shape, err := geom.UnmarshalWKB(raw, geom.NoValidate{})
	return shape, len(raw), err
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

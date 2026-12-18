package geocode

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/jclement/meridian/internal/geo"
	"github.com/peterstace/simplefeatures/geom"
)

type searchOptions struct {
	query     string
	prefix    string
	single    bool
	wholeLast bool
	near      *geo.Point
	box       *bounds
	layers    []string
	limit     int
}

type match struct {
	record
	score    float64
	distance float64
}

func search(ctx context.Context, db *sql.DB, options searchOptions) ([]Feature, error) {
	candidates := make(map[int64]match)
	accept := func(m match) {
		if existing, ok := candidates[m.id]; !ok || m.score < existing.score {
			candidates[m.id] = m
		}
	}

	// Exact and leading-prefix lookups give important names a chance to rank
	// independently of their position in the FTS posting lists.
	filter, args := searchFilter(options.layers, options.box)
	err := collectMatches(ctx, db, `SELECT `+featureColumns+`,0.0 FROM features f
	 WHERE f.norm_name=?`+filter+` ORDER BY f.importance DESC,f.id LIMIT 128`,
		append([]any{options.query}, args...), accept)
	if err != nil {
		return nil, err
	}

	prefixes := namePrefixes(options)
	expression := searchExpression(options, prefixes)
	if !options.single {
		prefix := options.query
		if options.wholeLast {
			prefix += " " // The exact lookup already covered the complete name.
		}
		err = collectMatches(ctx, db, `SELECT `+featureColumns+`,0.0 FROM features f
		 WHERE f.layer IN ('place','admin') AND f.norm_name>=? AND f.norm_name<?`+
			filter+` ORDER BY f.importance DESC,f.id LIMIT 128`,
			append([]any{prefix, prefix + "\U0010ffff"}, args...), accept)
		if err != nil {
			return nil, err
		}
		err = collectMatches(ctx, db, `SELECT `+featureColumns+`,names.rank FROM names
		 CROSS JOIN features f ON f.id=names.rowid WHERE names MATCH ?`+filter+` LIMIT 768`,
			append([]any{expression}, args...), accept)
		if err != nil {
			return nil, err
		}
	}

	if options.near != nil {
		point := *options.near
		for _, box := range radiusBoxes(point, 10000) {
			if options.box != nil {
				clip := *options.box
				box = bounds{max(box[0], clip[0]), max(box[1], clip[1]), min(box[2], clip[2]), min(box[3], clip[3])}
				if box[0] > box[2] || box[1] > box[3] {
					continue
				}
			}
			err = nearbyMatches(ctx, db, options, box, expression, prefixes, accept)
			if err != nil {
				return nil, err
			}
		}
	}
	ranked := make([]match, 0, len(candidates))
	for _, m := range candidates {
		m.score = min(55, max(0, -m.score*4)) + float64(m.importance)
		if normal(m.Name) == options.query {
			m.score += 180
		}
		if options.near != nil {
			m.distance = geo.Distance(*options.near, m.point)
			m.score += 125 / (1 + m.distance/1800)
		}
		ranked = append(ranked, m)
	}
	slices.SortFunc(ranked, func(a, b match) int {
		if score := cmp.Compare(b.score, a.score); score != 0 {
			return score
		}
		return cmp.Compare(a.id, b.id)
	})
	return features(ranked, options.limit, options.near != nil), nil
}

func namePrefixes(options searchOptions) []string {
	words := strings.Fields(options.query)
	prefixes := []string{words[len(words)-1]}
	if options.prefix != "" && options.prefix != prefixes[0] {
		prefixes = append(prefixes, options.prefix)
	}
	if options.prefix == "st" {
		prefixes = append(prefixes, "saint")
	}
	return prefixes
}

func searchExpression(options searchOptions, prefixes []string) string {
	words := strings.Fields(options.query)
	last := len(words) - 1
	terms := make([]string, 0, len(words))
	for _, word := range words[:last] {
		terms = append(terms, `"`+word+`"`)
	}
	var alternatives []string
	for _, prefix := range prefixes {
		term := `"` + prefix + `"`
		if !options.wholeLast {
			term += "*"
		}
		alternatives = append(alternatives, term)
	}
	return strings.Join(append(terms, "{name aliases}:("+strings.Join(alternatives, " OR ")+")"), " AND ")
}

const pointCandidates = ` FROM points p CROSS JOIN features f ON f.id=p.id
 WHERE p.west<=? AND p.east>=? AND p.south<=? AND p.north>=?`

func nearbyMatches(ctx context.Context, db *sql.DB, options searchOptions, box bounds, expression string, prefixes []string, accept func(match)) error {
	filter, args := searchFilter(options.layers, &box)
	from := " FROM names CROSS JOIN features f ON f.id=names.rowid WHERE names MATCH ?"
	if options.single {
		// Type-ahead for one character uses the spatial index first, avoiding a
		// wide FTS prefix merge. Both stored name columns are already normalized.
		var matches []string
		for _, prefix := range prefixes {
			matches = append(matches, "(' '||f.norm_name||' '||f.aliases) LIKE ?")
			args = append(args, "% "+prefix+"%")
		}
		from = pointCandidates
		filter += " AND (" + strings.Join(matches, " OR ") + ")"
		args = append(box.overlapArgs(), args...)
	} else {
		args = append([]any{expression}, args...)
	}
	// Rank the spatially constrained matches roughly by distance before limiting
	// them. Final ranking uses the great-circle distance.
	point := *options.near
	args = append(args, point.Lat, point.Lon, point.Lon, math.Cos(point.Lat*math.Pi/180))
	return collectMatches(ctx, db, `SELECT `+featureColumns+`,0.0`+from+filter+`
	 ORDER BY abs(f.lat-?)+min(abs(f.lon-?),360-abs(f.lon-?))*?,f.importance DESC,f.id LIMIT 768`, args, accept)
}

func layerFilter(layers []string) (string, []any) {
	if len(layers) == 0 {
		return "", nil
	}
	args := make([]any, 0, len(layers))
	for _, layer := range layers {
		args = append(args, layer)
	}
	return " AND f.layer IN (?" + strings.Repeat(",?", len(layers)-1) + ")", args
}

func searchFilter(layers []string, box *bounds) (string, []any) {
	filter, args := layerFilter(layers)
	if box != nil {
		// Text-first scans already fetch each feature by rowid. Test the exact
		// point here to avoid a second index lookup and R*Tree edge rounding.
		filter += " AND f.lon BETWEEN ? AND ? AND f.lat BETWEEN ? AND ?"
		args = append(args, box[0], box[2], box[1], box[3])
	}
	return filter, args
}

func collectMatches(ctx context.Context, db *sql.DB, query string, args []any, accept func(match)) error {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var m match
		if err := rows.Scan(append(m.scanFields(), &m.score)...); err != nil {
			return err
		}
		accept(m)
	}
	return rows.Err()
}

func allowed(layers []string, layer string) bool {
	return len(layers) == 0 || slices.Contains(layers, layer)
}

func features(matches []match, limit int, distance bool) []Feature {
	out := make([]Feature, 0, min(limit, len(matches)))
	for _, m := range matches[:min(limit, len(matches))] {
		var measured *int
		if distance {
			value := int(math.Round(m.distance))
			measured = &value
		}
		out = append(out, m.feature(measured))
	}
	return out
}

type reverseOptions struct {
	point  geo.Point
	radius float64
	limit  int
	layers []string
}

// Limit feature rows decoded per step and per box, including at the antimeridian.
const reverseRowLimit = 512

func reverse(ctx context.Context, db *sql.DB, options reverseOptions) ([]Feature, error) {
	layers := options.layers
	if len(layers) == 0 {
		layers = []string{"address", "poi", "street"}
	}
	results := make([]match, 0, options.limit)
	compare := func(a, b match) int {
		if distance := cmp.Compare(a.distance, b.distance); distance != 0 {
			return distance
		}
		if rank := cmp.Compare(b.importance, a.importance); rank != 0 {
			return rank
		}
		return cmp.Compare(a.id, b.id)
	}
	seen := make(map[int64]bool)
	for _, step := range []float64{100, 500, 2000, options.radius} {
		radius := min(step, options.radius)
		err := reverseCandidates(ctx, db, options.point, radius, layers, func(m match) {
			if seen[m.id] {
				return
			}
			m.distance = geo.Distance(options.point, m.point)
			if m.distance > radius {
				return
			}
			seen[m.id] = true
			pos, _ := slices.BinarySearchFunc(results, m, compare)
			if pos == len(results) && len(results) == options.limit {
				return
			}
			results = slices.Insert(results, pos, m)
			results = results[:min(len(results), options.limit)]
		})
		if err != nil {
			return nil, err
		}
		if len(results) == options.limit || radius == options.radius {
			break
		}
	}
	if len(results) == 0 {
		fallback, err := reverseFallback(ctx, db, options)
		if err != nil {
			return nil, err
		}
		if fallback.id != 0 {
			results = append(results, match{record: fallback, distance: geo.Distance(options.point, fallback.point)})
		}
	}
	return features(results, options.limit, true), nil
}

func reverseCandidates(ctx context.Context, db *sql.DB, point geo.Point, radius float64, layers []string, accept func(match)) error {
	filter, args := layerFilter(layers)
	for _, box := range radiusBoxes(point, radius) {
		err := collectMatches(ctx, db, `SELECT `+featureColumns+`,0.0`+pointCandidates+filter+` LIMIT ?`,
			append(append(box.overlapArgs(), args...), reverseRowLimit), accept)
		if err != nil {
			return err
		}
	}
	return nil
}

func reverseFallback(ctx context.Context, db *sql.DB, options reverseOptions) (record, error) {
	admin, places := allowed(options.layers, "admin"), allowed(options.layers, "place")
	if !admin && !places {
		return record{}, nil
	}
	p := options.point
	areas, err := queryAreas(ctx, db, bounds{p.Lon, p.Lat, p.Lon, p.Lat})
	if err != nil {
		return record{}, err
	}
	resolved, err := (nearbyContext{areas: areas}).resolve(p, 0, "", false, func(id int64, point geom.Geometry) (bool, error) {
		shape, _, err := loadAreaGeometry(ctx, db, id)
		return err == nil && geom.Intersects(shape, point), err
	})
	if err != nil {
		return record{}, err
	}
	var id int64
	if places {
		id = resolved.placeArea
	}
	if id == 0 && admin {
		id = resolved.cityArea
	}
	if id == 0 && places {
		settlements, err := nearestSettlements(ctx, db, p, settlementRadius)
		if err != nil {
			return record{}, err
		}
		id = closestSettlement(p, settlements).id
	}
	if id == 0 && admin {
		id = resolved.territory
	}
	var result record
	if id == 0 {
		return result, nil
	}
	err = db.QueryRowContext(ctx, "SELECT "+featureColumns+" FROM features f WHERE id=?", id).Scan(result.scanFields()...)
	if err != nil {
		return record{}, fmt.Errorf("reading geocode context: %w", err)
	}
	return result, nil
}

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
	query  string
	prefix string
	single bool
	near   *geo.Point
	box    *bounds
	layers []string
	limit  int
}

type match struct {
	record
	score    float64
	distance float64
}

func search(ctx context.Context, db *sql.DB, options searchOptions) ([]Feature, error) {
	words := strings.Fields(options.query)
	last := len(words) - 1
	prefixes := []string{words[last]}
	if options.prefix != "" && options.prefix != words[last] {
		prefixes = append(prefixes, options.prefix)
	}
	if options.prefix == "st" {
		prefixes = append(prefixes, "saint")
	}
	var terms []string
	for _, word := range words[:last] {
		terms = append(terms, `"`+word+`"`)
	}
	var alternatives []string
	for _, prefix := range prefixes {
		alternatives = append(alternatives, `"`+prefix+`"*`)
	}
	expression := strings.Join(append(terms, "("+strings.Join(alternatives, " OR ")+")"), " AND ")

	// Bound the FTS walk before ranking. A separate indexed lookup always gives
	// exact names a chance to rank, including exact names late in a common posting list.
	candidates := make(map[int64]match)
	accept := func(m match) {
		if !allowed(options.layers, m.Layer) || options.box != nil && !inside(m.point, *options.box) {
			return
		}
		if existing, ok := candidates[m.id]; ok && existing.score <= m.score {
			return
		}
		candidates[m.id] = m
	}
	err := collectMatches(ctx, db, `SELECT `+featureColumns+`,0.0 FROM features f
	 WHERE norm_name=? ORDER BY importance DESC LIMIT 128`, []any{options.query}, accept)
	if err != nil {
		return nil, err
	}
	if !options.single {
		err = collectMatches(ctx, db, `SELECT `+featureColumns+`,m.rank FROM
		 (SELECT rowid,rank FROM names WHERE names MATCH ? LIMIT 768) m
		 CROSS JOIN features f ON f.id=m.rowid`, []any{expression}, accept)
		if err != nil {
			return nil, err
		}
	}

	var boxes []bounds
	if options.near != nil {
		boxes = append(radiusBoxes(*options.near, 1000), radiusBoxes(*options.near, 10000)...)
	}
	if options.box != nil {
		boxes = append(boxes, *options.box)
	}
	checked := make(map[int64]bool)
	for _, box := range boxes {
		err = collectLocalMatches(ctx, db, box, func(m match, name, aliases string) {
			if checked[m.id] || !allowed(options.layers, m.Layer) {
				return
			}
			checked[m.id] = true
			if _, found := candidates[m.id]; found {
				return
			}
			text := name + " " + aliases
			if matchesTokens(strings.Fields(text), words[:last], prefixes) ||
				matchesTokens(strings.Fields(text+" "+normal(m.Label)), words[:last], prefixes) {
				accept(m)
			}
		})
		if err != nil {
			return nil, err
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

// Match the bounded spatial sample in Go. Using MATCH once for each point
// reopens the same FTS prefix query hundreds of times.
func collectLocalMatches(ctx context.Context, db *sql.DB, box bounds, accept func(match, string, string)) error {
	rows, err := db.QueryContext(ctx, `SELECT `+featureColumns+`,f.norm_name,f.aliases FROM
	 (SELECT id FROM points WHERE `+overlap+` LIMIT 768) p
	 CROSS JOIN features f ON f.id=p.id`, box.overlapArgs()...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var m match
		var name, aliases string
		if err := rows.Scan(append(m.scanFields(), &name, &aliases)...); err != nil {
			return err
		}
		accept(m, name, aliases)
	}
	return rows.Err()
}

func matchesTokens(text, words, prefixes []string) bool {
	for _, word := range words {
		if !slices.Contains(text, word) {
			return false
		}
	}
	for _, word := range text {
		for _, prefix := range prefixes {
			if strings.HasPrefix(word, prefix) {
				return true
			}
		}
	}
	return false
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

func inside(p geo.Point, box bounds) bool {
	return p.Lon >= box[0] && p.Lon <= box[2] && p.Lat >= box[1] && p.Lat <= box[3]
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
	for _, box := range radiusBoxes(options.point, options.radius) {
		err := collectMatches(ctx, db, `SELECT `+featureColumns+`,0.0 FROM
		 (SELECT id FROM points WHERE `+overlap+`) p CROSS JOIN features f ON f.id=p.id`,
			box.overlapArgs(), func(m match) {
				if !allowed(layers, m.Layer) {
					return
				}
				m.distance = geo.Distance(options.point, m.point)
				if m.distance > options.radius {
					return
				}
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

func reverseFallback(ctx context.Context, db *sql.DB, options reverseOptions) (record, error) {
	admin, places := allowed(options.layers, "admin"), allowed(options.layers, "place")
	if !admin && !places {
		return record{}, nil
	}
	var cache contextCache
	p := options.point
	local, err := cache.query(ctx, db, bounds{p.Lon, p.Lat, p.Lon, p.Lat})
	if err != nil {
		return record{}, err
	}
	position := geom.NewPointXY(p.Lon, p.Lat).AsGeometry()
	var city, territory int64
	for _, a := range local.areas {
		if !admin || !geom.Intersects(a.shape, position) {
			continue
		}
		switch a.level {
		case 8:
			if city == 0 {
				city = a.id
			}
		case 4, 2:
			if territory == 0 {
				territory = a.id
			}
		}
	}
	id := city
	if id == 0 && places {
		local.settlements, err = nearestSettlements(ctx, db, p, settlementRadius)
		if err != nil {
			return record{}, err
		}
		id = local.resolve(p, 0, true).settlement
	}
	if id == 0 {
		id = territory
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

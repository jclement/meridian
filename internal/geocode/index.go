package geocode

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/jclement/meridian/internal/geo"
	"github.com/peterstace/simplefeatures/geom"
	_ "modernc.org/sqlite"
)

const schema = `
PRAGMA user_version=1;
CREATE TABLE features (
 id INTEGER PRIMARY KEY, osm_type TEXT NOT NULL, osm_id INTEGER NOT NULL, osm_key TEXT NOT NULL, osm_value TEXT NOT NULL,
 kind TEXT NOT NULL, layer TEXT NOT NULL, name TEXT NOT NULL, norm_name TEXT NOT NULL, aliases TEXT NOT NULL,
 lat REAL NOT NULL, lon REAL NOT NULL, west REAL NOT NULL, north REAL NOT NULL, east REAL NOT NULL, south REAL NOT NULL,
 importance INTEGER NOT NULL, house TEXT NOT NULL, street TEXT NOT NULL, postcode TEXT NOT NULL,
 admin_level INTEGER NOT NULL, settlement INTEGER NOT NULL DEFAULT 0,
 city TEXT NOT NULL DEFAULT '', county TEXT NOT NULL DEFAULT '', state TEXT NOT NULL DEFAULT '',
 country TEXT NOT NULL DEFAULT '', countrycode TEXT NOT NULL, label TEXT NOT NULL DEFAULT ''
);
CREATE TABLE admin_shapes (id INTEGER PRIMARY KEY, shape BLOB NOT NULL, area REAL NOT NULL);
CREATE VIRTUAL TABLE admin_bounds USING rtree(id, west, east, south, north);
CREATE VIRTUAL TABLE settlements USING rtree(id, west, east, south, north);
CREATE VIRTUAL TABLE points USING rtree(id, west, east, south, north);
CREATE VIRTUAL TABLE names USING fts5(name,aliases,label,content='',tokenize='unicode61 remove_diacritics 2');
`

var errGeometry = errors.New("OSM geometry has no valid representative point")

func openDB(path string, readonly bool) (*sql.DB, error) {
	u := url.URL{Scheme: "file", Path: path}
	if readonly {
		u.RawQuery = "mode=ro&immutable=1&_pragma=cache_size(-4096)&_pragma=query_only(1)"
	} else {
		// The disposable build file is synced once, after all indexing and validation data are complete.
		u.RawQuery = "mode=rwc&_pragma=journal_mode(OFF)&_pragma=synchronous(OFF)&_pragma=temp_store(FILE)&_pragma=cache_size(-65536)"
	}
	database, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	database.SetMaxOpenConns(1)
	if readonly {
		database.SetMaxOpenConns(2)
	}
	return database, nil
}

type Progress func(label string, done, total int64)

type BuildOptions struct {
	Addresses bool
	Trails    *HikingTrails
}

// Build consumes an Osmium GeoJSON sequence, enriches and indexes it, then syncs and renames the DB.
// export returns only when both the stream consumer and the producing command have finished.
func Build(ctx context.Context, path string, options BuildOptions, export func(func(io.Reader) error) error, progress Progress) error {
	temp := path + ".tmp"
	defer os.Remove(temp)
	db, err := openDB(temp, false)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err = db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("creating geocoder schema: %w", err)
	}
	if err = export(func(src io.Reader) error { return importOSM(ctx, db, src, options) }); err != nil {
		return err
	}
	if err = buildContext(ctx, db, progress); err != nil {
		return fmt.Errorf("assigning geocoding context: %w", err)
	}
	if err = indexFeatures(ctx, db, progress); err != nil {
		return fmt.Errorf("indexing geocoding features: %w", err)
	}
	progress("Compacting geocode database", 0, 0)
	if _, err = db.ExecContext(ctx, "VACUUM"); err != nil {
		return err
	}
	if err = db.Close(); err != nil {
		return err
	}
	file, err := os.OpenFile(temp, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err = errors.Join(file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(temp, path)
}

type osmFeature struct {
	Geometry   json.RawMessage            `json:"geometry"`
	Properties map[string]json.RawMessage `json:"properties"`
}

func importOSM(ctx context.Context, db *sql.DB, src io.Reader, options BuildOptions) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	feature, err := tx.PrepareContext(ctx, `INSERT INTO features
	 (osm_type,osm_id,osm_key,osm_value,kind,layer,name,norm_name,aliases,lat,lon,west,north,east,south,importance,house,street,postcode,admin_level,countrycode)
	 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer feature.Close()

	insert := func(r record, shape geom.Geometry) error {
		result, err := feature.ExecContext(ctx, r.OSMType, r.OSMID, r.OSMKey, r.OSMValue, r.Type, r.Layer, r.Name, normal(r.Name), r.aliases,
			r.point.Lat, r.point.Lon, r.Extent[0], r.Extent[1], r.Extent[2], r.Extent[3], r.importance, r.HouseNumber, r.Street, r.Postcode, r.level, r.CountryCode)
		if err != nil {
			return err
		}
		if r.level != 0 || r.Layer == "place" && isSettlement(r.Type) {
			id, err := result.LastInsertId()
			if err != nil {
				return err
			}
			if r.level != 0 {
				return insertArea(ctx, tx, id, shape)
			}
			if shape.Dimension() == 2 {
				if err := insertArea(ctx, tx, id, shape); err != nil {
					return err
				}
			}
			_, err = tx.ExecContext(ctx, "INSERT INTO settlements(id,west,east,south,north) VALUES (?,?,?,?,?)", id, r.point.Lon, r.point.Lon, r.point.Lat, r.point.Lat)
			return err
		}
		return nil
	}
	err = readOSMFeatures(ctx, src, func(item osmFeature) error {
		count := 1
		if options.Addresses && item.Properties["addr:housenumber"] != nil && item.Properties["addr:street"] != nil {
			count++
		}
		for i := range count {
			r := osmRecord(item.Properties, i == 1, options.Addresses)
			if r.Layer == "" {
				continue
			}
			point, extent, shape, err := geometry(item.Geometry, r.level != 0)
			// Incomplete extracts can contain ways and relations without usable geometry.
			if err != nil {
				continue
			}
			r.point, r.Extent = point, extent
			if err := insert(r, shape); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := options.Trails.each(ctx, func(r record) error { return insert(r, geom.Geometry{}) }); err != nil {
		return err
	}
	return tx.Commit()
}

func readOSMFeatures(ctx context.Context, src io.Reader, visit func(osmFeature) error) error {
	scanner := bufio.NewScanner(src)
	scanner.Buffer(make([]byte, 64<<10), 128<<20)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := bytes.TrimSpace(bytes.TrimPrefix(scanner.Bytes(), []byte{0x1e}))
		if len(line) == 0 {
			continue
		}
		var item osmFeature
		if err := json.Unmarshal(line, &item); err != nil {
			return fmt.Errorf("reading Osmium GeoJSON sequence: %w", err)
		}
		if err := visit(item); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// The existing shape index also holds city, town and village polygons on new builds.
func insertArea(ctx context.Context, tx *sql.Tx, id int64, shape geom.Geometry) error {
	tolerance := .00015
	if shape.Area() > 50 {
		tolerance = .001
	}
	if simplified, err := shape.Simplify(tolerance); err == nil && !simplified.IsEmpty() {
		shape = simplified
	}
	box := geo.Box(shape.Envelope())
	if _, err := tx.ExecContext(ctx, "INSERT INTO admin_shapes VALUES (?,?,?)", id, shape.AsBinary(), shape.Area()); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO admin_bounds VALUES (?,?,?,?,?)", id, box[0], box[2], box[1], box[3])
	return err
}

func isSettlement(kind string) bool { return kind == "city" || kind == "town" || kind == "village" }

const featureColumns = `f.id,f.osm_type,f.osm_id,f.osm_key,f.osm_value,f.kind,f.layer,f.name,
	f.lat,f.lon,f.west,f.north,f.east,f.south,f.importance,f.house,f.street,f.postcode,
	f.admin_level,f.city,f.county,f.state,f.country,f.countrycode,f.label`

func (r *record) scanFields() []any {
	return []any{&r.id, &r.OSMType, &r.OSMID, &r.OSMKey, &r.OSMValue, &r.Type, &r.Layer, &r.Name,
		&r.point.Lat, &r.point.Lon, &r.Extent[0], &r.Extent[1], &r.Extent[2], &r.Extent[3],
		&r.importance, &r.HouseNumber, &r.Street, &r.Postcode, &r.level, &r.City, &r.County, &r.State, &r.Country, &r.CountryCode, &r.Label}
}

func indexFeatures(ctx context.Context, db *sql.DB, progress Progress) error {
	// Osmium may export a way both as a line and as an area. Keep its area when present.
	if _, err := db.ExecContext(ctx, `
		CREATE INDEX import_ways ON features(osm_id,layer) WHERE osm_type='W';
  CREATE TEMP TABLE preferred AS SELECT max(id) AS id FROM features
		 WHERE osm_type='W' AND layer NOT IN ('street','admin')
		 GROUP BY osm_id,layer HAVING count(*)>1;
		DELETE FROM features WHERE osm_type='W' AND layer NOT IN ('street','admin')
		 AND id IN (SELECT duplicate.id FROM preferred JOIN features better ON better.id=preferred.id
		  JOIN features duplicate ON duplicate.osm_type='W' AND duplicate.osm_id=better.osm_id
		  AND duplicate.layer=better.layer AND duplicate.id<>better.id);
		DROP TABLE preferred;
 DROP INDEX import_ways;
		CREATE TEMP TABLE roads AS SELECT min(id) AS id,norm_name,settlement,
		 min(west) AS west,max(north) AS north,max(east) AS east,min(south) AS south
		 FROM features WHERE layer='street' GROUP BY norm_name,settlement;
		CREATE UNIQUE INDEX roads_id ON roads(id);
		DELETE FROM features WHERE layer='street' AND id NOT IN (SELECT id FROM roads);
		UPDATE features AS f SET (west,north,east,south)=(r.west,r.north,r.east,r.south) FROM roads r WHERE r.id=f.id;
		DROP TABLE roads;
		CREATE INDEX exact_name ON features(norm_name, importance DESC);
		CREATE INDEX place_admin_prefix ON features(norm_name, importance DESC) WHERE layer IN ('place','admin');
	`); err != nil {
		return err
	}
	var total int64
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM features").Scan(&total); err != nil {
		return err
	}
	if total == 0 {
		return errors.New("no geocoding features in the extract")
	}
	progress("Indexing geocoding rows", 0, total)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT id,norm_name,aliases,label FROM features")
	if err != nil {
		return err
	}
	defer rows.Close()
	insert, err := tx.PrepareContext(ctx, "INSERT INTO names(rowid,name,aliases,label) VALUES (?,?,?,?)")
	if err != nil {
		return err
	}
	defer insert.Close()
	var done int64
	for rows.Next() {
		var id int64
		var name, aliases, label string
		if err := rows.Scan(&id, &name, &aliases, &label); err != nil {
			return err
		}
		if _, err := insert.ExecContext(ctx, id, name, aliases, extraSearchTerms(name, aliases, label)); err != nil {
			return err
		}
		done++
		if done%1024 == 0 {
			progress("Indexing geocoding rows", done, total)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	progress("Indexing geocoding rows", done, total)
	if _, err = tx.ExecContext(ctx, `INSERT INTO points SELECT id,lon,lon,lat,lat FROM features;
		INSERT INTO names(names) VALUES('optimize')`); err != nil {
		return err
	}
	return tx.Commit()
}

// The FTS table is contentless. Index label terms only when they add words
// unavailable in the primary and alternative names.
func extraSearchTerms(name, aliases, label string) string {
	existing := strings.Fields(name + " " + aliases)
	var extra []string
	for _, term := range strings.Fields(normal(label)) {
		if !slices.Contains(existing, term) && !slices.Contains(extra, term) {
			extra = append(extra, term)
		}
	}
	return strings.Join(extra, " ")
}

// Validate checks the staged database and its spatial and text indexes before publication.
func Validate(ctx context.Context, path string, coverage geom.Geometry) error {
	db, err := openDB(path, true)
	if err != nil {
		return err
	}
	defer db.Close()
	if err := validateDB(ctx, db); err != nil {
		return err
	}
	var integrity string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&integrity); err != nil {
		return err
	}
	if integrity != "ok" {
		return fmt.Errorf("geocode database check: %s", integrity)
	}
	for _, part := range coverage.Dump() {
		box := bounds(geo.Box(part.Envelope()))
		rows, err := db.QueryContext(ctx, `SELECT f.id,f.norm_name,f.lat,f.lon FROM
		  (SELECT id FROM points WHERE `+overlap+`) p CROSS JOIN features f ON f.id=p.id LIMIT 1024`, box.overlapArgs()...)
		if err != nil {
			return err
		}
		var sample int64
		var token string
		for rows.Next() {
			var id int64
			var name string
			var point geo.Point
			if err := rows.Scan(&id, &name, &point.Lat, &point.Lon); err != nil {
				rows.Close()
				return err
			}
			words := strings.Fields(name)
			if len(words) != 0 && geom.Intersects(part, geom.NewPointXY(point.Lon, point.Lat).AsGeometry()) {
				sample, token = id, words[0]
				break
			}
		}
		err = errors.Join(rows.Err(), rows.Close())
		if err != nil {
			return err
		}
		if sample != 0 {
			var found int64
			return db.QueryRowContext(ctx, "SELECT rowid FROM names WHERE rowid=? AND names MATCH ?", sample, `"`+token+`"`).Scan(&found)
		}
	}
	return errors.New("geocode index has no sample feature within coverage")
}

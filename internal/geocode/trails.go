package geocode

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"slices"
	"strings"
)

type trailRelation struct {
	ID      int64 `xml:"id,attr"`
	Members []struct {
		Type string `xml:"type,attr"`
		Ref  int64  `xml:"ref,attr"`
	} `xml:"member"`
	Tags []struct {
		Key   string `xml:"k,attr"`
		Value string `xml:"v,attr"`
	} `xml:"tag"`
}

type trailWay struct {
	record
	length float64
}

// HikingTrails joins Osmium's route members to exported way geometry. It retains
// a representative point and bounds for each member instead of its full geometry.
type HikingTrails struct {
	relations map[int64]trailRelation
	ways      map[int64]trailWay
}

// ReadRelations consumes the relation-only OSM XML from the hiking-route extract.
func (t *HikingTrails) ReadRelations(src io.Reader) error {
	t.relations = make(map[int64]trailRelation)
	t.ways = make(map[int64]trailWay)
	decoder := xml.NewDecoder(src)
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		element, ok := token.(xml.StartElement)
		if !ok || element.Name.Local != "relation" {
			continue
		}
		var rel trailRelation
		if err := decoder.DecodeElement(&rel, &element); err != nil {
			return err
		}
		t.relations[rel.ID] = rel
		for _, member := range rel.Members {
			if member.Type == "way" {
				t.ways[member.Ref] = trailWay{}
			}
		}
	}
}

// ReadWays consumes line geometries, including untagged route members.
func (t *HikingTrails) ReadWays(ctx context.Context, src io.Reader) error {
	return readOSMFeatures(ctx, src, func(item osmFeature) error {
		var id int64
		if err := json.Unmarshal(item.Properties["@id"], &id); err != nil {
			return err
		}
		if _, needed := t.ways[id]; !needed {
			return nil
		}
		point, extent, shape, err := geometry(item.Geometry, false)
		if err == nil {
			t.ways[id] = trailWay{record: record{Properties: Properties{OSMID: id, Extent: extent}, point: point}, length: shape.Length()}
		}
		return nil
	})
}

func (t *HikingTrails) each(ctx context.Context, insert func(record) error) error {
	if t == nil {
		return nil
	}
	for _, id := range sortedRelationIDs(t.relations) {
		if err := ctx.Err(); err != nil {
			return err
		}
		rel := t.relations[id]
		get := func(key string) string {
			for _, tag := range rel.Tags {
				if tag.Key == key {
					return strings.TrimSpace(tag.Value)
				}
			}
			return ""
		}
		if get("route") != "hiking" {
			continue
		}
		name := get("name")
		if name == "" {
			name = get("name:en")
		}
		if name == "" {
			continue
		}
		var selected trailWay
		var extent [4]float64
		t.visitWays(id, make(map[int64]bool), func(way trailWay) {
			if selected.OSMID == 0 {
				extent = way.Extent
			} else {
				extent = [4]float64{min(extent[0], way.Extent[0]), max(extent[1], way.Extent[1]), max(extent[2], way.Extent[2]), min(extent[3], way.Extent[3])}
			}
			if selected.OSMID == 0 || way.length > selected.length {
				selected = way
			}
		})
		if selected.OSMID == 0 {
			continue
		}
		r := record{Properties: Properties{OSMType: "R", OSMID: id, OSMKey: "route", OSMValue: "hiking",
			Type: "hiking", Layer: "poi", Name: name, Extent: extent}, point: selected.point, importance: 30}
		populateNamesAndImportance(&r, get)
		if err := insert(r); err != nil {
			return err
		}
	}
	return nil
}

func sortedRelationIDs(relations map[int64]trailRelation) []int64 {
	ids := make([]int64, 0, len(relations))
	for id := range relations {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (t *HikingTrails) visitWays(id int64, visited map[int64]bool, visit func(trailWay)) {
	if visited[id] {
		return
	}
	visited[id] = true
	for _, member := range t.relations[id].Members {
		switch member.Type {
		case "relation":
			t.visitWays(member.Ref, visited, visit)
		case "way":
			if way := t.ways[member.Ref]; way.OSMID != 0 {
				visit(way)
			}
		}
	}
}

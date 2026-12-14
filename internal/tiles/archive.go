// Package tiles reads immutable PMTiles generations and swaps them atomically for requests.
package tiles

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/jclement/meridian/internal/geo"
	"github.com/peterstace/simplefeatures/geom"
	"github.com/protomaps/go-pmtiles/pmtiles"
)

const maxSectionSize = 32 << 20

var errBadSection = errors.New("invalid PMTiles section")

type Archive struct {
	Header       pmtiles.HeaderV3
	Metadata     []byte
	coverage     geom.Geometry
	coverageJSON []byte
	polygons     []geom.Geometry
	file         *os.File
	size         uint64
	root         []pmtiles.EntryV3
	mu           sync.Mutex
	leaves       map[uint64][]pmtiles.EntryV3
}

// Open loads a PMTiles header, metadata and root directory from a generation file.
func Open(path string) (*Archive, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	stat, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	archive := &Archive{file: file, size: uint64(stat.Size()), leaves: map[uint64][]pmtiles.EntryV3{}}
	if err := archive.load(); err != nil {
		file.Close()
		return nil, fmt.Errorf("reading PMTiles: %w", err)
	}
	if err := archive.loadCoverage(path); err != nil {
		file.Close()
		return nil, fmt.Errorf("reading generation coverage: %w", err)
	}
	return archive, nil
}

func (a *Archive) load() error {
	raw, err := a.read(0, pmtiles.HeaderV3LenBytes)
	if err != nil {
		return err
	}
	a.Header, err = pmtiles.DeserializeHeader(raw)
	if err != nil {
		return err
	}
	h := a.Header
	if h.MaxZoom > 26 || h.MinZoom > h.MaxZoom || (h.InternalCompression != pmtiles.Gzip && h.InternalCompression != pmtiles.NoCompression) ||
		(h.TileCompression != pmtiles.Gzip && h.TileCompression != pmtiles.NoCompression) {
		return errBadSection
	}
	a.root, err = a.directory(h.RootOffset, h.RootLength)
	if err != nil {
		return err
	}
	if h.MetadataLength == 0 {
		a.Metadata = []byte("{}")
		return nil
	}
	raw, err = a.read(h.MetadataOffset, h.MetadataLength)
	if err != nil {
		return err
	}
	a.Metadata, err = a.decompress(raw)
	return err
}

// Close releases the underlying generation file.
func (a *Archive) Close() error { return a.file.Close() }

func (a *Archive) read(offset, length uint64) ([]byte, error) {
	if offset > a.size || length > a.size-offset || length > maxSectionSize {
		return nil, errBadSection
	}
	buf := make([]byte, int(length))
	_, err := a.file.ReadAt(buf, int64(offset))
	return buf, err
}

func (a *Archive) decompress(raw []byte) ([]byte, error) {
	if a.Header.InternalCompression == pmtiles.NoCompression {
		return raw, nil
	}
	reader, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxSectionSize+1))
	if len(data) > maxSectionSize {
		return nil, errBadSection
	}
	return data, err
}

func (a *Archive) directory(offset, length uint64) (entries []pmtiles.EntryV3, err error) {
	raw, err := a.read(offset, length)
	if err != nil {
		return nil, err
	}
	raw, err = a.decompress(raw)
	if err != nil {
		return nil, err
	}
	// Validate the directory count before the library allocates its entry slice.
	reader := bytes.NewBuffer(raw)
	count, consumed := binary.Uvarint(raw)
	if consumed <= 0 || count > uint64(len(raw))/4 {
		return nil, errBadSection
	}
	defer func() {
		if recover() != nil {
			entries, err = nil, errBadSection
		}
	}()
	return pmtiles.DeserializeEntries(reader, pmtiles.NoCompression), nil
}

func (a *Archive) leaf(entry pmtiles.EntryV3) ([]pmtiles.EntryV3, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if leaf, ok := a.leaves[entry.Offset]; ok {
		return leaf, nil
	}
	if entry.Offset > a.Header.LeafDirectoryLength || uint64(entry.Length) > a.Header.LeafDirectoryLength-entry.Offset {
		return nil, errBadSection
	}
	leaf, err := a.directory(a.Header.LeafDirectoryOffset+entry.Offset, uint64(entry.Length))
	if err != nil {
		return nil, err
	}
	if len(a.leaves) >= 256 {
		clear(a.leaves)
	}
	a.leaves[entry.Offset] = leaf
	return leaf, nil
}

// Tile returns the raw stored bytes, or nil for an absent tile.
func (a *Archive) Tile(z uint8, x, y uint32) ([]byte, error) {
	id := pmtiles.ZxyToID(z, x, y)
	entries := a.root
	for range 4 {
		entry, ok := pmtiles.FindTile(entries, id)
		if !ok {
			return nil, nil
		}
		if entry.RunLength != 0 {
			if entry.Offset > a.Header.TileDataLength || uint64(entry.Length) > a.Header.TileDataLength-entry.Offset {
				return nil, errBadSection
			}
			return a.read(a.Header.TileDataOffset+entry.Offset, uint64(entry.Length))
		}
		var err error
		entries, err = a.leaf(entry)
		if err != nil {
			return nil, err
		}
	}
	return nil, errBadSection
}

// Bounds returns the archive bounding box in west, south, east, north order.
func (a *Archive) Bounds() [4]float64 {
	h := a.Header
	return [4]float64{float64(h.MinLonE7) / 1e7, float64(h.MinLatE7) / 1e7, float64(h.MaxLonE7) / 1e7, float64(h.MaxLatE7) / 1e7}
}

func (a *Archive) loadCoverage(path string) error {
	body, err := os.ReadFile(path + geo.CoverageSuffix)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	coverage, err := geom.UnmarshalGeoJSON(body)
	if err != nil {
		return err
	}
	if coverage.Area() == 0 {
		return fmt.Errorf("generation coverage is empty")
	}
	a.coverage = coverage
	a.coverageJSON = body
	a.polygons = coverage.Dump()
	return nil
}

// ContainsTile reports whether an XYZ cell intersects this generation's coverage.
func (a *Archive) ContainsTile(z uint8, x, y uint32) bool {
	if z < a.Header.MinZoom || z > a.Header.MaxZoom {
		return false
	}
	cell := geo.Rectangle(geo.TileBounds(z, x, y))
	if len(a.polygons) == 0 {
		return geo.Rectangle(a.Bounds()).Intersects(cell)
	}
	for _, polygon := range a.polygons {
		if polygon.Envelope().Intersects(cell) && geom.Intersects(polygon, cell.AsGeometry()) {
			return true
		}
	}
	return false
}

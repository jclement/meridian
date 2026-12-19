"""Sample directly across joins between native longitude grids.

GDAL warps each input independently. At an input's latitude edge it truncates
the vertical kernel, even though the neighbouring native grid has more rows.
Replace only output rows whose interpolation spans such a join.
"""

import math
import sys

import numpy as np
from osgeo import gdal, ogr

gdal.UseExceptions()


def kernel(distance, spline):
    distance = np.abs(distance)
    if spline:
        return np.where(distance < 1, (4 - 6 * distance**2 + 3 * distance**3) / 6,
                        np.maximum(0, 2 - distance)**3 / 6)
    return np.maximum(0, 1 - distance)


def read_row(dataset, latitude, longitudes, offsets, spline, cutline):
    x, dx, _, y, _, dy = dataset.GetGeoTransform()
    row = round((latitude - y) / dy - .5)
    position = (longitudes - x) / dx - .5
    indices = np.floor(position).astype(int)[:, None] + offsets
    left = max(0, int(indices.min()))
    right = min(dataset.RasterXSize, int(indices.max()) + 1)
    if row < 0 or row >= dataset.RasterYSize or right <= left:
        return np.zeros(position.size), np.zeros(position.size, dtype=bool)
    band = dataset.GetRasterBand(1)
    values = band.ReadAsArray(left, row, right-left, 1)[0]
    valid = values != band.GetNoDataValue()
    if cutline is not None:
        mask = gdal.GetDriverByName("MEM").Create("", right-left, 1, 1, gdal.GDT_Byte)
        mask.SetProjection(dataset.GetProjection())
        mask.SetGeoTransform((x+left*dx, dx, 0, y+row*dy, 0, dy))
        gdal.RasterizeLayer(mask, [1], cutline, burn_values=[1])
        valid &= mask.ReadAsArray()[0] != 0
    in_window = (indices >= left) & (indices < right)
    local = np.clip(indices-left, 0, right-left-1)
    weights = kernel(position[:, None]-indices, spline)
    return (values[local] * weights).sum(axis=1), ((in_window & valid[local]) | (weights == 0)).all(axis=1)


def replace_join(destination, north, south, longitudes, latitudes, offsets, spline, cutline):
    n = north.GetGeoTransform()
    s = south.GetGeoTransform()
    spacing = -n[5]
    boundary = n[3] + n[5] * north.RasterYSize
    if not math.isclose(boundary, s[3], rel_tol=0, abs_tol=1e-8):
        return
    if not math.isclose(spacing, -s[5], rel_tol=1e-9):
        raise ValueError("Adjacent native DEM grids must share latitude spacing")

    positions = (boundary-latitudes)/spacing - .5
    starts = np.floor(positions).astype(int) + offsets[0]
    rows = np.flatnonzero((starts < 0) & (starts + len(offsets) > 0))
    if not rows.size:
        return
    band = destination.GetRasterBand(1)
    first = int(rows[0])
    height = int(rows[-1]) - first + 1
    original = band.ReadAsArray(0, first, longitudes.size, height)
    integer = np.issubdtype(original.dtype, np.integer)
    cache = {}
    changed = False
    for row in rows:
        meters = np.zeros(longitudes.size)
        valid = np.ones(longitudes.size, dtype=bool)
        for index in range(starts[row], starts[row]+len(offsets)):
            weight = kernel(positions[row]-index, spline)
            if weight == 0:
                continue
            if index not in cache:
                grid = north if index < 0 else south
                latitude = boundary - (index + .5)*spacing
                cache[index] = read_row(grid, latitude, longitudes, offsets, spline, cutline)
            values, usable = cache[index]
            meters += values*weight
            valid &= usable
        valid &= original[row-first] != band.GetNoDataValue()
        if valid.any():
            if integer:
                meters = np.copysign(np.floor(np.abs(meters) + .5), meters)
            original[row-first, valid] = meters[valid]
            changed = True
    if changed:
        band.WriteArray(original, 0, first)


def main():
    filename, coverage, method, *paths = sys.argv[1:]
    spline = method == "cubicspline"
    offsets = np.arange(-1, 3) if spline else np.arange(2)
    sources = sorted((gdal.Open(path) for path in paths), key=lambda ds: ds.GetGeoTransform()[3], reverse=True)
    destination = gdal.Open(filename, gdal.GA_Update)
    x, dx, _, y, _, dy = destination.GetGeoTransform()
    longitudes = x + (np.arange(destination.RasterXSize) + .5)*dx
    latitudes = y + (np.arange(destination.RasterYSize) + .5)*dy
    if destination.GetSpatialRef().IsProjected():  # The terrain destination is Web Mercator.
        longitudes = np.degrees(longitudes/6378137)
        latitudes = np.degrees(np.arctan(np.sinh(latitudes/6378137)))
    mask = ogr.Open(coverage) if coverage else None
    cutline = mask.GetLayer() if mask is not None else None
    for north, south in zip(sources, sources[1:]):
        replace_join(destination, north, south, longitudes, latitudes, offsets, spline, cutline)
    destination.FlushCache()
    destination = None


if __name__ == "__main__":
    main()

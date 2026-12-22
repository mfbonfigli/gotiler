package compression

import (
	"encoding/binary"
	"math"

	"github.com/mfbonfigli/gotiler/v3/internal/radix"
	"github.com/mfbonfigli/gotiler/v3/tiler/encoding"
	"github.com/mfbonfigli/gotiler/v3/tiler/model"
	"github.com/mfbonfigli/gotiler/v3/tiler/tree"
)

// mortonBits is the number of bits per axis used for the sort key.
const mortonBits = 16

// sortPoints sorts items, which hold the index of each point keyed by its GPS
// time, so that similar points follow each other: meshopt encodes the difference
// between consecutive vertices, and the order of the points of a tile carries no
// meaning. Neighbours along the scan share more than their position, such as the
// scan angle, so GPS time comes first; without one, or if all the points share
// it, they are sorted along a Z-order curve.
func sortPoints(items, scratch []radix.Item, coords [][3]float32) {
	if !sameKey(items) {
		radix.Sort(items, scratch)
		return
	}
	setMortonKeys(items, coords)
	radix.Sort(items, scratch)
}

func sameKey(items []radix.Item) bool {
	for _, item := range items {
		if item.Key != items[0].Key {
			return false
		}
	}
	return true
}

// gpsTimeColumn locates the GPS time in the attributes of the points of a node,
// also when it is not an output attribute.
func gpsTimeColumn(node tree.Node) (encoding.AttributeColumn, bool) {
	provider, ok := node.(tree.AttributeSummaryProvider)
	if !ok {
		return encoding.AttributeColumn{}, false
	}
	entries, _ := model.AttributeLayout(provider.AttributeSummaries())
	for _, e := range entries {
		if e.Name == model.AttrGpsTime && e.Type == model.AttributeFloat64 {
			return encoding.AttributeColumn{Offset: e.Offset, Size: e.Size}, true
		}
	}
	return encoding.AttributeColumn{}, false
}

// float64Key maps a packed float64 to an integer that sorts in the same order,
// and a missing value to 0.
func float64Key(b []byte) uint64 {
	if b == nil {
		return 0
	}
	bits := binary.LittleEndian.Uint64(b)
	if math.Signbit(math.Float64frombits(bits)) {
		return ^bits
	}
	return bits | 1<<63
}

// setMortonKeys keys each item by the position of its point on a Z-order curve,
// where points close in space are close to each other.
func setMortonKeys(items []radix.Item, coords [][3]float32) {
	if len(coords) == 0 {
		return
	}
	minVal, maxVal := positionBounds(coords)
	// One scale for all axes keeps the cells of the curve cubic.
	var span float64
	for axis := range minVal {
		span = max(span, float64(maxVal[axis])-float64(minVal[axis]))
	}
	var scale float64
	if span > 0 {
		scale = (1<<mortonBits - 1) / span
	}
	for i, item := range items {
		var key uint64
		for axis, v := range coords[item.Value] {
			key |= spreadBits(uint64((float64(v)-float64(minVal[axis]))*scale)) << axis
		}
		items[i].Key = key
	}
}

// spreadBits inserts two zero bits between each of the lowest 16 bits of v.
func spreadBits(v uint64) uint64 {
	v &= 0xffff
	v = (v | v<<16) & 0x0000ff0000ff
	v = (v | v<<8) & 0x00f00f00f00f
	v = (v | v<<4) & 0x0c30c30c30c3
	v = (v | v<<2) & 0x249249249249
	return v
}

// reorder applies order to values, using scratch as temporary storage.
// scratch must be at least as long as order.
func reorder[T any](values, scratch []T, order []radix.Item) {
	scratch = scratch[:len(order)]
	for i, item := range order {
		scratch[i] = values[item.Value]
	}
	copy(values, scratch)
}

// reorderColumn applies order to a column of 4 bytes per point.
func reorderColumn(column, scratch []byte, order []radix.Item) {
	scratch = scratch[:len(order)*4]
	for i, item := range order {
		copy(scratch[i*4:i*4+4], column[item.Value*4:])
	}
	copy(column, scratch)
}

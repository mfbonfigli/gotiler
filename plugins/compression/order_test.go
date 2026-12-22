package compression

import (
	"encoding/binary"
	"math"
	"math/rand"
	"slices"
	"testing"

	"github.com/mfbonfigli/gotiler/v3/internal/radix"
	"github.com/mfbonfigli/gotiler/v3/tiler/model"
)

// orderOf sorts points without a GPS time.
func orderOf(coords [][3]float32) []radix.Item {
	items := make([]radix.Item, len(coords))
	for i := range items {
		items[i].Value = uint64(i)
	}
	sortPoints(items, nil, coords)
	return items
}

func TestMortonOrderIsPermutation(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for _, n := range []int{0, 1, 2, 1000} {
		coords := make([][3]float32, n)
		for i := range coords {
			coords[i] = [3]float32{r.Float32()*200 - 100, r.Float32()*200 - 100, r.Float32() * 20}
		}
		seen := make([]bool, n)
		for _, e := range orderOf(coords) {
			if seen[e.Value] {
				t.Fatalf("n=%d: index %d appears twice", n, e.Value)
			}
			seen[e.Value] = true
		}
		if slices.Contains(seen, false) {
			t.Fatalf("n=%d: a point is missing", n)
		}
	}
}

func TestMortonOrderIsStableForEqualPoints(t *testing.T) {
	for i, e := range orderOf(make([][3]float32, 100)) {
		if int(e.Value) != i {
			t.Fatalf("position %d holds point %d", i, e.Value)
		}
	}
}

func TestReorderKeepsPointsAndColumnsTogether(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	const n = 500
	coords := make([][3]float32, n)
	column := make([]byte, n*4)
	want := map[uint32][3]float32{}
	for i := range coords {
		coords[i] = [3]float32{r.Float32(), r.Float32(), r.Float32()}
		binary.LittleEndian.PutUint32(column[i*4:], uint32(i))
		want[uint32(i)] = coords[i]
	}
	order := orderOf(coords)
	reorder(coords, make([][3]float32, n), order)
	reorderColumn(column, make([]byte, n*4), order)
	for i, c := range coords {
		if id := binary.LittleEndian.Uint32(column[i*4:]); want[id] != c {
			t.Fatalf("row %d: column value %d does not belong to point %v", i, id, c)
		}
	}
}

func TestMortonOrderCompressesBetter(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	const n = 20000
	coords := make([][3]float32, n)
	for i := range coords {
		x, y := r.Float32()*100, r.Float32()*100
		coords[i] = [3]float32{x, y, x * 0.1}
	}
	size := func() int {
		raw := make([]byte, n*8)
		buildPositionRaw(raw, quantizePositions(coords), n)
		return len(encodeMeshoptAttributesInto(nil, raw, n, 8))
	}
	before := size()
	reorder(coords, make([][3]float32, n), orderOf(coords))
	if after := size(); after >= before*9/10 {
		t.Errorf("sorted positions take %d bytes, unsorted %d", after, before)
	}
}

func TestFloat64KeyKeepsTheOrderOfTheValues(t *testing.T) {
	values := []float64{math.Inf(-1), -2.5, -1, -1e-300, 0, 1e-300, 1, 2.5, 3e8, 3e8 + 1e-6, math.Inf(1)}
	key := func(v float64) uint64 {
		return float64Key(binary.LittleEndian.AppendUint64(nil, math.Float64bits(v)))
	}
	for i := 1; i < len(values); i++ {
		if key(values[i-1]) >= key(values[i]) {
			t.Errorf("key(%g) is not below key(%g)", values[i-1], values[i])
		}
	}
}

// decodeAttribute returns the decoded stream of a vertex attribute of a tile.
func decodeAttribute(t *testing.T, glb []byte, name string) []byte {
	t.Helper()
	doc := parseGLBJSON(t, glb)
	mesh := mustMapFromValue(t, mustList(t, doc, "meshes")[0], "mesh")
	attrs := mustMap(t, mustMapFromValue(t, mustList(t, mesh, "primitives")[0], "primitive"), "attributes")
	accessor := mustMapFromValue(t, mustList(t, doc, "accessors")[int(mustNumber(t, attrs, name))], name)
	bufferView := mustMapFromValue(t, mustList(t, doc, "bufferViews")[int(mustNumber(t, accessor, "bufferView"))], name)
	meshopt := mustMap(t, mustMap(t, bufferView, "extensions"), extMeshoptCompression)
	offset := int(mustNumber(t, meshopt, "byteOffset"))
	stream := parseGLBBinary(t, glb)[offset : offset+int(mustNumber(t, meshopt, "byteLength"))]
	data, err := decodeMeshoptAttributes(stream, int(mustNumber(t, meshopt, "count")), int(mustNumber(t, meshopt, "byteStride")))
	if err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	return data
}

// encodedIntensities encodes 1000 points whose intensity is their index and
// returns the intensities in the order of the tile.
func encodedIntensities(t *testing.T, summaries []model.AttributeSummary, gpsTime func(i int) float64) []int {
	t.Helper()
	r := rand.New(rand.NewSource(4))
	points := make([]model.Point, 1000)
	for i := range points {
		points[i] = model.Point{
			X: r.Float32() * 100, Y: r.Float32() * 100, Z: r.Float32() * 10,
			Attributes: packSummaryValues(summaries, map[string]any{
				model.AttrIntensity: uint16(i),
				model.AttrGpsTime:   gpsTime(i),
			}),
		}
	}
	glb := encodeWith(t, New(nil), newMockNodeWithSummaries(summaries, points...))
	doc := parseGLBJSON(t, glb)
	mesh := mustMapFromValue(t, mustList(t, doc, "meshes")[0], "mesh")
	attrs := mustMap(t, mustMapFromValue(t, mustList(t, mesh, "primitives")[0], "primitive"), "attributes")
	if _, ok := attrs["_GPS_TIME"]; ok {
		t.Error("the GPS time was written, but it is not an output attribute")
	}
	data := decodeAttribute(t, glb, "_INTENSITY")
	order := make([]int, len(points))
	for i := range order {
		order[i] = int(binary.LittleEndian.Uint16(data[i*4:]))
	}
	return order
}

func TestCompressedEncoderSortsByGpsTime(t *testing.T) {
	intensity := model.AttributeSummary{Name: model.AttrIntensity, Type: model.AttributeUint16}
	gpsTime := model.AttributeSummary{Name: model.AttrGpsTime, Type: model.AttributeFloat64, SkipIncomplete: true}
	missing := model.AttributeSummary{Name: model.AttrGpsTime, SkipIncomplete: true}
	decreasing := func(i int) float64 { return 3e8 - float64(i)*1e-5 }

	want := make([]int, 1000)
	for i := range want {
		want[i] = len(want) - 1 - i
	}
	if got := encodedIntensities(t, []model.AttributeSummary{gpsTime, intensity}, decreasing); !slices.Equal(got, want) {
		t.Errorf("the points do not follow the GPS time: %v...", got[:10])
	}

	zOrder := encodedIntensities(t, []model.AttributeSummary{intensity}, decreasing)
	if slices.IsSorted(zOrder) {
		t.Error("the points without a GPS time kept their order")
	}
	if got := encodedIntensities(t, []model.AttributeSummary{intensity, missing}, decreasing); !slices.Equal(got, zOrder) {
		t.Error("the points of a file without GPS time are not in Z-order")
	}
	constant := func(int) float64 { return 0 }
	if got := encodedIntensities(t, []model.AttributeSummary{gpsTime, intensity}, constant); !slices.Equal(got, zOrder) {
		t.Error("the points that share a GPS time are not in Z-order")
	}
}

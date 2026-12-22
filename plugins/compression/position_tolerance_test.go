package compression

import (
	"encoding/binary"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/mfbonfigli/gotiler/v3/tiler/model"
)

// tilePoints returns random points of a tile spanning exactly extent meters
// along X and Y.
func tilePoints(extent float32) []model.Point {
	rng := rand.New(rand.NewPCG(7, 11))
	points := make([]model.Point, 700)
	for i := range points {
		points[i] = model.Point{
			X: (rng.Float32() - 0.5) * extent, Y: (rng.Float32() - 0.5) * extent, Z: rng.Float32() * 30,
			R: uint8(rng.Uint32()), G: uint8(rng.Uint32()), B: uint8(rng.Uint32()),
		}
	}
	points[0].X, points[0].Y = -extent/2, -extent/2
	points[1].X, points[1].Y = extent/2, extent/2
	return points
}

// decodedTile holds the positions of a tile as a viewer reconstructs them,
// before the Y-up to Z-up rotation.
type decodedTile struct {
	doc           map[string]any
	componentType float64
	positions     [][3]float64
}

func decodeTile(t *testing.T, encoder *CompressedGltfEncoder, points []model.Point) decodedTile {
	t.Helper()
	// the encoder sorts by GPS time: an increasing one keeps the points in order
	summaries := []model.AttributeSummary{{Name: model.AttrGpsTime, Type: model.AttributeFloat64, SkipIncomplete: true}}
	timed := slices.Clone(points)
	for i := range timed {
		timed[i].Attributes = packSummaryValues(summaries, map[string]any{model.AttrGpsTime: float64(i)})
	}
	glb := encodeWith(t, encoder, newMockNodeWithSummaries(summaries, timed...))
	doc := parseGLBJSON(t, glb)
	accessor := mustMapFromValue(t, mustList(t, doc, "accessors")[0], "accessors[0]")
	bufferView := mustMapFromValue(t, mustList(t, doc, "bufferViews")[0], "bufferViews[0]")
	meshopt := mustMap(t, mustMap(t, bufferView, "extensions"), encoder.meshoptExtension)
	offset, stride := 0, int(mustNumber(t, meshopt, "byteStride"))
	if v, ok := meshopt["byteOffset"].(float64); ok {
		offset = int(v)
	}
	stream := parseGLBBinary(t, glb)[offset : offset+int(mustNumber(t, meshopt, "byteLength"))]
	raw, err := decodeMeshoptAttributes(stream, len(points), stride)
	if err != nil {
		t.Fatalf("decode positions: %v", err)
	}

	tile := decodedTile{doc: doc, componentType: mustNumber(t, accessor, "componentType"), positions: make([][3]float64, len(points))}
	nodes := mustList(t, doc, "nodes")
	for i := range tile.positions {
		for axis := range 3 {
			if tile.componentType == 5126 {
				tile.positions[i][axis] = float64(math.Float32frombits(binary.LittleEndian.Uint32(raw[i*stride+axis*4:])))
				continue
			}
			matrix := mustList(t, mustMapFromValue(t, nodes[1], "nodes[1]"), "matrix")
			q := float64(binary.LittleEndian.Uint16(raw[i*stride+axis*2:])) / 65535
			tile.positions[i][axis] = q*matrix[axis*5].(float64) + matrix[12+axis].(float64)
		}
	}
	return tile
}

// maxPositionError returns the largest error per axis of the decoded positions.
func maxPositionError(points []model.Point, decoded [][3]float64) float64 {
	var worst float64
	for i, pt := range points {
		for axis, v := range [3]float32{pt.X, pt.Y, pt.Z} {
			worst = max(worst, math.Abs(decoded[i][axis]-float64(v)))
		}
	}
	return worst
}

func TestPositionsStayWithinTolerance(t *testing.T) {
	const ushort, float = 5123, 5126
	cases := []struct {
		name          string
		extent        float32
		opts          []Option
		componentType float64
		maxError      float64
	}{
		{"small tile is quantized", 100, nil, ushort, 0.00077},
		{"just below the default tolerance", 655, nil, ushort, DefaultPositionTolerance},
		{"just above the default tolerance", 656, nil, float, 0},
		{"large tile keeps float32", 10_000, nil, float, 0},
		{"large tile with a loose tolerance", 10_000, []Option{WithPositionTolerance(0.1)}, ushort, 0.0764},
		{"zero tolerance never quantizes", 1, []Option{WithPositionTolerance(0)}, float, 0},
		{"infinite tolerance always quantizes", 10_000, []Option{WithPositionTolerance(math.Inf(1))}, ushort, 0.0764},
	}
	for _, tc := range cases {
		for _, khr := range []bool{false, true} {
			opts := tc.opts
			if khr {
				opts = append([]Option{WithKHRMeshopt()}, opts...)
			}
			points := tilePoints(tc.extent)
			tile := decodeTile(t, New(nil, opts...), points)
			if tile.componentType != tc.componentType {
				t.Errorf("%s (khr=%v): POSITION componentType = %v, want %v", tc.name, khr, tile.componentType, tc.componentType)
				continue
			}
			if got := maxPositionError(points, tile.positions); got > tc.maxError {
				t.Errorf("%s (khr=%v): max error per axis %g m, want at most %g m", tc.name, khr, got, tc.maxError)
			}
		}
	}
}

// TestFloatPositionTileStructure checks the document of a tile with float32
// positions: no quantization extension nor dequantization node, exact accessor
// bounds and buffer views that don't overlap.
func TestFloatPositionTileStructure(t *testing.T) {
	points := tilePoints(10_000)
	n := float64(len(points))
	doc := decodeTile(t, New(nil), points).doc

	for _, key := range []string{"extensionsUsed", "extensionsRequired"} {
		assertStringListContains(t, doc[key], extMeshoptCompression)
		assertStringListDoesNotContain(t, doc[key], "KHR_mesh_quantization")
	}
	nodes := mustList(t, doc, "nodes")
	if len(nodes) != 1 {
		t.Fatalf("expected 1 node, got %d", len(nodes))
	}
	if got := mustNumber(t, mustMapFromValue(t, nodes[0], "nodes[0]"), "mesh"); got != 0 {
		t.Fatalf("node 0 mesh = %v, want 0", got)
	}

	accessor := mustMapFromValue(t, mustList(t, doc, "accessors")[0], "accessors[0]")
	if normalized, _ := accessor["normalized"].(bool); normalized {
		t.Fatal("float32 positions must not be normalized")
	}
	if got := mustList(t, accessor, "min")[0]; got != -5000.0 {
		t.Fatalf("position min x = %v, want -5000", got)
	}
	if got := mustList(t, accessor, "max")[0]; got != 5000.0 {
		t.Fatalf("position max x = %v, want 5000", got)
	}

	bufferViews := mustList(t, doc, "bufferViews")
	position := mustMapFromValue(t, bufferViews[0], "bufferViews[0]")
	color := mustMapFromValue(t, bufferViews[1], "bufferViews[1]")
	if got := mustNumber(t, position, "byteStride"); got != 12 {
		t.Fatalf("position byteStride = %v, want 12", got)
	}
	if got := mustNumber(t, position, "byteLength"); got != n*12 {
		t.Fatalf("position byteLength = %v, want %v", got, n*12)
	}
	if got := mustNumber(t, color, "byteOffset"); got != n*12 {
		t.Fatalf("color byteOffset = %v, want %v", got, n*12)
	}
	fallback := mustMapFromValue(t, mustList(t, doc, "buffers")[1], "buffers[1]")
	if got := mustNumber(t, fallback, "byteLength"); got != n*16 {
		t.Fatalf("fallback buffer byteLength = %v, want %v", got, n*16)
	}
}
